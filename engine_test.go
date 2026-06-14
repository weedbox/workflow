package workflow

import (
	"fmt"
	"testing"
)

func newTestEngine() *WorkflowEngine {
	return NewEngine()
}

func mustSubmit(t *testing.T, e *WorkflowEngine, app Application, tpl WorkflowTemplate) (Application, ReviewLog) {
	t.Helper()
	app, log, err := e.Submit(app, tpl)
	if err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	return app, log
}

func mustApprove(t *testing.T, e *WorkflowEngine, app Application, tpl WorkflowTemplate, operator string, logs []ReviewLog) (Application, ReviewLog) {
	t.Helper()
	app, log, err := e.Approve(app, tpl, operator, logs)
	if err != nil {
		t.Fatalf("Approve by %s failed: %v", operator, err)
	}
	return app, log
}

// ---------------------------------------------------------------------------
// Test 1: DIRECT mode — resubmit should resume at the originally-returned stage.
// ---------------------------------------------------------------------------
func TestDirectMode_ReturnResubmitResumesAtSameStage(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-direct",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U2"}},
			{StageIndex: 3, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U3"}},
		},
	}
	app := Application{ID: "app-1", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}

	logs := []ReviewLog{}
	var l ReviewLog

	app, l = mustSubmit(t, e, app, tpl)
	logs = append(logs, l)

	app, l = mustApprove(t, e, app, tpl, "U1", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("after U1 approve: want stage 2, got %d", app.CurrentStageIndex)
	}

	app, l = mustApprove(t, e, app, tpl, "U2", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 3 {
		t.Fatalf("after U2 approve: want stage 3, got %d", app.CurrentStageIndex)
	}

	app, l, err := e.Return(app, tpl, "U3", "請補件")
	if err != nil {
		t.Fatalf("Return failed: %v", err)
	}
	logs = append(logs, l)
	if app.Status != StatusReturned {
		t.Fatalf("want Returned, got %s", app.Status)
	}
	if app.ReturnStageIndex != 3 {
		t.Fatalf("want ReturnStageIndex=3, got %d", app.ReturnStageIndex)
	}
	if app.CurrentStageIndex != 0 {
		t.Fatalf("want CurrentStageIndex=0 in Returned, got %d", app.CurrentStageIndex)
	}

	app, l, err = e.Resubmit(app, tpl)
	if err != nil {
		t.Fatalf("Resubmit failed: %v", err)
	}
	logs = append(logs, l)

	if app.Status != StatusInReview {
		t.Fatalf("want InReview after resubmit, got %s", app.Status)
	}
	if app.CurrentStageIndex != 3 {
		t.Fatalf("DIRECT mode: want stage 3 after resubmit, got %d", app.CurrentStageIndex)
	}
	if app.ReturnStageIndex != 0 {
		t.Fatalf("want ReturnStageIndex cleared, got %d", app.ReturnStageIndex)
	}
}

// ---------------------------------------------------------------------------
// Test 2: STRICT mode — resubmit must restart from stage 1.
// ---------------------------------------------------------------------------
func TestStrictMode_ResubmitRestartsAtStageOne(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-strict",
		ReturnMode: ReturnModeStrict,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U2"}},
			{StageIndex: 3, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U3"}},
		},
	}
	app := Application{ID: "app-2", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}

	logs := []ReviewLog{}
	var l ReviewLog

	app, l = mustSubmit(t, e, app, tpl)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "U1", logs)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "U2", logs)
	logs = append(logs, l)

	app, l, err := e.Return(app, tpl, "U3", "退回")
	if err != nil {
		t.Fatalf("Return failed: %v", err)
	}
	logs = append(logs, l)

	app, l, err = e.Resubmit(app, tpl)
	if err != nil {
		t.Fatalf("Resubmit failed: %v", err)
	}
	logs = append(logs, l)

	if app.CurrentStageIndex != 1 {
		t.Fatalf("STRICT mode: want stage 1 after resubmit, got %d", app.CurrentStageIndex)
	}

	// Stale stage-1 approval from before the return must NOT auto-advance us:
	// the resubmit issues a new SUBMIT log that resets the round, so U1 can
	// approve again and the flow proceeds normally.
	if !e.CanReview(app, tpl, "U1") {
		t.Fatal("U1 should be able to review stage 1 in the new round")
	}
	app, _ = mustApprove(t, e, app, tpl, "U1", logs)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("after fresh U1 approve in STRICT: want stage 2, got %d", app.CurrentStageIndex)
	}
}

