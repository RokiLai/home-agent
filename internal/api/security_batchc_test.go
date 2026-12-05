package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeagent/internal/alerting"
	"homeagent/internal/auth"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/githubrelease"
	"homeagent/internal/health"
	"homeagent/internal/sshsync"
	"homeagent/internal/upgradeplan"
	"homeagent/internal/versionstatus"
)

func TestSecurityBatchC_MultiTenantBatchOpsCancelAndAuditIsolation(t *testing.T) {
	s, sm, _, r, b := setupTestServerWithAuth(t)
	tempDir := t.TempDir()

	cmdRepo, err := commandfile.Open(filepath.Join(tempDir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.Commands = command.NewService(cmdRepo, nil)
	s.UpgradePlans = upgradeplan.NewService()

	rawHash := strings.Repeat("b", 64)
	mockGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/repos/RokiLai/home-agent/releases":
			_ = json.NewEncoder(w).Encode([]githubrelease.Release{
				{ID: 12, TagName: "agent-v0.7.0", Assets: apiTestReleaseAssets(githubrelease.ComponentAgent)},
			})
		case strings.HasSuffix(req.URL.Path, ".sha256"):
			_, _ = fmt.Fprintf(w, "%s  artifact\n", rawHash)
		default:
			http.NotFound(w, req)
		}
	}))
	defer mockGitHub.Close()

	ghClient := githubrelease.NewClient(githubrelease.Config{Repo: "RokiLai/home-agent", APIBase: mockGitHub.URL})
	verStatus, err := versionstatus.NewService(ghClient, versionstatus.FileRepository{Path: filepath.Join(tempDir, "versions.json")}, "v0.6.14", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := verStatus.Refresh(context.Background(), githubrelease.ComponentAgent, true)
	if err != nil {
		t.Fatal(err)
	}
	s.GitHubReleaseClient = ghClient
	s.VersionStatus = verStatus

	ownerUser, _ := sm.GetUserByUsername("admin")
	otherAdmin, err := sm.CreateUser("batchc-admin", "Password123!", auth.RoleAdmin, ownerUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownerCookie := sessionCookieFor(t, sm, "admin", "AdminPass123!")
	otherCookie := sessionCookieFor(t, sm, otherAdmin.Username, "Password123!")

	for _, d := range []device.Device{
		{ID: "dev-owner", OwnerUserID: ownerUser.ID, Hostname: "h1", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY1"},
		{ID: "dev-read", OwnerUserID: ownerUser.ID, Hostname: "h2", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY2"},
		{ID: "dev-own", OwnerUserID: otherAdmin.ID, Hostname: "h3", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY3"},
	} {
		if _, err := r.Save(d); err != nil {
			t.Fatal(err)
		}
		_, unsub := b.Subscribe(d.ID)
		defer unsub()
	}
	if _, err := r.SetGrant("dev-read", otherAdmin.ID, device.GrantLevelRead, ownerUser.ID); err != nil {
		t.Fatal(err)
	}

	h := s.Handler()

	// Record an owner action in audit log before otherAdmin queries audit logs.
	s.recordAudit(nil, auth.AuditEvent{
		ActorUserID:  ownerUser.ID,
		ActorRole:    auth.RoleOwner,
		Action:       auth.ActionUserCreate,
		ResourceType: "user",
		ResourceID:   otherAdmin.ID,
		Status:       "success",
	})

	// 1. syncAll as otherAdmin must target only dev-own (never read-only dev-read or dev-owner).
	reqSync := httptest.NewRequest(http.MethodPost, "/api/v1/sync", nil)
	reqSync.AddCookie(otherCookie)
	wSync := httptest.NewRecorder()
	h.ServeHTTP(wSync, reqSync)
	if wSync.Code != http.StatusOK {
		t.Fatalf("syncAll status = %d: %s", wSync.Code, wSync.Body.String())
	}
	var syncBody struct {
		Commands []command.Command `json:"commands"`
	}
	if err := json.NewDecoder(wSync.Body).Decode(&syncBody); err != nil {
		t.Fatal(err)
	}
	if len(syncBody.Commands) != 1 || syncBody.Commands[0].DeviceID != "dev-own" {
		t.Fatalf("syncAll dispatched commands = %+v, want only dev-own", syncBody.Commands)
	}

	// 2. upgrade-all v1 as otherAdmin must skip read-only dev-read and dev-owner.
	reqUpgV1 := httptest.NewRequest(http.MethodPost, "/api/v1/devices/upgrade-all", strings.NewReader(`{"target_version":"v0.7.0","url":"`+mockGitHub.URL+`/agent","sha256":"`+rawHash+`"}`))
	reqUpgV1.AddCookie(otherCookie)
	wUpgV1 := httptest.NewRecorder()
	h.ServeHTTP(wUpgV1, reqUpgV1)
	if wUpgV1.Code != http.StatusOK {
		t.Fatalf("upgrade-all v1 status = %d: %s", wUpgV1.Code, wUpgV1.Body.String())
	}
	var upgV1Body struct {
		Triggered []string `json:"triggered"`
	}
	if err := json.NewDecoder(wUpgV1.Body).Decode(&upgV1Body); err != nil {
		t.Fatal(err)
	}
	if len(upgV1Body.Triggered) != 1 || upgV1Body.Triggered[0] != "dev-own" {
		t.Fatalf("upgrade-all v1 triggered = %v, want [dev-own]", upgV1Body.Triggered)
	}

	// Create an in-progress command on dev-read owned by ownerUser for cancel test.
	_, _, err = s.Commands.Create(command.CreateRequest{
		Kind: command.KindSSHKeys, DeviceID: "dev-read", RequestedBy: command.Actor{Type: "user", ID: ownerUser.ID},
		Request: json.RawMessage(`{}`), TimeoutPolicy: command.TimeoutPolicy{Accept: time.Minute, Finish: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	readCmds, err := s.Commands.List(command.Filter{DeviceID: "dev-read", Limit: 10})
	if err != nil || len(readCmds.Commands) == 0 {
		t.Fatalf("list dev-read cmds: err=%v len=%d", err, len(readCmds.Commands))
	}

	// 3. cancelCommand as otherAdmin on dev-read (read grant only) must fail 403.
	reqCancel := httptest.NewRequest(http.MethodPost, "/api/v1/commands/"+string(readCmds.Commands[0].ID)+"/cancel", nil)
	reqCancel.AddCookie(otherCookie)
	wCancel := httptest.NewRecorder()
	h.ServeHTTP(wCancel, reqCancel)
	if wCancel.Code != http.StatusForbidden {
		t.Fatalf("cancelCommand on read-only granted device = %d, want 403: %s", wCancel.Code, wCancel.Body.String())
	}

	// 4. upgrade-batch v2 as otherAdmin targeting dev-read must be rejected (400 device_not_found_or_forbidden).
	reqUpgV2Bad := httptest.NewRequest(http.MethodPost, "/api/v2/devices/upgrade-batch", strings.NewReader(`{"snapshot_id":"`+snap.SnapshotID+`","device_ids":["dev-read"]}`))
	reqUpgV2Bad.AddCookie(otherCookie)
	wUpgV2Bad := httptest.NewRecorder()
	h.ServeHTTP(wUpgV2Bad, reqUpgV2Bad)
	if wUpgV2Bad.Code != http.StatusBadRequest {
		t.Fatalf("v2 upgrade-batch on read-only device = %d, want 400: %s", wUpgV2Bad.Code, wUpgV2Bad.Body.String())
	}

	// 5. UpgradePlans list/get tenant isolation.
	ownerPlan, _, err := s.UpgradePlans.CreatePlan(upgradeplan.CreatePlanRequest{DeviceID: "dev-owner", TargetVersion: "v0.7.0"})
	if err != nil {
		t.Fatal(err)
	}
	ownPlan, _, err := s.UpgradePlans.CreatePlan(upgradeplan.CreatePlanRequest{DeviceID: "dev-own", TargetVersion: "v0.7.0"})
	if err != nil {
		t.Fatal(err)
	}

	reqListPlans := httptest.NewRequest(http.MethodGet, "/api/v1/upgrade-plans", nil)
	reqListPlans.AddCookie(otherCookie)
	wListPlans := httptest.NewRecorder()
	h.ServeHTTP(wListPlans, reqListPlans)
	if wListPlans.Code != http.StatusOK {
		t.Fatalf("listUpgradePlans status = %d", wListPlans.Code)
	}
	var gotPlans []upgradeplan.UpgradePlan
	if err := json.NewDecoder(wListPlans.Body).Decode(&gotPlans); err != nil {
		t.Fatal(err)
	}
	if len(gotPlans) != 1 || gotPlans[0].PlanID != ownPlan.PlanID {
		t.Fatalf("listUpgradePlans leaked non-visible plans: %+v", gotPlans)
	}

	reqGetOwnerPlan := httptest.NewRequest(http.MethodGet, "/api/v1/upgrade-plans/"+ownerPlan.PlanID, nil)
	reqGetOwnerPlan.AddCookie(otherCookie)
	wGetOwnerPlan := httptest.NewRecorder()
	h.ServeHTTP(wGetOwnerPlan, reqGetOwnerPlan)
	if wGetOwnerPlan.Code != http.StatusNotFound {
		t.Fatalf("getUpgradePlan on hidden device = %d, want 404", wGetOwnerPlan.Code)
	}

	// Owner can still see both plans.
	reqOwnerPlans := httptest.NewRequest(http.MethodGet, "/api/v1/upgrade-plans", nil)
	reqOwnerPlans.AddCookie(ownerCookie)
	wOwnerPlans := httptest.NewRecorder()
	h.ServeHTTP(wOwnerPlans, reqOwnerPlans)
	var ownerGotPlans []upgradeplan.UpgradePlan
	_ = json.NewDecoder(wOwnerPlans.Body).Decode(&ownerGotPlans)
	if len(ownerGotPlans) != 2 {
		t.Fatalf("owner upgrade-plans len = %d, want 2", len(ownerGotPlans))
	}

	// 6. Audit logs filtered for non-Owner.
	reqAuditOther := httptest.NewRequest(http.MethodGet, "/api/v1/audit/logs", nil)
	reqAuditOther.AddCookie(otherCookie)
	wAuditOther := httptest.NewRecorder()
	h.ServeHTTP(wAuditOther, reqAuditOther)
	if wAuditOther.Code != http.StatusOK {
		t.Fatalf("audit logs status = %d", wAuditOther.Code)
	}
	var auditOther struct {
		Events []auth.AuditEvent `json:"events"`
	}
	if err := json.NewDecoder(wAuditOther.Body).Decode(&auditOther); err != nil {
		t.Fatal(err)
	}
	for _, ev := range auditOther.Events {
		if ev.ActorUserID != otherAdmin.ID {
			t.Fatalf("non-owner saw audit event from %q: %+v", ev.ActorUserID, ev)
		}
	}
}

func TestSecurityBatchC_HealthSummaryAndSilencesTenantIsolation(t *testing.T) {
	s, sm, _, r, _ := setupTestServerWithAuth(t)
	dir := t.TempDir()
	healthRepo, err := health.NewFileRepository(filepath.Join(dir, "health"))
	if err != nil {
		t.Fatal(err)
	}
	s.Health = health.NewService(health.ServiceConfig{Config: health.DefaultEvaluatorConfig(), Repo: healthRepo})
	alertRepo, err := alerting.NewFileRepository(filepath.Join(dir, "alerting"))
	if err != nil {
		t.Fatal(err)
	}
	s.Alerting = alerting.NewService(alerting.ServiceConfig{Repo: alertRepo})

	ownerUser, _ := sm.GetUserByUsername("admin")
	otherAdmin, err := sm.CreateUser("alert-admin", "Password123!", auth.RoleAdmin, ownerUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownerCookie := sessionCookieFor(t, sm, "admin", "AdminPass123!")
	otherCookie := sessionCookieFor(t, sm, otherAdmin.Username, "Password123!")

	for _, d := range []device.Device{
		{ID: "dev-owner", OwnerUserID: ownerUser.ID, Hostname: "h1", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY1"},
		{ID: "dev-read", OwnerUserID: ownerUser.ID, Hostname: "h2", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY2"},
		{ID: "dev-own", OwnerUserID: otherAdmin.ID, Hostname: "h3", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY3"},
	} {
		if _, err := r.Save(d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.SetGrant("dev-read", otherAdmin.ID, device.GrantLevelRead, ownerUser.ID); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	for _, snap := range []health.HealthSnapshot{
		{DeviceID: "dev-owner", Status: health.StatusOffline, EvaluatedAt: now, Since: now},
		{DeviceID: "dev-read", Status: health.StatusHealthy, EvaluatedAt: now, Since: now},
		{DeviceID: "dev-own", Status: health.StatusDegraded, EvaluatedAt: now, Since: now},
	} {
		if err := healthRepo.SaveSnapshot(context.Background(), snap); err != nil {
			t.Fatal(err)
		}
	}

	h := s.Handler()

	// 1. Health summary scoped to visible devices for non-owner.
	reqSumOther := httptest.NewRequest(http.MethodGet, "/api/v1/health/summary", nil)
	reqSumOther.AddCookie(otherCookie)
	wSumOther := httptest.NewRecorder()
	h.ServeHTTP(wSumOther, reqSumOther)
	var sumOther health.Summary
	_ = json.NewDecoder(wSumOther.Body).Decode(&sumOther)
	if sumOther.Total != 2 || sumOther.Healthy != 1 || sumOther.Degraded != 1 || sumOther.Offline != 0 {
		t.Fatalf("non-owner health summary = %+v, want Total=2 Healthy=1 Degraded=1 Offline=0", sumOther)
	}

	// Owner sees all 3.
	reqSumOwner := httptest.NewRequest(http.MethodGet, "/api/v1/health/summary", nil)
	reqSumOwner.AddCookie(ownerCookie)
	wSumOwner := httptest.NewRecorder()
	h.ServeHTTP(wSumOwner, reqSumOwner)
	var sumOwner health.Summary
	_ = json.NewDecoder(wSumOwner.Body).Decode(&sumOwner)
	if sumOwner.Total != 3 || sumOwner.Offline != 1 {
		t.Fatalf("owner health summary = %+v, want Total=3 Offline=1", sumOwner)
	}

	// 2. Silences isolation.
	starts := now.Add(-time.Minute).Format(time.RFC3339)
	ends := now.Add(time.Hour).Format(time.RFC3339)
	globalSil, err := s.Alerting.CreateSilence(context.Background(), alerting.Silence{StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour), CreatedBy: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	ownerDevSil, err := s.Alerting.CreateSilence(context.Background(), alerting.Silence{DeviceID: "dev-owner", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour), CreatedBy: "admin"})
	if err != nil {
		t.Fatal(err)
	}

	// Non-owner cannot create global silence.
	reqGlobalSil := httptest.NewRequest(http.MethodPost, "/api/v1/alerts/silences", strings.NewReader(fmt.Sprintf(`{"starts_at":%q,"ends_at":%q}`, starts, ends)))
	reqGlobalSil.AddCookie(otherCookie)
	wGlobalSil := httptest.NewRecorder()
	h.ServeHTTP(wGlobalSil, reqGlobalSil)
	if wGlobalSil.Code != http.StatusForbidden {
		t.Fatalf("non-owner global silence create = %d, want 403", wGlobalSil.Code)
	}

	// Non-owner cannot create silence on read-only granted device.
	reqReadSil := httptest.NewRequest(http.MethodPost, "/api/v1/alerts/silences", strings.NewReader(fmt.Sprintf(`{"device_id":"dev-read","starts_at":%q,"ends_at":%q}`, starts, ends)))
	reqReadSil.AddCookie(otherCookie)
	wReadSil := httptest.NewRecorder()
	h.ServeHTTP(wReadSil, reqReadSil)
	if wReadSil.Code != http.StatusForbidden {
		t.Fatalf("non-owner read-grant silence create = %d, want 403", wReadSil.Code)
	}

	// Non-owner can create silence on owned device.
	reqOwnSil := httptest.NewRequest(http.MethodPost, "/api/v1/alerts/silences", strings.NewReader(fmt.Sprintf(`{"device_id":"dev-own","starts_at":%q,"ends_at":%q}`, starts, ends)))
	reqOwnSil.AddCookie(otherCookie)
	wOwnSil := httptest.NewRecorder()
	h.ServeHTTP(wOwnSil, reqOwnSil)
	if wOwnSil.Code != http.StatusCreated {
		t.Fatalf("non-owner own silence create = %d: %s", wOwnSil.Code, wOwnSil.Body.String())
	}
	var ownSil alerting.Silence
	_ = json.NewDecoder(wOwnSil.Body).Decode(&ownSil)

	// List silences returns only dev-own silence to otherAdmin.
	reqListSil := httptest.NewRequest(http.MethodGet, "/api/v1/alerts/silences", nil)
	reqListSil.AddCookie(otherCookie)
	wListSil := httptest.NewRecorder()
	h.ServeHTTP(wListSil, reqListSil)
	var listSilBody struct {
		Silences []alerting.Silence `json:"silences"`
	}
	_ = json.NewDecoder(wListSil.Body).Decode(&listSilBody)
	if len(listSilBody.Silences) != 1 || listSilBody.Silences[0].ID != ownSil.ID {
		t.Fatalf("non-owner list silences = %+v, want only %s", listSilBody.Silences, ownSil.ID)
	}

	// Non-owner cannot delete global silence (403) or hidden owner device silence (404), but can delete own (200).
	reqDelGlobal := httptest.NewRequest(http.MethodDelete, "/api/v1/alerts/silences/"+globalSil.ID, nil)
	reqDelGlobal.AddCookie(otherCookie)
	wDelGlobal := httptest.NewRecorder()
	h.ServeHTTP(wDelGlobal, reqDelGlobal)
	if wDelGlobal.Code != http.StatusForbidden {
		t.Fatalf("delete global silence = %d, want 403", wDelGlobal.Code)
	}

	reqDelOwner := httptest.NewRequest(http.MethodDelete, "/api/v1/alerts/silences/"+ownerDevSil.ID, nil)
	reqDelOwner.AddCookie(otherCookie)
	wDelOwner := httptest.NewRecorder()
	h.ServeHTTP(wDelOwner, reqDelOwner)
	if wDelOwner.Code != http.StatusNotFound {
		t.Fatalf("delete owner device silence = %d, want 404", wDelOwner.Code)
	}

	reqDelOwn := httptest.NewRequest(http.MethodDelete, "/api/v1/alerts/silences/"+ownSil.ID, nil)
	reqDelOwn.AddCookie(otherCookie)
	wDelOwn := httptest.NewRecorder()
	h.ServeHTTP(wDelOwn, reqDelOwn)
	if wDelOwn.Code != http.StatusOK {
		t.Fatalf("delete own device silence = %d, want 200", wDelOwn.Code)
	}
}

func TestSecurityBatchC_SSHKeyScopingAndGrantBroadcast(t *testing.T) {
	s, sm, _, r, b := setupTestServerWithAuth(t)
	ownerUser, _ := sm.GetUserByUsername("admin")
	u2, err := sm.CreateUser("peer-admin", "Password123!", auth.RoleAdmin, ownerUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownerCookie := sessionCookieFor(t, sm, "admin", "AdminPass123!")

	for _, d := range []device.Device{
		{ID: "dev-u1-a", OwnerUserID: ownerUser.ID, Hostname: "u1a", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_U1A"},
		{ID: "dev-u1-b", OwnerUserID: ownerUser.ID, Hostname: "u1b", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_U1B"},
		{ID: "dev-u2", OwnerUserID: u2.ID, Hostname: "u2", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_U2"},
	} {
		if _, err := r.Save(d); err != nil {
			t.Fatal(err)
		}
	}

	payload, err := s.keySyncSnapshot().payload("dev-u1-a")
	if err != nil {
		t.Fatal(err)
	}
	hasKey := func(p sshsync.KeySyncPayload, pub string) bool {
		for _, k := range p.Keys {
			if k.PublicKey == pub {
				return true
			}
		}
		return false
	}
	if !hasKey(payload, "ssh-ed25519 KEY_U1A") || !hasKey(payload, "ssh-ed25519 KEY_U1B") || hasKey(payload, "ssh-ed25519 KEY_U2") {
		t.Fatalf("unexpected scoped keyset before grant: %+v", payload.Keys)
	}

	ch, unsub := b.Subscribe("dev-u1-a")
	defer unsub()

	h := s.Handler()
	reqGrant := httptest.NewRequest(http.MethodPut, "/api/v1/devices/dev-u1-a/grants/"+u2.ID, strings.NewReader(`{"level":"operate"}`))
	reqGrant.AddCookie(ownerCookie)
	wGrant := httptest.NewRecorder()
	h.ServeHTTP(wGrant, reqGrant)
	if wGrant.Code != http.StatusOK {
		t.Fatalf("putDeviceGrant status = %d: %s", wGrant.Code, wGrant.Body.String())
	}

	select {
	case ev := <-ch:
		var pushed sshsync.KeySyncPayload
		if err := json.Unmarshal([]byte(ev.Data), &pushed); err != nil {
			t.Fatal(err)
		}
		if !hasKey(pushed, "ssh-ed25519 KEY_U2") {
			t.Fatalf("operate grant did not push u2 key via broadcastKeySync: %+v", pushed.Keys)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for key_sync broadcast after grant")
	}

	reqRevoke := httptest.NewRequest(http.MethodDelete, "/api/v1/devices/dev-u1-a/grants/"+u2.ID, nil)
	reqRevoke.AddCookie(ownerCookie)
	wRevoke := httptest.NewRecorder()
	h.ServeHTTP(wRevoke, reqRevoke)
	if wRevoke.Code != http.StatusNoContent {
		t.Fatalf("deleteDeviceGrant status = %d: %s", wRevoke.Code, wRevoke.Body.String())
	}

	select {
	case ev := <-ch:
		var pushed sshsync.KeySyncPayload
		if err := json.Unmarshal([]byte(ev.Data), &pushed); err != nil {
			t.Fatal(err)
		}
		if hasKey(pushed, "ssh-ed25519 KEY_U2") {
			t.Fatalf("grant revoke did not remove u2 key via broadcastKeySync: %+v", pushed.Keys)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for key_sync broadcast after grant revoke")
	}
}

func TestSecurityBatchC_AllowPublicDownloadCleanupAndBound(t *testing.T) {
	s := &Server{}
	expired := time.Now().Add(-2 * time.Minute)
	s.fileDownloadRates = make(map[string]*downloadRateWindow, maxFileDownloadRateEntries)
	for i := 0; i < maxFileDownloadRateEntries; i++ {
		s.fileDownloadRates[fmt.Sprintf("198.51.100.%d", i)] = &downloadRateWindow{started: expired, count: 10}
	}

	if !s.allowPublicDownload("203.0.113.1") {
		t.Fatal("expected expired entries to be purged so new client is allowed")
	}
	if len(s.fileDownloadRates) != 1 {
		t.Fatalf("expected 1 active entry after purging expired windows, got %d", len(s.fileDownloadRates))
	}

	activeNow := time.Now()
	s.fileDownloadRates = make(map[string]*downloadRateWindow, maxFileDownloadRateEntries)
	s.fileDownloadLastCleanup = activeNow
	for i := 0; i < maxFileDownloadRateEntries; i++ {
		s.fileDownloadRates[fmt.Sprintf("203.0.113.%d", i)] = &downloadRateWindow{started: activeNow, count: 1}
	}
	if !s.allowPublicDownload("203.0.113.0") {
		t.Fatal("existing active IP below threshold must still be allowed")
	}
	if s.allowPublicDownload("192.0.2.250") {
		t.Fatal("brand new IP must be rejected when active map reaches cap")
	}
	if len(s.fileDownloadRates) != maxFileDownloadRateEntries {
		t.Fatalf("map exceeded cap %d: got %d", maxFileDownloadRateEntries, len(s.fileDownloadRates))
	}
}
