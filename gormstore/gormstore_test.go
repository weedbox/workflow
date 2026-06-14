package gormstore_test

import (
	"context"
	"testing"

	"github.com/weedbox/workflow"
	"github.com/weedbox/workflow/gormstore"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// newInMemoryStore boots a fresh in-memory sqlite handle and runs the migrations.
// Swapping to postgres in production looks like:
//
//	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
//	store := gormstore.New(db)
//	store.AutoMigrate()
//
// The Store API is identical regardless of driver.
func newInMemoryStore(t *testing.T) *gormstore.Store {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	store := gormstore.New(db)
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() {
		sqlDB, _ := db.DB()
		if sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	return store
}

func seed(t *testing.T, svc *workflow.Service, tpl workflow.WorkflowTemplate, app workflow.Application) {
	t.Helper()
	ctx := context.Background()
	if err := svc.SaveTemplate(ctx, tpl); err != nil {
		t.Fatalf("SaveTemplate: %v", err)
	}
	if err := svc.CreateDraft(ctx, app); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
}

// ---------------------------------------------------------------------------
// End-to-end: persists every transition, replays the round-counting logic
// from the actual log table rather than an in-memory slice.
// ---------------------------------------------------------------------------
func TestService_DirectModeFullCycle(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)
	svc := workflow.NewService(store, nil)

	tpl := workflow.WorkflowTemplate{
		ID:         "wf-direct",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U2"}},
			{StageIndex: 3, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U3"}},
		},
	}
	app := workflow.Application{ID: "app-1", WorkflowID: tpl.ID, OwnerID: "owner"}
	seed(t, svc, tpl, app)

	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "U1"); err != nil {
		t.Fatalf("Approve U1: %v", err)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "U2"); err != nil {
		t.Fatalf("Approve U2: %v", err)
	}
	if _, _, err := svc.Return(ctx, app.ID, "U3", "退回補件"); err != nil {
		t.Fatalf("Return: %v", err)
	}

	got, err := svc.GetApplication(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != workflow.StatusReturned || got.ReturnStageIndex != 3 {
		t.Fatalf("unexpected post-return state: %+v", got)
	}

	if _, _, err := svc.Resubmit(ctx, app.ID); err != nil {
		t.Fatalf("Resubmit: %v", err)
	}
	got, err = svc.GetApplication(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrentStageIndex != 3 {
		t.Fatalf("DIRECT mode: expected stage 3 after resubmit, got %d", got.CurrentStageIndex)
	}

	logs, err := svc.ListLogs(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	// SUBMIT, APPROVE, APPROVE, RETURN, SUBMIT (resubmit) = 5 rows in order
	if len(logs) != 5 {
		t.Fatalf("want 5 logs, got %d", len(logs))
	}
	if logs[0].Action != workflow.ActionSubmit || logs[3].Action != workflow.ActionReturn || logs[4].Action != workflow.ActionSubmit {
		t.Fatalf("log ordering broken: %+v", logs)
	}
}

// ---------------------------------------------------------------------------
// ALL multi-sign correctness against the persisted log table.
// ---------------------------------------------------------------------------
func TestService_MultiSignAllPersisted(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)
	svc := workflow.NewService(store, nil)

	tpl := workflow.WorkflowTemplate{
		ID:         "wf-multi",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeAll, ApproverIDs: []string{"A", "B", "C"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"D"}},
		},
	}
	app := workflow.Application{ID: "app-multi", WorkflowID: tpl.ID, OwnerID: "owner"}
	seed(t, svc, tpl, app)

	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		t.Fatal(err)
	}

	for _, op := range []string{"A", "B"} {
		if _, _, err := svc.Approve(ctx, app.ID, op); err != nil {
			t.Fatalf("Approve %s: %v", op, err)
		}
		got, _ := svc.GetApplication(ctx, app.ID)
		if got.CurrentStageIndex != 1 {
			t.Fatalf("after %s approves: want stage 1, got %d", op, got.CurrentStageIndex)
		}
	}

	// Duplicate approval must be rejected by the engine even after persistence.
	if _, _, err := svc.Approve(ctx, app.ID, "A"); err != workflow.ErrAlreadyApproved {
		t.Fatalf("want ErrAlreadyApproved, got %v", err)
	}

	if _, _, err := svc.Approve(ctx, app.ID, "C"); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.GetApplication(ctx, app.ID)
	if got.CurrentStageIndex != 2 {
		t.Fatalf("after C approves: want stage 2, got %d", got.CurrentStageIndex)
	}
}