// ---------------------------------------------------------------------------
// Test 3: ALL multi-sign keeps the stage locked until every approver signs.
// ---------------------------------------------------------------------------
func TestMultiSign_AllApproversRequiredToAdvance(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-multi",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeAll, ApproverIDs: []string{"A", "B", "C"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"D"}},
		},
	}
	app := Application{ID: "app-3", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}

	logs := []ReviewLog{}
	var l ReviewLog

	app, l = mustSubmit(t, e, app, tpl)
	logs = append(logs, l)

	app, l = mustApprove(t, e, app, tpl, "A", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 1 {
		t.Fatalf("after A: still want stage 1, got %d", app.CurrentStageIndex)
	}

	app, l = mustApprove(t, e, app, tpl, "B", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 1 {
		t.Fatalf("after B: still want stage 1, got %d", app.CurrentStageIndex)
	}

	// A trying to re-approve in the same round must be rejected.
	if _, _, err := e.Approve(app, tpl, "A", logs); err != ErrAlreadyApproved {
		t.Fatalf("expected ErrAlreadyApproved for duplicate approval, got %v", err)
	}

	app, l = mustApprove(t, e, app, tpl, "C", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("after C: want stage 2, got %d", app.CurrentStageIndex)
	}
}

// ---------------------------------------------------------------------------
// Test 4: RejectClose terminates the workflow and locks the owner out.
// ---------------------------------------------------------------------------
func TestRejectClose_TerminatesAndLocksOwner(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-reject",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U2"}},
		},
	}
	app := Application{ID: "app-4", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}

	logs := []ReviewLog{}
	var l ReviewLog
	app, l = mustSubmit(t, e, app, tpl)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "U1", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("want stage 2 before reject, got %d", app.CurrentStageIndex)
	}

	// Missing comment must fail.
	if _, _, err := e.RejectClose(app, tpl, "U2", ""); err != ErrCommentRequired {
		t.Fatalf("expected ErrCommentRequired, got %v", err)
	}

	app, l, err := e.RejectClose(app, tpl, "U2", "違反規定")
	if err != nil {
		t.Fatalf("RejectClose failed: %v", err)
	}
	logs = append(logs, l)

	if app.Status != StatusRejectedClosed {
		t.Fatalf("want Rejected_Closed, got %s", app.Status)
	}
	if e.CanEditForm(app, "owner") {
		t.Fatal("CanEditForm should be false for owner after RejectClose")
	}
	if e.CanResubmit(app, "owner") {
		t.Fatal("CanResubmit should be false for owner after RejectClose")
	}
	// And the closed case may not be re-opened by retrying Resubmit either.
	if _, _, err := e.Resubmit(app, tpl); err != ErrInvalidStatus {
		t.Fatalf("Resubmit on closed case: expected ErrInvalidStatus, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// Test 5: Visibility respects the "stages reached so far" rule.
// ---------------------------------------------------------------------------
func TestVisibility_OnlyReachedStagesAndOwnerCanView(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-vis",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U2"}},
			{StageIndex: 3, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U3"}},
		},
	}
	app := Application{ID: "app-5", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}

	// While Draft, even approvers cannot see it.
	if e.CanView(app, tpl, "U1") {
		t.Fatal("draft must not be visible to approvers")
	}
	if !e.CanView(app, tpl, "owner") {
		t.Fatal("draft must be visible to owner")
	}

	logs := []ReviewLog{}
	var l ReviewLog
	app, l = mustSubmit(t, e, app, tpl)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "U1", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("want stage 2, got %d", app.CurrentStageIndex)
	}

	cases := []struct {
		user string
		want bool
	}{
		{"owner", true},
		{"U1", true},  // historical, stage 1
		{"U2", true},  // current, stage 2
		{"U3", false}, // future, stage 3
		{"someone-else", false},
	}
	for _, c := range cases {
		got := e.CanView(app, tpl, c.user)
		if got != c.want {
			t.Errorf("CanView(%s) at stage 2 In_Review: want %v, got %v", c.user, c.want, got)
		}
	}
}

