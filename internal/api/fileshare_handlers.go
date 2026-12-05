package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/fileaccess"
	"homeagent/internal/fileshare"
)

const fileUploadProtocolOverhead int64 = 1 << 20

const (
	actionFileUpload     = "file.upload"
	actionFileDelete     = "file.delete"
	actionFileLinkCreate = "file.link_create"
	actionFileLinkRevoke = "file.link_revoke"
	actionFileSettings   = "file.settings_update"
)

const maxFileDownloadRateEntries = 4096

type downloadRateWindow struct {
	started time.Time
	count   int
}

func (s *Server) requireFileShare(w http.ResponseWriter) *fileshare.Service {
	service := s.FileShare
	if service == nil && s.FileShareProvider != nil {
		service = s.FileShareProvider()
	}
	if service == nil {
		http.Error(w, `{"error":"file_service_unavailable"}`, http.StatusServiceUnavailable)
		return nil
	}
	return service
}

func (s *Server) authorizeFileWrite(w http.ResponseWriter, r *http.Request) bool {
	_, role, ok := fileActor(r)
	if ok && role == auth.RoleViewer {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return false
	}
	return true
}

func (s *Server) authorizeFileManage(w http.ResponseWriter, r *http.Request, service *fileshare.Service, fileID string) bool {
	userID, role, ok := fileActor(r)
	if !ok || (role == "" && s.SessionManager == nil) {
		return true
	}
	if role == auth.RoleViewer {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return false
	}
	if role == auth.RoleOwner {
		return true
	}
	record, err := service.GetRecord(fileID)
	if err != nil {
		if errors.Is(err, fileshare.ErrNotFound) {
			return true
		}
		s.writeFileError(w, err)
		return false
	}
	if record.UploadedBy != userID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return false
	}
	return true
}

func (s *Server) uploadFile(w http.ResponseWriter, r *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	if !s.authorizeFileWrite(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, fileshare.DefaultQuotaBytes+fileUploadProtocolOverhead)
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, `{"error":"invalid_multipart"}`, http.StatusBadRequest)
		return
	}
	part, err := mr.NextPart()
	if err != nil || part.FormName() != "file" || part.FileName() == "" {
		http.Error(w, `{"error":"single_file_required"}`, http.StatusBadRequest)
		return
	}
	userID := fileActorID(r)
	record, err := service.UploadWithCommitGuard(part.FileName(), part.Header.Get("Content-Type"), userID, 0, part, s.fileCommitGuard(r))
	_ = part.Close()
	if err != nil {
		s.writeFileError(w, err)
		return
	}
	extra, nextErr := mr.NextPart()
	if nextErr != io.EOF {
		if extra != nil {
			_ = extra.Close()
		}
		_ = service.Delete(record.ID)
		http.Error(w, `{"error":"single_file_required"}`, http.StatusBadRequest)
		return
	}
	s.recordFileAudit(r, actionFileUpload, record.ID, userID, "success")
	writeJSON(w, http.StatusCreated, record)
}

func (s *Server) listFiles(w http.ResponseWriter, _ *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	files, usage := service.List()
	writeJSON(w, http.StatusOK, map[string]any{"files": files, "quota_bytes": usage.QuotaBytes, "used_bytes": usage.UsedBytes, "reserved_bytes": usage.ReservedBytes})
}

func (s *Server) downloadFile(w http.ResponseWriter, r *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	f, record, err := service.OpenFile(r.PathValue("id"))
	if err != nil {
		s.writeFileError(w, err)
		return
	}
	defer f.Close()
	s.serveDownload(w, r, f, record)
}