// ---------------------------------------------------------------------------
// RevokeApprove correctness against the persisted log table: a reviewer takes
// back a pending ALL-stage approval, and the netted count is replayed from real
// rows (not an in-memory slice) so the stage only advances once the quorum
// genuinely stands.
// ---------------------------------------------------------------------------
func TestService_RevokeApprovePersisted(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)
	svc := workflow.NewService(store, nil)

	tpl := workflow.WorkflowTemplate{
		ID:         "wf-revoke",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeAll, ApproverIDs: []string{"A", "B", "C"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"D"}},
		},
	}
	app := workflow.Application{ID: "app-revoke", WorkflowID: tpl.ID, OwnerID: "owner"}
	seed(t, svc, tpl, app)

	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "A"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "B"); err != nil {
		t.Fatal(err)
	}

	// B reconsiders and revokes; the case must stay at stage 1.
	if _, _, err := svc.RevokeApprove(ctx, app.ID, "B", "誤按"); err != nil {
		t.Fatalf("RevokeApprove B: %v", err)
	}
	got, _ := svc.GetApplication(ctx, app.ID)
	if got.Status != workflow.StatusInReview || got.CurrentStageIndex != 1 {
		t.Fatalf("after B revoke: want In_Review@1, got %s@%d", got.Status, got.CurrentStageIndex)
	}

	// A second revoke by B is rejected — nothing live remains in the round.
	if _, _, err := svc.RevokeApprove(ctx, app.ID, "B", "x"); err != workflow.ErrNothingToRevoke {
		t.Fatalf("double revoke: want ErrNothingToRevoke, got %v", err)
	}

	// C approves: net standing is {A, C} = 2 of 3 → still stage 1.
	if _, _, err := svc.Approve(ctx, app.ID, "C"); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.GetApplication(ctx, app.ID)
	if got.CurrentStageIndex != 1 {
		t.Fatalf("after C with B revoked: want stage 1, got %d", got.CurrentStageIndex)
	}

	// B re-approves: all three now stand → advance to stage 2.
	if _, _, err := svc.Approve(ctx, app.ID, "B"); err != nil {
		t.Fatalf("B re-approve: %v", err)
	}
	got, _ = svc.GetApplication(ctx, app.ID)
	if got.CurrentStageIndex != 2 {
		t.Fatalf("after B re-approve: want stage 2, got %d", got.CurrentStageIndex)
	}

	// Persisted trail: SUBMIT, APPROVE(A), APPROVE(B), REVOKE_APPROVE(B), APPROVE(C), APPROVE(B).
	logs, _ := svc.ListLogs(ctx, app.ID)
	if len(logs) != 6 {
		t.Fatalf("want 6 logs, got %d (%+v)", len(logs), logs)
	}
	if logs[3].Action != workflow.ActionRevokeApprove || logs[3].OperatorID != "B" {
		t.Fatalf("log[3] should be REVOKE_APPROVE by B, got %+v", logs[3])
	}
}