// ---------------------------------------------------------------------------
// Cross-cutting sanity tests that buttress the five required scenarios.
// ---------------------------------------------------------------------------

func TestSubmit_RequiresDraftStatus(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-x",
		ReturnMode: ReturnModeDirect,
		Stages:     []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"A"}}},
	}
	app := Application{ID: "x", WorkflowID: tpl.ID, OwnerID: "o", Status: StatusInReview, CurrentStageIndex: 1}
	if _, _, err := e.Submit(app, tpl); err != ErrInvalidStatus {
		t.Fatalf("want ErrInvalidStatus, got %v", err)
	}
}

func TestApprove_TerminalStateApproved(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-final",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
		},
	}
	app := Application{ID: "f", WorkflowID: tpl.ID, OwnerID: "o", Status: StatusDraft}
	logs := []ReviewLog{}
	app, l := mustSubmit(t, e, app, tpl)
	logs = append(logs, l)

	app, _ = mustApprove(t, e, app, tpl, "U1", logs)
	if app.Status != StatusApproved {
		t.Fatalf("want Approved, got %s", app.Status)
	}
	if app.CurrentStageIndex != len(tpl.Stages) {
		// Approved state pins CurrentStageIndex to the last stage so that
		// historical approvers retain visibility via CanView.
		t.Fatalf("want CurrentStageIndex=%d, got %d", len(tpl.Stages), app.CurrentStageIndex)
	}
}

func TestReturn_RequiresComment(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-c",
		ReturnMode: ReturnModeDirect,
		Stages:     []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}}},
	}
	app := Application{ID: "c", WorkflowID: tpl.ID, OwnerID: "o", Status: StatusDraft}
	app, _ = mustSubmit(t, e, app, tpl)
	if _, _, err := e.Return(app, tpl, "U1", ""); err != ErrCommentRequired {
		t.Fatalf("want ErrCommentRequired, got %v", err)
	}
}

// Scenario coverage: same-stage approval policy.
// SINGLE with multiple candidates means "any one of them approves" — the
// stage advances on the first signer; the others never need to sign.
func TestSingleStageWithMultipleApprovers(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-single-multi",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			// Any one of A / B / C can pass stage 1.
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"A", "B", "C"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"D"}},
		},
	}
	app := Application{ID: "app", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}
	logs := []ReviewLog{}
	app, l := mustSubmit(t, e, app, tpl)
	logs = append(logs, l)

	// All three are eligible reviewers right now.
	for _, u := range []string{"A", "B", "C"} {
		if !e.CanReview(app, tpl, u) {
			t.Fatalf("%s should be eligible to review stage 1", u)
		}
	}

	// B approves — single signature is enough, stage advances regardless of A/C.
	app, _ = mustApprove(t, e, app, tpl, "B", logs)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("after B approves: want stage 2, got %d", app.CurrentStageIndex)
	}
	// And A/C are no longer the current stage's reviewers.
	for _, u := range []string{"A", "C"} {
		if e.CanReview(app, tpl, u) {
			t.Errorf("%s should NOT be reviewer of stage 2", u)
		}
	}
}

