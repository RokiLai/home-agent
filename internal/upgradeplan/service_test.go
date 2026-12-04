package upgradeplan

import (
	"fmt"
	"sync"
	"testing"

	"homeagent/internal/command"
)

func TestUpgradePlanServiceLifecycle(t *testing.T) {
	svc := NewService()

	// 1. Create plan
	req := CreatePlanRequest{
		DeviceID:       "mac-node-1",
		RequestedBy:    command.Actor{Type: "user", ID: "u-admin"},
		IdempotencyKey: "idem-key-1",
		TargetVersion:  "v0.7.0",
		Snapshot: PlanSnapshot{
			TargetVersion: "v0.7.0",
			RequestDigest: "digest-1",
		},
	}

	plan, created, err := svc.CreatePlan(req)
	if err != nil {
		t.Fatalf("CreatePlan failed: %v", err)
	}
	if !created || plan.Stage != StageTargetPending || plan.PlanID == "" {
		t.Fatalf("unexpected plan after create: %+v", plan)
	}

	// 2. Idempotent create
	plan2, created2, err := svc.CreatePlan(req)
	if err != nil {
		t.Fatalf("idempotent CreatePlan failed: %v", err)
	}
	if created2 || plan2.PlanID != plan.PlanID {
		t.Fatalf("expected existing plan returned, got created=%v id=%s", created2, plan2.PlanID)
	}

	// 3. Idempotency conflict with different request digest
	conflictReq := req
	conflictReq.Snapshot.RequestDigest = "different-digest"
	if _, _, err := svc.CreatePlan(conflictReq); err != ErrIdempotencyConflict {
		t.Fatalf("expected ErrIdempotencyConflict, got %v", err)
	}

	// 4. Concurrency conflict on same device
	otherReq := CreatePlanRequest{
		DeviceID:      "mac-node-1",
		RequestedBy:   command.Actor{Type: "user", ID: "u-admin"},
		TargetVersion: "v0.8.0",
	}
	if _, _, err := svc.CreatePlan(otherReq); err != ErrPlanInProgress {
		t.Fatalf("expected ErrPlanInProgress, got %v", err)
	}

	// 5. Transition to Succeeded
	updated, err := svc.TransitionStage(plan.PlanID, plan.Revision, StageSucceeded, "")
	if err != nil {
		t.Fatalf("TransitionStage failed: %v", err)
	}
	if updated.Stage != StageSucceeded || !updated.Stage.Terminal() {
		t.Fatalf("unexpected stage after transition: %s", updated.Stage)
	}

	// 6. Now another plan can be created for the same device
	plan3, created3, err := svc.CreatePlan(otherReq)
	if err != nil {
		t.Fatalf("CreatePlan after terminal failed: %v", err)
	}
	if !created3 || plan3.PlanID == plan.PlanID {
		t.Fatalf("expected new plan created, got %+v", plan3)
	}

	// 7. Query active plan by device
	active, err := svc.GetActivePlanByDevice("mac-node-1")
	if err != nil {
		t.Fatalf("GetActivePlanByDevice failed: %v", err)
	}
	if active.PlanID != plan3.PlanID {
		t.Fatalf("expected active plan %s, got %s", plan3.PlanID, active.PlanID)
	}

	// 8. List filter
	list, err := svc.ListPlans(Filter{DeviceID: "mac-node-1"})
	if err != nil {
		t.Fatalf("ListPlans failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 plans in list, got %d", len(list))
	}
}

func TestUpgradePlanConcurrentCreatePlanNoDataRaceAndUniqueIDs(t *testing.T) {
	svc := NewService()

	seen := make(map[string]struct{}, 200)
	for i := 0; i < 200; i++ {
		p, created, err := svc.CreatePlan(CreatePlanRequest{
			DeviceID:      fmt.Sprintf("dev-%d", i),
			TargetVersion: "v0.7.0",
		})
		if err != nil || !created {
			t.Fatalf("CreatePlan %d failed: created=%v err=%v", i, created, err)
		}
		if _, dup := seen[p.PlanID]; dup {
			t.Fatalf("duplicate plan ID generated: %s", p.PlanID)
		}
		seen[p.PlanID] = struct{}{}
	}

	req := CreatePlanRequest{
		DeviceID:       "race-dev",
		RequestedBy:    command.Actor{Type: "admin", ID: "admin"},
		IdempotencyKey: "race-idem",
		TargetVersion:  "v0.7.0",
		Snapshot:       PlanSnapshot{TargetVersion: "v0.7.0", RequestDigest: "d1"},
	}
	base, _, err := svc.CreatePlan(req)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			p, _, err := svc.CreatePlan(req)
			if err == nil {
				_ = p.Stage
				_ = p.Revision
			}
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = svc.TransitionStage(base.PlanID, base.Revision, StageTargetRunning, "")
		_, _ = svc.TransitionStage(base.PlanID, base.Revision+1, StageSucceeded, "")
	}()
	wg.Wait()
}