// ---------------------------------------------------------------------------
// Withdraw pulls an in-review case back to Draft; a fresh Submit opens a new
// round so the pre-withdraw approval (replayed from the log table) does not
// auto-advance the resubmission.
// ---------------------------------------------------------------------------
func TestService_WithdrawResetsRound(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)
	svc := workflow.NewService(store, nil)

	tpl := workflow.WorkflowTemplate{
		ID:         "wf-withdraw",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U2"}},
		},
	}
	app := workflow.Application{ID: "app-withdraw", WorkflowID: tpl.ID, OwnerID: "owner"}
	seed(t, svc, tpl, app)

	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "U1"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := svc.Withdraw(ctx, app.ID, "先收回"); err != nil {
		t.Fatalf("Withdraw: %v", err)
	}
	got, _ := svc.GetApplication(ctx, app.ID)
	if got.Status != workflow.StatusDraft || got.CurrentStageIndex != 0 {
		t.Fatalf("after withdraw: want Draft@0, got %s@%d", got.Status, got.CurrentStageIndex)
	}

	// Withdraw outside In_Review is rejected; the failed tx writes nothing.
	if _, _, err := svc.Withdraw(ctx, app.ID, ""); err != workflow.ErrInvalidStatus {
		t.Fatalf("withdraw on Draft: want ErrInvalidStatus, got %v", err)
	}

	// Re-submit: the stale U1 approval from the old round must not advance us.
	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		t.Fatalf("re-Submit: %v", err)
	}
	got, _ = svc.GetApplication(ctx, app.ID)
	if got.CurrentStageIndex != 1 {
		t.Fatalf("re-submit must restart at stage 1, got %d", got.CurrentStageIndex)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "U1"); err != nil {
		t.Fatalf("U1 re-approve in fresh round: %v", err)
	}
	got, _ = svc.GetApplication(ctx, app.ID)
	if got.CurrentStageIndex != 2 {
		t.Fatalf("after fresh U1 approve: want stage 2, got %d", got.CurrentStageIndex)
	}

	// Persisted trail: SUBMIT, APPROVE(U1), WITHDRAW, SUBMIT, APPROVE(U1).
	logs, _ := svc.ListLogs(ctx, app.ID)
	if len(logs) != 5 {
		t.Fatalf("want 5 logs, got %d (%+v)", len(logs), logs)
	}
	if logs[2].Action != workflow.ActionWithdraw {
		t.Fatalf("log[2] should be WITHDRAW, got %+v", logs[2])
	}
}

// ---------------------------------------------------------------------------
// STRICT mode round reset: stale stage-1 approval before a return must not
// auto-advance after resubmission.
// ---------------------------------------------------------------------------
func TestService_StrictModeResetsRound(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)
	svc := workflow.NewService(store, nil)

	tpl := workflow.WorkflowTemplate{
		ID:         "wf-strict",
		ReturnMode: workflow.ReturnModeStrict,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U2"}},
			{StageIndex: 3, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U3"}},
		},
	}
	app := workflow.Application{ID: "app-strict", WorkflowID: tpl.ID, OwnerID: "owner"}
	seed(t, svc, tpl, app)

	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "U1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "U2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Return(ctx, app.ID, "U3", "退回"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Resubmit(ctx, app.ID); err != nil {
		t.Fatal(err)
	}

	got, _ := svc.GetApplication(ctx, app.ID)
	if got.CurrentStageIndex != 1 {
		t.Fatalf("STRICT: want stage 1 after resubmit, got %d", got.CurrentStageIndex)
	}

	if _, _, err := svc.Approve(ctx, app.ID, "U1"); err != nil {
		t.Fatalf("U1 must be able to re-approve in new round: %v", err)
	}
	got, _ = svc.GetApplication(ctx, app.ID)
	if got.CurrentStageIndex != 2 {
		t.Fatalf("after fresh U1: want stage 2, got %d", got.CurrentStageIndex)
	}
}