// Scenario coverage: RejectClose may be triggered by any stage's reviewer.
// We run the same flow with the rejection happening at stage 1, 2, then 3 in
// turn and verify the terminal state is reached every time.
func TestRejectClose_FromAnyStage(t *testing.T) {
	tpl := WorkflowTemplate{
		ID:         "wf-rej-any",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U2"}},
			{StageIndex: 3, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U3"}},
		},
	}
	approvers := []string{"U1", "U2", "U3"}

	for rejectAt := 1; rejectAt <= len(tpl.Stages); rejectAt++ {
		t.Run(fmt.Sprintf("reject_at_stage_%d", rejectAt), func(t *testing.T) {
			e := newTestEngine()
			app := Application{
				ID:         fmt.Sprintf("rej-%d", rejectAt),
				WorkflowID: tpl.ID,
				OwnerID:    "owner",
				Status:     StatusDraft,
			}
			logs := []ReviewLog{}

			app, l := mustSubmit(t, e, app, tpl)
			logs = append(logs, l)

			// Walk forward to rejectAt by approving every stage before it.
			for s := 1; s < rejectAt; s++ {
				app, l = mustApprove(t, e, app, tpl, approvers[s-1], logs)
				logs = append(logs, l)
			}
			if app.CurrentStageIndex != rejectAt {
				t.Fatalf("setup: want stage %d, got %d", rejectAt, app.CurrentStageIndex)
			}

			// Reject by the operator at this stage.
			operator := approvers[rejectAt-1]
			app, l, err := e.RejectClose(app, tpl, operator, "violation")
			if err != nil {
				t.Fatalf("RejectClose at stage %d by %s: %v", rejectAt, operator, err)
			}
			logs = append(logs, l)

			if app.Status != StatusRejectedClosed {
				t.Fatalf("want Rejected_Closed, got %s", app.Status)
			}
			// CurrentStageIndex is pinned at the rejection stage so historical
			// approvers (and the rejecting stage) retain visibility.
			if app.CurrentStageIndex != rejectAt {
				t.Fatalf("want CurrentStageIndex=%d after RejectClose, got %d", rejectAt, app.CurrentStageIndex)
			}
			// Owner is locked out; further reviewer actions are refused.
			if e.CanEditForm(app, "owner") || e.CanResubmit(app, "owner") {
				t.Fatal("owner must be locked out after RejectClose")
			}
			if _, _, err := e.Approve(app, tpl, operator, logs); err != ErrNoPermission {
				t.Fatalf("approve on closed case: want ErrNoPermission, got %v", err)
			}
		})
	}
}

// Terminal states must keep historical approvers in the CanView set.
func TestCanView_TerminalStatesPreserveHistory(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-term",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U2"}},
			{StageIndex: 3, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U3"}},
		},
	}

	// Path A: drive through to Approved.
	app := Application{ID: "a", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}
	logs := []ReviewLog{}
	app, l := mustSubmit(t, e, app, tpl)
	logs = append(logs, l)
	for _, u := range []string{"U1", "U2", "U3"} {
		app, l = mustApprove(t, e, app, tpl, u, logs)
		logs = append(logs, l)
	}
	if app.Status != StatusApproved {
		t.Fatalf("want Approved, got %s", app.Status)
	}
	for _, u := range []string{"U1", "U2", "U3", "owner"} {
		if !e.CanView(app, tpl, u) {
			t.Errorf("Approved: %s should see the case", u)
		}
	}

	// Path B: RejectClose at stage 2 — U3 (future) should NOT see it,
	// but U1 (historical) and U2 (closer) must.
	app2 := Application{ID: "b", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}
	logs = logs[:0]
	app2, l = mustSubmit(t, e, app2, tpl)
	logs = append(logs, l)
	app2, l = mustApprove(t, e, app2, tpl, "U1", logs)
	logs = append(logs, l)
	app2, l, err := e.RejectClose(app2, tpl, "U2", "違規")
	if err != nil {
		t.Fatal(err)
	}
	logs = append(logs, l)
	if app2.Status != StatusRejectedClosed {
		t.Fatalf("want Rejected_Closed, got %s", app2.Status)
	}
	if !e.CanView(app2, tpl, "U1") {
		t.Error("Rejected_Closed: U1 (historical) should see the case")
	}
	if !e.CanView(app2, tpl, "U2") {
		t.Error("Rejected_Closed: U2 (closer) should see the case")
	}
	if e.CanView(app2, tpl, "U3") {
		t.Error("Rejected_Closed at stage 2: U3 (future) must NOT see the case")
	}
}