func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	id := r.PathValue("id")
	if !s.authorizeFileManage(w, r, service, id) {
		return
	}
	if err := service.Delete(id); err != nil {
		s.writeFileError(w, err)
		return
	}
	actor := auth.GetActorFromContext(r.Context())
	actorID := ""
	if actor != nil {
		actorID = actor.UserID
	}
	s.recordFileAudit(r, actionFileDelete, id, actorID, "success")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) createFileLink(w http.ResponseWriter, r *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	fileID := r.PathValue("id")
	if !s.authorizeFileManage(w, r, service, fileID) {
		return
	}
	var req struct {
		ExpiresInSeconds int64 `json:"expires_in_seconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
		return
	}
	actorID := fileActorID(r)
	link, token, err := service.CreateLinkWithCommitGuard(fileID, actorID, time.Duration(req.ExpiresInSeconds)*time.Second, s.fileCommitGuard(r))
	if err != nil {
		s.writeFileError(w, err)
		return
	}
	base := strings.TrimRight(s.PublicURL, "/")
	if base == "" {
		base = "https://homeagent.rokilai.online"
	}
	downloadURL := fmt.Sprintf("%s/api/v1/public/files/%s/download?token=%s", base, url.PathEscape(link.FileID), url.QueryEscape(token))
	s.recordFileAudit(r, actionFileLinkCreate, link.ID, actorID, "success")
	writeJSON(w, http.StatusCreated, map[string]any{"id": link.ID, "download_url": downloadURL, "expires_at": link.ExpiresAt})
}

func (s *Server) listFileLinks(w http.ResponseWriter, r *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	fileID := r.PathValue("id")
	if !s.authorizeFileManage(w, r, service, fileID) {
		return
	}
	links, err := service.ListLinks(fileID)
	if err != nil {
		s.writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"links": links})
}

func (s *Server) revokeFileLink(w http.ResponseWriter, r *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	fileID := r.PathValue("id")
	if !s.authorizeFileManage(w, r, service, fileID) {
		return
	}
	if err := service.RevokeLink(fileID, r.PathValue("link_id")); err != nil {
		s.writeFileError(w, err)
		return
	}
	actor := auth.GetActorFromContext(r.Context())
	actorID := ""
	if actor != nil {
		actorID = actor.UserID
	}
	s.recordFileAudit(r, actionFileLinkRevoke, r.PathValue("link_id"), actorID, "success")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getFileSettings(w http.ResponseWriter, _ *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	_, usage := service.List()
	writeJSON(w, http.StatusOK, map[string]any{"retention_days": service.Settings().RetentionDays, "revision": service.Settings().Revision, "quota_bytes": usage.QuotaBytes, "used_bytes": usage.UsedBytes, "reserved_bytes": usage.ReservedBytes})
}

func (s *Server) putFileSettings(w http.ResponseWriter, r *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	actor := auth.GetActorFromContext(r.Context())
	if actor == nil || !auth.RoleHasPermission(actor.Role, auth.PermInstanceSettingsManage) {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}
	var next fileshare.Settings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&next); err != nil {
		http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
		return
	}
	updated, err := service.UpdateSettings(next)
	if err != nil {
		s.writeFileError(w, err)
		return
	}
	actorID := actor.UserID
	s.recordFileAudit(r, actionFileSettings, "global", actorID, "success")
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) downloadPublicFile(w http.ResponseWriter, r *http.Request) {
	service := s.requireFileShare(w)
	if service == nil {
		return
	}
	if !s.allowPublicDownload(auth.ExtractClientIP(r)) {
		http.Error(w, `{"error":"too_many_requests"}`, http.StatusTooManyRequests)
		return
	}
	select {
	case s.fileDownloadSlots <- struct{}{}:
		defer func() { <-s.fileDownloadSlots }()
	default:
		http.Error(w, `{"error":"too_many_requests"}`, http.StatusTooManyRequests)
		return
	}
	f, record, err := service.OpenPublicFile(r.PathValue("id"), r.URL.Query().Get("token"))
	if err != nil {
		s.writeFileError(w, err)
		return
	}
	defer f.Close()
	s.serveDownload(w, r, f, record)
}

func (s *Server) allowPublicDownload(ip string) bool {
	s.fileShareOnce.Do(func() { s.fileDownloadSlots = make(chan struct{}, 16) })
	now := time.Now()
	s.fileDownloadRateMu.Lock()
	defer s.fileDownloadRateMu.Unlock()
	if s.fileDownloadRates == nil {
		s.fileDownloadRates = make(map[string]*downloadRateWindow)
		s.fileDownloadLastCleanup = now
	}
	if now.Sub(s.fileDownloadLastCleanup) >= time.Minute || len(s.fileDownloadRates) >= maxFileDownloadRateEntries {
		for k, w := range s.fileDownloadRates {
			if now.Sub(w.started) >= time.Minute {
				delete(s.fileDownloadRates, k)
			}
		}
		s.fileDownloadLastCleanup = now
	}
	window, exists := s.fileDownloadRates[ip]
	if !exists {
		if len(s.fileDownloadRates) >= maxFileDownloadRateEntries {
			return false
		}
		s.fileDownloadRates[ip] = &downloadRateWindow{started: now, count: 1}
		return true
	}
	if now.Sub(window.started) >= time.Minute {
		window.started = now
		window.count = 0
	}
	if window.count >= 60 {
		return false
	}
	window.count++
	return true
}

func (s *Server) serveDownload(w http.ResponseWriter, r *http.Request, f http.File, record fileshare.FileRecord) {
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": record.Name})
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.ServeContent(w, r, path.Base(record.Name), record.CreatedAt, f)
}

func (s *Server) writeFileError(w http.ResponseWriter, err error) {
	if errors.Is(err, fileaccess.ErrUnauthorized) || errors.Is(err, fileaccess.ErrUnavailable) {
		s.fileCredentialError(w, err)
		return
	}
	status, code := http.StatusInternalServerError, "file_operation_failed"
	switch {
	case errors.Is(err, fileshare.ErrNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, fileshare.ErrGone):
		status, code = http.StatusGone, "gone"
	case errors.Is(err, fileshare.ErrConflict):
		status, code = http.StatusConflict, "revision_conflict"
	case errors.Is(err, fileshare.ErrInsufficientStorage):
		status, code = http.StatusInsufficientStorage, "insufficient_storage"
	case errors.Is(err, fileshare.ErrInvalidName), errors.Is(err, fileshare.ErrInvalidSettings), errors.Is(err, fileshare.ErrInvalidDuration):
		status, code = http.StatusBadRequest, "invalid_request"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func (s *Server) recordFileAudit(r *http.Request, action, resourceID, actorID, status string) {
	actor := auth.GetActorFromContext(r.Context())
	role := auth.Role("")
	if actor != nil {
		role = actor.Role
	}
	s.recordAudit(r, auth.AuditEvent{ActorUserID: actorID, ActorRole: role, Action: action, ResourceType: "file", ResourceID: resourceID, Status: status})
}