// ---------------------------------------------------------------------------
// RejectClose is terminal and rolls back any subsequent attempted transition.
// ---------------------------------------------------------------------------
func TestService_RejectCloseTerminal(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)
	svc := workflow.NewService(store, nil)

	tpl := workflow.WorkflowTemplate{
		ID:         "wf-reject",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U2"}},
		},
	}
	app := workflow.Application{ID: "app-reject", WorkflowID: tpl.ID, OwnerID: "owner"}
	seed(t, svc, tpl, app)

	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "U1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.RejectClose(ctx, app.ID, "U2", "違反規範"); err != nil {
		t.Fatal(err)
	}

	got, _ := svc.GetApplication(ctx, app.ID)
	if got.Status != workflow.StatusRejectedClosed {
		t.Fatalf("want Rejected_Closed, got %s", got.Status)
	}

	if _, _, err := svc.Resubmit(ctx, app.ID); err != workflow.ErrInvalidStatus {
		t.Fatalf("Resubmit on closed: want ErrInvalidStatus, got %v", err)
	}

	// The failed Resubmit must not have written a new SUBMIT log, since the
	// transaction rolled back inside Service.runTx.
	logs, _ := svc.ListLogs(ctx, app.ID)
	if len(logs) != 3 { // submit, approve, reject_close
		t.Fatalf("want 3 logs after failed resubmit, got %d (%+v)", len(logs), logs)
	}
}

// ---------------------------------------------------------------------------
// Visibility queries operate purely on engine state — verify they still work
// after a full persistence round-trip.
// ---------------------------------------------------------------------------
func TestService_VisibilityAfterPersistence(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)
	svc := workflow.NewService(store, nil)
	engine := workflow.NewEngine()

	tpl := workflow.WorkflowTemplate{
		ID:         "wf-vis",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U2"}},
			{StageIndex: 3, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U3"}},
		},
	}
	app := workflow.Application{ID: "app-vis", WorkflowID: tpl.ID, OwnerID: "owner"}
	seed(t, svc, tpl, app)

	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Approve(ctx, app.ID, "U1"); err != nil {
		t.Fatal(err)
	}

	got, _ := svc.GetApplication(ctx, app.ID)
	gotTpl, _ := store.GetTemplate(ctx, app.WorkflowID)

	cases := []struct {
		user string
		want bool
	}{
		{"owner", true},
		{"U1", true},  // historical
		{"U2", true},  // current
		{"U3", false}, // future
		{"other", false},
	}
	for _, c := range cases {
		if got := engine.CanView(got, gotTpl, c.user); got != c.want {
			t.Errorf("CanView(%s): want %v, got %v", c.user, c.want, got)
		}
	}
}