// validateTemplate must reject configurations that would lock the engine.
func TestValidateTemplate_RejectsBadConfigs(t *testing.T) {
	cases := map[string]WorkflowTemplate{
		"empty stages":     {ID: "x", ReturnMode: ReturnModeDirect},
		"bad return mode":  {ID: "x", ReturnMode: "BOGUS", Stages: []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"A"}}}},
		"bad review type":  {ID: "x", ReturnMode: ReturnModeDirect, Stages: []WorkflowStage{{StageIndex: 1, ReviewType: "MAJORITY", ApproverIDs: []string{"A"}}}},
		"non-contiguous":   {ID: "x", ReturnMode: ReturnModeDirect, Stages: []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"A"}}, {StageIndex: 3, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"B"}}}},
		"empty approvers":  {ID: "x", ReturnMode: ReturnModeDirect, Stages: []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeAll, ApproverIDs: []string{}}}},
		"dup approvers":    {ID: "x", ReturnMode: ReturnModeDirect, Stages: []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeAll, ApproverIDs: []string{"A", "A"}}}},
		"blank approverID": {ID: "x", ReturnMode: ReturnModeDirect, Stages: []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{""}}}},
	}
	for label, tpl := range cases {
		t.Run(label, func(t *testing.T) {
			app := Application{ID: "a", WorkflowID: "x", OwnerID: "o", Status: StatusDraft}
			if _, _, err := newTestEngine().Submit(app, tpl); err == nil {
				t.Fatalf("expected validation error for %q, got nil", label)
			}
		})
	}
}

// DIRECT-mode Resubmit must fail loudly when ReturnStageIndex no longer fits
// the (now smaller) template — silent fallback to stage 1 would silently
// reassign the workflow.
func TestResubmit_StaleReturnStageErrors(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-shrink",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
		},
	}
	// Application was returned from stage 3 of an older, larger template.
	app := Application{
		ID:               "a",
		WorkflowID:       tpl.ID,
		OwnerID:          "o",
		Status:           StatusReturned,
		ReturnStageIndex: 3,
	}
	if _, _, err := e.Resubmit(app, tpl); err != ErrStaleReturnStage {
		t.Fatalf("want ErrStaleReturnStage, got %v", err)
	}
}

// ResetToFirstSubmit puts a non-terminal app back to the moment after first
// Submit and invalidates earlier approvals via a fresh SUBMIT log.
func TestResetToFirstSubmit(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-reset",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U2"}},
		},
	}
	app := Application{ID: "a", WorkflowID: tpl.ID, OwnerID: "o", Status: StatusDraft}
	logs := []ReviewLog{}
	app, l := mustSubmit(t, e, app, tpl)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "U1", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("setup: want stage 2, got %d", app.CurrentStageIndex)
	}

	app, l, err := e.ResetToFirstSubmit(app, tpl)
	if err != nil {
		t.Fatal(err)
	}
	logs = append(logs, l)
	if app.Status != StatusInReview || app.CurrentStageIndex != 1 || app.ReturnStageIndex != 0 {
		t.Fatalf("reset state wrong: %+v", app)
	}
	// The stale U1 approval from the previous round must not auto-advance us.
	if !e.CanReview(app, tpl, "U1") {
		t.Fatal("U1 should be able to re-approve in the fresh round")
	}
	app, _ = mustApprove(t, e, app, tpl, "U1", logs)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("after fresh U1 approve: want stage 2, got %d", app.CurrentStageIndex)
	}

	// Reset on a terminal application is rejected.
	app.Status = StatusApproved
	if _, _, err := e.ResetToFirstSubmit(app, tpl); err != ErrInvalidStatus {
		t.Fatalf("reset on terminal: want ErrInvalidStatus, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// Withdraw: the owner pulls a still-in-review case back to Draft.
// ---------------------------------------------------------------------------
func TestWithdraw_OwnerPullsBackInReviewAndStaleApprovalsDie(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-withdraw",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U2"}},
		},
	}
	app := Application{ID: "w1", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}
	logs := []ReviewLog{}
	var l ReviewLog

	app, l = mustSubmit(t, e, app, tpl)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "U1", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("setup: want stage 2, got %d", app.CurrentStageIndex)
	}

	// Owner can withdraw while In_Review; a non-owner cannot.
	if e.CanWithdraw(app, "U2") {
		t.Fatal("reviewer must not be able to withdraw")
	}
	if !e.CanWithdraw(app, "owner") {
		t.Fatal("owner should be able to withdraw an in-review case")
	}

	app, l, err := e.Withdraw(app, tpl, "打錯了先收回")
	if err != nil {
		t.Fatalf("Withdraw failed: %v", err)
	}
	logs = append(logs, l)
	if app.Status != StatusDraft {
		t.Fatalf("want Draft after withdraw, got %s", app.Status)
	}
	if app.CurrentStageIndex != 0 || app.ReturnStageIndex != 0 {
		t.Fatalf("stage pointers must be cleared, got cur=%d ret=%d", app.CurrentStageIndex, app.ReturnStageIndex)
	}
	if l.Action != ActionWithdraw || l.StageIndex != 2 || l.OperatorID != "owner" {
		t.Fatalf("unexpected withdraw log: %+v", l)
	}

	// Owner regains edit rights and may submit again.
	if !e.CanEditForm(app, "owner") {
		t.Fatal("owner should edit a withdrawn (Draft) case")
	}
	app, l = mustSubmit(t, e, app, tpl)
	logs = append(logs, l)
	if app.CurrentStageIndex != 1 {
		t.Fatalf("re-submit must restart at stage 1, got %d", app.CurrentStageIndex)
	}
	// The pre-withdraw U1 approval belongs to the old round and must not
	// auto-advance the fresh submission.
	if !e.CanReview(app, tpl, "U1") {
		t.Fatal("U1 should review stage 1 again in the fresh round")
	}
}

