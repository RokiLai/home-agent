package main

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homeagent/internal/auth"
)

type stubMySQLUserBackend struct {
	users       map[string]*auth.User
	failListErr error
	failSaveErr error
}

func (s *stubMySQLUserBackend) ListUsers() ([]*auth.User, error) {
	if s.failListErr != nil {
		return nil, s.failListErr
	}
	out := make([]*auth.User, 0, len(s.users))
	for _, u := range s.users {
		cp := *u
		out = append(out, &cp)
	}
	return out, nil
}

func (s *stubMySQLUserBackend) SaveUser(u *auth.User) error {
	if s.failSaveErr != nil {
		return s.failSaveErr
	}
	if s.users == nil {
		s.users = make(map[string]*auth.User)
	}
	cp := *u
	s.users[cp.ID] = &cp
	return nil
}

func (s *stubMySQLUserBackend) DeleteUser(id string) error {
	if s.failSaveErr != nil {
		return s.failSaveErr
	}
	delete(s.users, id)
	return nil
}

func TestSyncMySQLUsersBackfillsMissingAndNewerLegacyUsersOnce(t *testing.T) {
	restore := auth.SetBcryptCostForTest(4)
	defer restore()

	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	sm, err := auth.NewSessionManager(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := sm.InitAdminBootstrap("admin", "AdminPass123!"); err != nil || !created {
		t.Fatalf("InitAdminBootstrap created=%v err=%v", created, err)
	}
	adminUser, err := sm.GetUserByUsername("admin")
	if err != nil {
		t.Fatal(err)
	}
	rokiUser, err := sm.CreateUser("roki", "RokiPass123!", auth.RoleOwner, adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate MySQL containing only an older copy of admin (roki missing from MySQL).
	olderAdmin := *adminUser
	olderAdmin.PasswordHash = "stale-hash"
	olderAdmin.UpdatedAt = adminUser.UpdatedAt.Add(-1 * time.Hour)
	backend := &stubMySQLUserBackend{
		users: map[string]*auth.User{
			olderAdmin.ID: &olderAdmin,
		},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := syncMySQLUsers(dir, sm, backend, logger); err != nil {
		t.Fatalf("syncMySQLUsers failed: %v", err)
	}

	if backend.users[rokiUser.ID] == nil || !auth.CheckPassword(backend.users[rokiUser.ID].PasswordHash, "RokiPass123!") {
		t.Fatalf("expected roki backfilled to MySQL with valid hash, got %+v", backend.users[rokiUser.ID])
	}
	if !auth.CheckPassword(backend.users[adminUser.ID].PasswordHash, "AdminPass123!") {
		t.Fatalf("expected newer local admin synced to MySQL, got %+v", backend.users[adminUser.ID])
	}
	if !isMySQLUsersBackfillCompleted(dir) {
		t.Fatal("expected backfill completion marker written")
	}

	// Verify DeleteUser after sync also persists through attached backend and marker prevents resurrection.
	if err := sm.DeleteUser(rokiUser.ID); err != nil {
		t.Fatalf("DeleteUser failed: %v", err)
	}
	// Put roki back ONLY into stale auth.json on disk while marker exists and MySQL stays deleted.
	tmpSM, err := auth.NewSessionManager(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := tmpSM.ReplaceUsers([]*auth.User{adminUser, rokiUser}); err != nil {
		t.Fatal(err)
	}
	restarted, err := auth.NewSessionManager(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.GetUser(rokiUser.ID); err != nil {
		t.Fatalf("expected stale roki loaded from auth.json before sync: %v", err)
	}
	if err := syncMySQLUsers(dir, restarted, backend, logger); err != nil {
		t.Fatalf("second syncMySQLUsers failed: %v", err)
	}
	if _, err := restarted.GetUser(rokiUser.ID); !errors.Is(err, auth.ErrUserNotFound) {
		t.Fatalf("deleted user resurrected when backfill marker already exists: err=%v", err)
	}
	if backend.users[rokiUser.ID] != nil {
		t.Fatal("deleted user resurrected in backend after completed backfill")
	}
}

func TestSyncMySQLUsersFailureLeavesMarkerUnwrittenAndAuthUntouched(t *testing.T) {
	restore := auth.SetBcryptCostForTest(4)
	defer restore()

	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	sm, err := auth.NewSessionManager(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := sm.InitAdminBootstrap("admin", "AdminPass123!"); err != nil || !created {
		t.Fatalf("InitAdminBootstrap created=%v err=%v", created, err)
	}
	adminUser, _ := sm.GetUserByUsername("admin")
	rokiUser, err := sm.CreateUser("roki", "RokiPass123!", auth.RoleOwner, adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeRaw, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}

	backend := &stubMySQLUserBackend{
		users:       map[string]*auth.User{adminUser.ID: adminUser},
		failSaveErr: errors.New("mysql save failed"),
	}
	if err := syncMySQLUsers(dir, sm, backend, nil); err == nil {
		t.Fatal("expected error when SaveUser fails during backfill")
	}
	if isMySQLUsersBackfillCompleted(dir) {
		t.Fatal("marker must not be written when backfill SaveUser fails")
	}
	afterRaw, err := os.ReadFile(authPath)
	if err != nil || string(afterRaw) != string(beforeRaw) {
		t.Fatalf("auth.json modified after failed backfill")
	}
	if _, err := sm.GetUser(rokiUser.ID); err != nil {
		t.Fatalf("roki should remain intact in SessionManager after failed backfill: %v", err)
	}
}