func TestUpgradePlanBindCommandAndMatching(t *testing.T) {
	svc := NewService()

	targetPlan, created, err := svc.CreatePlan(CreatePlanRequest{
		DeviceID:      "dev-target",
		TargetVersion: "v0.7.0",
	})
	if err != nil || !created {
		t.Fatalf("CreatePlan target failed: created=%v err=%v", created, err)
	}
	if targetPlan.HasBoundCommand() {
		t.Fatalf("new plan without explicit command IDs should not have bound command: %+v", targetPlan)
	}
	if targetPlan.MatchesCommand("") || targetPlan.MatchesCommand(targetPlan.PlanID+":target") {
		t.Fatalf("unbound plan should not match synthetic or empty command IDs")
	}

	// Wrong revision must return ErrPlanConflict
	if _, err := svc.BindCommand(targetPlan.PlanID, targetPlan.Revision+1, "cmd-target-1"); err != ErrPlanConflict {
		t.Fatalf("expected ErrPlanConflict, got %v", err)
	}

	bound, err := svc.BindCommand(targetPlan.PlanID, targetPlan.Revision, "cmd-target-1")
	if err != nil {
		t.Fatalf("BindCommand failed: %v", err)
	}
	if bound.Revision != targetPlan.Revision+1 {
		t.Fatalf("expected revision %d, got %d", targetPlan.Revision+1, bound.Revision)
	}
	if bound.TargetCommandID == nil || *bound.TargetCommandID != "cmd-target-1" {
		t.Fatalf("expected TargetCommandID=cmd-target-1, got %v", bound.TargetCommandID)
	}
	if !bound.HasBoundCommand() || !bound.MatchesCommand("cmd-target-1") || bound.MatchesCommand("cmd-other") {
		t.Fatalf("unexpected matching behavior: %+v", bound)
	}

	// Idempotent re-bind must keep same revision
	rebound, err := svc.BindCommand(bound.PlanID, bound.Revision, "cmd-target-1")
	if err != nil {
		t.Fatalf("idempotent BindCommand failed: %v", err)
	}
	if rebound.Revision != bound.Revision {
		t.Fatalf("idempotent BindCommand changed revision: %d -> %d", bound.Revision, rebound.Revision)
	}

	// Bridge stage binds BridgeCommandID
	bridgeVer := "v0.7.0"
	bridgePlan, _, err := svc.CreatePlan(CreatePlanRequest{
		DeviceID:      "dev-bridge",
		TargetVersion: "v0.7.1",
		BridgeVersion: &bridgeVer,
	})
	if err != nil {
		t.Fatal(err)
	}
	boundBridge, err := svc.BindCommand(bridgePlan.PlanID, bridgePlan.Revision, "cmd-bridge-1")
	if err != nil {
		t.Fatalf("BindCommand bridge failed: %v", err)
	}
	if boundBridge.BridgeCommandID == nil || *boundBridge.BridgeCommandID != "cmd-bridge-1" || !boundBridge.MatchesCommand("cmd-bridge-1") {
		t.Fatalf("expected BridgeCommandID=cmd-bridge-1, got %+v", boundBridge)
	}

	// Terminal plan rejects BindCommand
	if _, err := svc.TransitionStage(bound.PlanID, bound.Revision, StageSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BindCommand(bound.PlanID, bound.Revision+1, "cmd-target-2"); err != ErrInvalidPlanTransition {
		t.Fatalf("expected ErrInvalidPlanTransition on terminal plan, got %v", err)
	}
}