func TestWithdraw_RejectedOutsideInReview(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-withdraw-bad",
		ReturnMode: ReturnModeDirect,
		Stages:     []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}}},
	}
	for _, status := range []string{StatusDraft, StatusReturned, StatusApproved, StatusRejectedClosed} {
		app := Application{ID: "x", WorkflowID: tpl.ID, OwnerID: "owner", Status: status}
		if e.CanWithdraw(app, "owner") {
			t.Errorf("CanWithdraw must be false in %s", status)
		}
		if _, _, err := e.Withdraw(app, tpl, ""); err != ErrInvalidStatus {
			t.Errorf("Withdraw in %s: want ErrInvalidStatus, got %v", status, err)
		}
	}
}

// ---------------------------------------------------------------------------
// RevokeApprove: a multi-sign reviewer takes back their own approval before
// the stage's quorum is met.
// ---------------------------------------------------------------------------
func TestRevokeApprove_AllStageUncommittedCanBeTakenBack(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-revoke",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeAll, ApproverIDs: []string{"A", "B", "C"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"D"}},
		},
	}
	app := Application{ID: "r1", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}
	logs := []ReviewLog{}
	var l ReviewLog

	app, l = mustSubmit(t, e, app, tpl)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "A", logs)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "B", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 1 {
		t.Fatalf("setup: want still stage 1, got %d", app.CurrentStageIndex)
	}

	// B reconsiders and revokes — quorum is not yet met so it is allowed.
	if !e.CanRevokeApprove(app, tpl, "B", logs) {
		t.Fatal("B holds a pending approval and should be able to revoke it")
	}
	app, l, err := e.RevokeApprove(app, tpl, "B", "誤按", logs)
	if err != nil {
		t.Fatalf("RevokeApprove failed: %v", err)
	}
	logs = append(logs, l)
	if app.Status != StatusInReview || app.CurrentStageIndex != 1 {
		t.Fatalf("revoke must not move the case, got %s @ %d", app.Status, app.CurrentStageIndex)
	}

	// Revoking again is a no-op error: nothing is live anymore.
	if e.CanRevokeApprove(app, tpl, "B", logs) {
		t.Fatal("B has nothing live to revoke after revoking")
	}
	if _, _, err := e.RevokeApprove(app, tpl, "B", "x", logs); err != ErrNothingToRevoke {
		t.Fatalf("double revoke: want ErrNothingToRevoke, got %v", err)
	}

	// With B retracted, C's approval alone is NOT enough (A + C = 2 of 3).
	app, l = mustApprove(t, e, app, tpl, "C", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 1 {
		t.Fatalf("after C with B revoked: want still stage 1, got %d", app.CurrentStageIndex)
	}
	// B re-approves; now all three stand and the stage advances.
	app, l = mustApprove(t, e, app, tpl, "B", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("after B re-approves: want stage 2, got %d", app.CurrentStageIndex)
	}
}