// ---------------------------------------------------------------------------
// SaveTemplate triggers a reflow of every in-flight application using that
// template, atomically inside one transaction.
// ---------------------------------------------------------------------------
func TestService_SaveTemplateReflowsInFlight(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)
	svc := workflow.NewService(store, nil)

	tpl := workflow.WorkflowTemplate{
		ID:         "wf-reflow",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U2"}},
			{StageIndex: 3, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"U3"}},
		},
	}
	// Three applications in different in-flight states + one approved.
	a1 := workflow.Application{ID: "in-review", WorkflowID: tpl.ID, OwnerID: "o1"}
	a2 := workflow.Application{ID: "returned", WorkflowID: tpl.ID, OwnerID: "o2"}
	a3 := workflow.Application{ID: "draft", WorkflowID: tpl.ID, OwnerID: "o3"}
	a4 := workflow.Application{ID: "approved", WorkflowID: tpl.ID, OwnerID: "o4"}
	seed(t, svc, tpl, a1)
	if err := svc.CreateDraft(ctx, a2); err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateDraft(ctx, a3); err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateDraft(ctx, a4); err != nil {
		t.Fatal(err)
	}

	// a1 → InReview at stage 2
	if _, _, err := svc.Submit(ctx, a1.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Approve(ctx, a1.ID, "U1"); err != nil {
		t.Fatal(err)
	}
	// a2 → Returned at stage 2
	if _, _, err := svc.Submit(ctx, a2.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Approve(ctx, a2.ID, "U1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Return(ctx, a2.ID, "U2", "請補件"); err != nil {
		t.Fatal(err)
	}
	// a4 → Approved (drive through all 3 stages)
	if _, _, err := svc.Submit(ctx, a4.ID); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"U1", "U2", "U3"} {
		if _, _, err := svc.Approve(ctx, a4.ID, u); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := svc.GetApplication(ctx, a4.ID)
	if got.Status != workflow.StatusApproved {
		t.Fatalf("a4 setup: want Approved, got %s", got.Status)
	}

	// Now re-save the template — every in-flight app should reflow.
	if err := svc.SaveTemplate(ctx, tpl); err != nil {
		t.Fatalf("SaveTemplate reflow: %v", err)
	}

	check := func(id, wantStatus string, wantStage int) {
		t.Helper()
		got, err := svc.GetApplication(ctx, id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if got.Status != wantStatus {
			t.Errorf("%s: status want %s, got %s", id, wantStatus, got.Status)
		}
		if got.CurrentStageIndex != wantStage {
			t.Errorf("%s: stage want %d, got %d", id, wantStage, got.CurrentStageIndex)
		}
	}
	check(a1.ID, workflow.StatusInReview, 1)        // reflowed
	check(a2.ID, workflow.StatusInReview, 1)        // reflowed
	check(a3.ID, workflow.StatusDraft, 0)           // draft untouched
	check(a4.ID, workflow.StatusApproved, len(tpl.Stages)) // terminal untouched

	// Reflow must invalidate stale approvals: a1's prior U1 approval before
	// the reflow does not auto-advance the new round.
	if _, _, err := svc.Approve(ctx, a1.ID, "U1"); err != nil {
		t.Fatalf("U1 must be able to re-approve after reflow: %v", err)
	}
	got, _ = svc.GetApplication(ctx, a1.ID)
	if got.CurrentStageIndex != 2 {
		t.Fatalf("after fresh U1 approve in reflowed round: want stage 2, got %d", got.CurrentStageIndex)
	}

	// And the reflow wrote one SUBMIT log per reflowed app.
	a1Logs, _ := svc.ListLogs(ctx, a1.ID)
	submitCount := 0
	for _, l := range a1Logs {
		if l.Action == workflow.ActionSubmit {
			submitCount++
		}
	}
	// initial Submit + reflow SUBMIT = 2
	if submitCount != 2 {
		t.Fatalf("a1 should have 2 SUBMIT logs after reflow, got %d (logs: %+v)", submitCount, a1Logs)
	}
}

// ---------------------------------------------------------------------------
// Different templates coexist and route their applications independently.
// Covers: "可以套用不同流程範本" — distinct WorkflowIDs must drive distinct
// approval graphs without leaking state across them.
// ---------------------------------------------------------------------------
func TestService_DifferentTemplatesIndependentFlows(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)
	svc := workflow.NewService(store, nil)

	// Template A: single stage, one approver.
	tplA := workflow.WorkflowTemplate{
		ID:         "wf-A",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"alice"}},
		},
	}
	// Template B: three stages, totally different reviewers + ALL multi-sign in the middle.
	tplB := workflow.WorkflowTemplate{
		ID:         "wf-B",
		ReturnMode: workflow.ReturnModeStrict,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"bob"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeAll, ApproverIDs: []string{"carol", "dave"}},
			{StageIndex: 3, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"erin"}},
		},
	}

	if err := svc.SaveTemplate(ctx, tplA); err != nil {
		t.Fatalf("SaveTemplate A: %v", err)
	}
	if err := svc.SaveTemplate(ctx, tplB); err != nil {
		t.Fatalf("SaveTemplate B: %v", err)
	}

	appA := workflow.Application{ID: "appA", WorkflowID: tplA.ID, OwnerID: "ownerA"}
	appB := workflow.Application{ID: "appB", WorkflowID: tplB.ID, OwnerID: "ownerB"}
	if err := svc.CreateDraft(ctx, appA); err != nil {
		t.Fatalf("CreateDraft A: %v", err)
	}
	if err := svc.CreateDraft(ctx, appB); err != nil {
		t.Fatalf("CreateDraft B: %v", err)
	}

	// Submit both. They share owner namespace but distinct workflow graphs.
	if _, _, err := svc.Submit(ctx, appA.ID); err != nil {
		t.Fatalf("Submit A: %v", err)
	}
	if _, _, err := svc.Submit(ctx, appB.ID); err != nil {
		t.Fatalf("Submit B: %v", err)
	}

	// Wrong-template approvers must NOT be able to advance the other application.
	if _, _, err := svc.Approve(ctx, appA.ID, "bob"); err == nil {
		t.Fatalf("bob (template B) must not approve template-A application")
	}
	if _, _, err := svc.Approve(ctx, appB.ID, "alice"); err == nil {
		t.Fatalf("alice (template A) must not approve template-B application")
	}

	// Drive A to terminal in one step.
	if _, _, err := svc.Approve(ctx, appA.ID, "alice"); err != nil {
		t.Fatalf("alice approves A: %v", err)
	}
	gotA, err := svc.GetApplication(ctx, appA.ID)
	if err != nil {
		t.Fatalf("get A: %v", err)
	}
	if gotA.Status != workflow.StatusApproved {
		t.Fatalf("A: want Approved, got %s", gotA.Status)
	}

	// Meanwhile B should still be sitting at stage 1, untouched.
	gotB, err := svc.GetApplication(ctx, appB.ID)
	if err != nil {
		t.Fatalf("get B: %v", err)
	}
	if gotB.Status != workflow.StatusInReview || gotB.CurrentStageIndex != 1 {
		t.Fatalf("B: want In_Review@1, got %s@%d", gotB.Status, gotB.CurrentStageIndex)
	}

	// Drive B through its own multi-sign sequence.
	if _, _, err := svc.Approve(ctx, appB.ID, "bob"); err != nil {
		t.Fatalf("bob approves B: %v", err)
	}
	if _, _, err := svc.Approve(ctx, appB.ID, "carol"); err != nil {
		t.Fatalf("carol approves B: %v", err)
	}
	// Only one of two ALL signers → still stage 2.
	gotB, _ = svc.GetApplication(ctx, appB.ID)
	if gotB.CurrentStageIndex != 2 {
		t.Fatalf("B: stage should still be 2, got %d", gotB.CurrentStageIndex)
	}
	if _, _, err := svc.Approve(ctx, appB.ID, "dave"); err != nil {
		t.Fatalf("dave approves B: %v", err)
	}
	if _, _, err := svc.Approve(ctx, appB.ID, "erin"); err != nil {
		t.Fatalf("erin approves B: %v", err)
	}
	gotB, _ = svc.GetApplication(ctx, appB.ID)
	if gotB.Status != workflow.StatusApproved {
		t.Fatalf("B: want Approved, got %s", gotB.Status)
	}

	// Audit trails are kept distinct per application.
	logsA, _ := svc.ListLogs(ctx, appA.ID)
	logsB, _ := svc.ListLogs(ctx, appB.ID)
	for _, l := range logsA {
		if l.ApplicationID != appA.ID {
			t.Fatalf("A log leaked: %+v", l)
		}
	}
	for _, l := range logsB {
		if l.ApplicationID != appB.ID {
			t.Fatalf("B log leaked: %+v", l)
		}
	}
	// A: SUBMIT + 1 APPROVE. B: SUBMIT + 4 APPROVE.
	if len(logsA) != 2 {
		t.Fatalf("A: want 2 logs, got %d", len(logsA))
	}
	if len(logsB) != 5 {
		t.Fatalf("B: want 5 logs, got %d", len(logsB))
	}
}

// ---------------------------------------------------------------------------
// ErrNotFound surfaces correctly across the store boundary.
// ---------------------------------------------------------------------------
func TestStore_NotFound(t *testing.T) {
	ctx := context.Background()
	store := newInMemoryStore(t)

	if _, err := store.GetApplication(ctx, "does-not-exist"); err != workflow.ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if _, err := store.GetTemplate(ctx, "does-not-exist"); err != workflow.ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}
