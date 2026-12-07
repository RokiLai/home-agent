package fileshare

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

func (s *Service) CreateLink(fileID, createdBy string, duration time.Duration) (DownloadLink, string, error) {
	return s.CreateLinkWithCommitGuard(fileID, createdBy, duration, nil)
}

// CreateLinkWithCommitGuard serializes authorization and durable link creation.
func (s *Service) CreateLinkWithCommitGuard(fileID, createdBy string, duration time.Duration, guard func(func() error) error) (DownloadLink, string, error) {
	allowed := map[time.Duration]bool{10 * time.Minute: true, time.Hour: true, 24 * time.Hour: true, 7 * 24 * time.Hour: true}
	if !allowed[duration] {
		return DownloadLink{}, "", ErrInvalidDuration
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.state.Files[fileID]
	if !ok || record.Status != FileReady {
		return DownloadLink{}, "", ErrNotFound
	}
	now := s.now().UTC()
	if !now.Before(record.ExpiresAt) {
		return DownloadLink{}, "", ErrGone
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return DownloadLink{}, "", err
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	id, err := randomID("link_", 18)
	if err != nil {
		return DownloadLink{}, "", err
	}
	expires := now.Add(duration)
	if record.ExpiresAt.Before(expires) {
		expires = record.ExpiresAt
	}
	link := DownloadLink{ID: id, FileID: fileID, TokenHash: tokenDigest(fileID, token), CreatedBy: createdBy, CreatedAt: now, ExpiresAt: expires}
	commit := func() error {
		s.state.Links[id] = link
		if err := s.persistLocked(); err != nil {
			delete(s.state.Links, id)
			return err
		}
		return nil
	}
	var commitErr error
	if guard == nil {
		commitErr = commit()
	} else {
		commitErr = guard(commit)
	}
	if commitErr != nil {
		return DownloadLink{}, "", commitErr
	}
	return publicLink(link), token, nil
}

func (s *Service) ListLinks(fileID string) ([]DownloadLink, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.state.Files[fileID]; !ok {
		return nil, ErrNotFound
	}
	links := []DownloadLink{}
	for _, link := range s.state.Links {
		if link.FileID == fileID {
			links = append(links, publicLink(link))
		}
	}
	sort.Slice(links, func(i, j int) bool { return links[i].CreatedAt.After(links[j].CreatedAt) })
	return links, nil
}

func (s *Service) RevokeLink(fileID, linkID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	link, ok := s.state.Links[linkID]
	if !ok || link.FileID != fileID {
		return ErrNotFound
	}
	if link.RevokedAt == nil {
		now := s.now().UTC()
		link.RevokedAt = &now
		s.state.Links[linkID] = link
	}
	return s.persistLocked()
}

func (s *Service) OpenPublicFile(fileID, token string) (*os.File, FileRecord, error) {
	digest := tokenDigest(fileID, token)
	s.mu.RLock()
	record, ok := s.state.Files[fileID]
	if !ok || record.Status != FileReady {
		s.mu.RUnlock()
		return nil, FileRecord{}, ErrNotFound
	}
	now := s.now()
	matched := false
	gone := false
	for _, link := range s.state.Links {
		if link.FileID != fileID || subtle.ConstantTimeCompare([]byte(link.TokenHash), []byte(digest)) != 1 {
			continue
		}
		matched = true
		gone = link.RevokedAt != nil || !now.Before(link.ExpiresAt) || !now.Before(record.ExpiresAt)
		break
	}
	if !matched {
		s.mu.RUnlock()
		return nil, FileRecord{}, ErrNotFound
	}
	if gone {
		s.mu.RUnlock()
		return nil, FileRecord{}, ErrGone
	}
	f, err := os.Open(s.objectPath(fileID))
	s.mu.RUnlock()
	if err != nil {
		return nil, FileRecord{}, ErrNotFound
	}
	return f, record, nil
}

func (s *Service) CleanupExpired() error {
	s.mu.RLock()
	now := s.now()
	ids := []string{}
	for id, record := range s.state.Files {
		if !now.Before(record.ExpiresAt) || record.Status == FileDeleteFailed {
			ids = append(ids, id)
		}
	}
	s.mu.RUnlock()
	var errs []error
	for _, id := range ids {
		if err := s.Delete(id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) objectPath(id string) string { return filepath.Join(s.objectsDir, id+".blob") }

func (s *Service) persistLocked() error {
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.metadataPath + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0600); err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, s.metadataPath)
}

func validName(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 || strings.ContainsAny(name, "/\\") {
		return false
	}
	for _, r := range name {
		if r == 0 || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func randomID(prefix string, n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func tokenDigest(fileID, token string) string {
	sum := sha256.Sum256([]byte("homeagent-fileshare-link-v1\x00" + fileID + "\x00" + token))
	return hex.EncodeToString(sum[:])
}

func publicLink(link DownloadLink) DownloadLink { link.TokenHash = ""; return link }

type quotaWriter struct {
	service        *Service
	dst            io.Writer
	acquired       *int64
	sinceDiskCheck int64
}

func (w *quotaWriter) Write(p []byte) (int, error) {
	w.service.mu.Lock()
	need := int64(len(p))
	if w.service.used+w.service.reserved+need > w.service.quota {
		w.service.mu.Unlock()
		return 0, ErrInsufficientStorage
	}
	w.sinceDiskCheck += need
	if *w.acquired == 0 || w.sinceDiskCheck >= 16*1024*1024 {
		if available, err := w.service.diskAvailable(w.service.dir); err == nil && available < need+DiskSafetyBytes {
			w.service.mu.Unlock()
			return 0, ErrInsufficientStorage
		}
		w.sinceDiskCheck = 0
	}
	w.service.reserved += need
	*w.acquired += need
	w.service.mu.Unlock()

	n, err := w.dst.Write(p)
	if n < len(p) {
		unused := int64(len(p) - n)
		w.service.mu.Lock()
		w.service.reserved -= unused
		*w.acquired -= unused
		w.service.mu.Unlock()
	}
	return n, err
}