func TestRevokeApprove_RejectedAfterQuorumAdvances(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-revoke-late",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeAll, ApproverIDs: []string{"A", "B"}},
			{StageIndex: 2, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"C"}},
		},
	}
	app := Application{ID: "r2", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}
	logs := []ReviewLog{}
	var l ReviewLog

	app, l = mustSubmit(t, e, app, tpl)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "A", logs)
	logs = append(logs, l)
	app, l = mustApprove(t, e, app, tpl, "B", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("setup: quorum met, want stage 2, got %d", app.CurrentStageIndex)
	}

	// A's approval already pushed the stage forward — too late to take it back.
	if e.CanRevokeApprove(app, tpl, "A", logs) {
		t.Fatal("A must not revoke after the stage has advanced")
	}
	if _, _, err := e.RevokeApprove(app, tpl, "A", "想反悔", logs); err != ErrNoPermission {
		t.Fatalf("revoke after advance: want ErrNoPermission, got %v", err)
	}
}

func TestRevokeApprove_NotAllowedForSingleStage(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-revoke-single",
		ReturnMode: ReturnModeDirect,
		Stages:     []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}}},
	}
	app := Application{ID: "r3", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}
	logs := []ReviewLog{}
	app, l := mustSubmit(t, e, app, tpl)
	logs = append(logs, l)

	// U1 is a valid current-stage reviewer but a SINGLE stage offers no
	// pending-approval window, so revocation is structurally disallowed.
	if e.CanRevokeApprove(app, tpl, "U1", logs) {
		t.Fatal("SINGLE stage must never permit revoke")
	}
	if _, _, err := e.RevokeApprove(app, tpl, "U1", "", logs); err != ErrRevokeNotAllowed {
		t.Fatalf("revoke on SINGLE stage: want ErrRevokeNotAllowed, got %v", err)
	}
}

func TestRevokeApprove_NothingToRevokeWithoutPriorApproval(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-revoke-none",
		ReturnMode: ReturnModeDirect,
		Stages:     []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeAll, ApproverIDs: []string{"A", "B"}}},
	}
	app := Application{ID: "r4", WorkflowID: tpl.ID, OwnerID: "owner", Status: StatusDraft}
	logs := []ReviewLog{}
	app, l := mustSubmit(t, e, app, tpl)
	logs = append(logs, l)

	// A never approved, so there is nothing to take back.
	if e.CanRevokeApprove(app, tpl, "A", logs) {
		t.Fatal("A never approved; revoke must be unavailable")
	}
	if _, _, err := e.RevokeApprove(app, tpl, "A", "", logs); err != ErrNothingToRevoke {
		t.Fatalf("want ErrNothingToRevoke, got %v", err)
	}
}

func TestCanEditForm_OnlyOwnerInDraftOrReturned(t *testing.T) {
	e := newTestEngine()
	tpl := WorkflowTemplate{
		ID:         "wf-edit",
		ReturnMode: ReturnModeDirect,
		Stages:     []WorkflowStage{{StageIndex: 1, ReviewType: ReviewTypeSingle, ApproverIDs: []string{"U1"}}},
	}
	app := Application{ID: "e", WorkflowID: tpl.ID, OwnerID: "o", Status: StatusDraft}

	if !e.CanEditForm(app, "o") {
		t.Fatal("owner should edit in Draft")
	}
	if e.CanEditForm(app, "U1") {
		t.Fatal("non-owner cannot edit even in Draft")
	}

	app, _ = mustSubmit(t, e, app, tpl)
	if e.CanEditForm(app, "o") {
		t.Fatal("owner cannot edit while In_Review")
	}

	app, _, err := e.Return(app, tpl, "U1", "再修一下")
	if err != nil {
		t.Fatal(err)
	}
	if !e.CanEditForm(app, "o") {
		t.Fatal("owner should edit in Returned")
	}
}

// ---------------------------------------------------------------------------
// Dynamic ApproverResolver: reviewers can be supplied by an external lookup
// instead of being baked into the template. Demonstrates that:
//   - template.ApproverIDs may be empty when a custom resolver is wired,
//   - the resolver receives the application context so routing can depend on
//     per-application fields (owner, department, amount, …),
//   - ALL multi-sign counting still works because len(resolver result) is
//     stable for a given (app, stage).
// ---------------------------------------------------------------------------
func TestApproverResolver_DynamicLookup(t *testing.T) {
	// Per-owner reviewer assignments — emulates a tiny org chart.
	directory := map[string]struct {
		manager string
		finance []string
	}{
		"alice": {manager: "mgr-east", finance: []string{"fin-a", "fin-b"}},
		"bob":   {manager: "mgr-west", finance: []string{"fin-a", "fin-c"}},
	}

	resolver := ApproverResolverFunc(func(app Application, stage WorkflowStage) ([]string, error) {
		entry, ok := directory[app.OwnerID]
		if !ok {
			return nil, nil
		}
		switch stage.StageIndex {
		case 1:
			return []string{entry.manager}, nil
		case 2:
			return entry.finance, nil
		}
		return nil, nil
	})

	e := NewEngine()
	e.Resolver = resolver

	// Template carries no ApproverIDs — resolver supplies everything.
	tpl := WorkflowTemplate{
		ID:         "wf-dyn",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle},
			{StageIndex: 2, ReviewType: ReviewTypeAll},
		},
	}

	// Alice's flow: mgr-east → (fin-a + fin-b).
	app := Application{ID: "a1", WorkflowID: tpl.ID, OwnerID: "alice", Status: StatusDraft}
	logs := []ReviewLog{}
	app, l := mustSubmit(t, e, app, tpl)
	logs = append(logs, l)

	// Wrong-tenant manager must not be able to approve alice's case.
	if _, _, err := e.Approve(app, tpl, "mgr-west", logs); err != ErrNoPermission {
		t.Fatalf("mgr-west must not approve alice's case: got %v", err)
	}

	app, l = mustApprove(t, e, app, tpl, "mgr-east", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("after mgr-east approval: want stage 2, got %d", app.CurrentStageIndex)
	}

	// Stage 2 is ALL; one of two finance reviewers is not enough.
	app, l = mustApprove(t, e, app, tpl, "fin-a", logs)
	logs = append(logs, l)
	if app.CurrentStageIndex != 2 {
		t.Fatalf("after fin-a only: want still stage 2, got %d", app.CurrentStageIndex)
	}

	// Bob's finance pool includes fin-c instead of fin-b: fin-c must NOT be
	// able to satisfy alice's stage-2 quorum.
	if _, _, err := e.Approve(app, tpl, "fin-c", logs); err != ErrNoPermission {
		t.Fatalf("fin-c (from bob's pool) must not approve alice's stage: got %v", err)
	}

	app, l = mustApprove(t, e, app, tpl, "fin-b", logs)
	logs = append(logs, l)
	if app.Status != StatusApproved {
		t.Fatalf("after fin-b: want Approved, got %s", app.Status)
	}

	// CanView should reflect the resolved approvers, not the empty template.
	if !e.CanView(app, tpl, "mgr-east") {
		t.Fatal("mgr-east approved stage 1 and must retain visibility")
	}
	if e.CanView(app, tpl, "mgr-west") {
		t.Fatal("mgr-west was never an approver for alice's flow")
	}
}

// With a custom resolver wired, validateTemplate must NOT reject empty
// ApproverIDs — the resolver supplies the list at runtime.
func TestApproverResolver_AllowsEmptyTemplateApproverIDs(t *testing.T) {
	e := NewEngine()
	e.Resolver = ApproverResolverFunc(func(_ Application, _ WorkflowStage) ([]string, error) {
		return []string{"someone"}, nil
	})
	tpl := WorkflowTemplate{
		ID:         "wf-empty-ids",
		ReturnMode: ReturnModeDirect,
		Stages: []WorkflowStage{
			{StageIndex: 1, ReviewType: ReviewTypeSingle}, // ApproverIDs intentionally empty
		},
	}
	app := Application{ID: "a", WorkflowID: tpl.ID, OwnerID: "o", Status: StatusDraft}
	if _, _, err := e.Submit(app, tpl); err != nil {
		t.Fatalf("Submit with custom resolver and empty ApproverIDs: %v", err)
	}
}
