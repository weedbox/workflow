// Comprehensive example covering every public flow:
//
//  1. Mixed SINGLE / ALL multi-sign stages.
//  2. CanView / CanReview / CanEditForm permission queries.
//  3. Return → Resubmit (DIRECT mode resumes at the return stage).
//  4. RejectClose terminal closure on a parallel application.
//  5. SaveTemplate auto-reflowing in-flight applications.
//
// Run with:
//
//	go run ./examples/full_workflow/
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/weedbox/workflow"
	"github.com/weedbox/workflow/gormstore"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func main() {
	ctx := context.Background()
	svc := setup()

	tpl := workflow.WorkflowTemplate{
		ID:         "expense-claim",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"manager"}},
			// Stage 2 needs both finance reviewers — ALL multi-sign.
			{StageIndex: 2, ReviewType: workflow.ReviewTypeAll, ApproverIDs: []string{"finance-a", "finance-b"}},
			{StageIndex: 3, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"director"}},
		},
	}
	mustSaveTemplate(ctx, svc, tpl)

	section("Scenario 1: happy path with multi-sign and Return → Resubmit")
	demoHappyPath(ctx, svc, tpl)

	section("Scenario 2: RejectClose terminates the case")
	demoRejectClose(ctx, svc, tpl)

	section("Scenario 3: SaveTemplate reflows every in-flight application")
	demoReflow(ctx, svc, tpl)
}

// ---------------------------------------------------------------------------
// Scenarios
// ---------------------------------------------------------------------------

func demoHappyPath(ctx context.Context, svc *workflow.Service, tpl workflow.WorkflowTemplate) {
	engine := workflow.NewEngine()

	app := workflow.Application{ID: "claim-001", WorkflowID: tpl.ID, OwnerID: "alice"}
	mustCreateDraft(ctx, svc, app)

	// Draft visibility check: only the owner can see / edit the form.
	a := mustGet(ctx, svc, app.ID)
	fmt.Printf("  in Draft:    CanView(alice)=%v   CanView(manager)=%v   CanEditForm(alice)=%v\n",
		engine.CanView(a, tpl, "alice"),
		engine.CanView(a, tpl, "manager"),
		engine.CanEditForm(a, "alice"),
	)

	mustSubmit(ctx, svc, app.ID)
	report(ctx, svc, app.ID, "submitted")

	// Stage 1 SINGLE → manager approves and we move to the ALL stage.
	mustApprove(ctx, svc, app.ID, "manager")
	report(ctx, svc, app.ID, "manager approved")

	// Stage 2 ALL: finance-a goes first → still locked at stage 2.
	mustApprove(ctx, svc, app.ID, "finance-a")
	report(ctx, svc, app.ID, "finance-a approved")

	// Same approver trying again → ErrAlreadyApproved (engine guard).
	if _, _, err := svc.Approve(ctx, app.ID, "finance-a"); errors.Is(err, workflow.ErrAlreadyApproved) {
		fmt.Println("  duplicate approval correctly rejected with ErrAlreadyApproved")
	}

	// Second signer of stage 2 → advances to stage 3.
	mustApprove(ctx, svc, app.ID, "finance-b")
	report(ctx, svc, app.ID, "finance-b approved")

	// Stage 3 reviewer returns the case for changes.
	mustReturn(ctx, svc, app.ID, "director", "please attach receipts")
	report(ctx, svc, app.ID, "director returned")

	// Owner can now edit again.
	a = mustGet(ctx, svc, app.ID)
	fmt.Printf("  in Returned: CanEditForm(alice)=%v   CanResubmit(alice)=%v\n",
		engine.CanEditForm(a, "alice"),
		engine.CanResubmit(a, "alice"),
	)

	// DIRECT mode → resubmit lands back at stage 3 directly.
	mustResubmit(ctx, svc, app.ID)
	report(ctx, svc, app.ID, "alice resubmitted (DIRECT)")

	mustApprove(ctx, svc, app.ID, "director")
	report(ctx, svc, app.ID, "director approved → Approved")
}

func demoRejectClose(ctx context.Context, svc *workflow.Service, tpl workflow.WorkflowTemplate) {
	app := workflow.Application{ID: "claim-002", WorkflowID: tpl.ID, OwnerID: "bob"}
	mustCreateDraft(ctx, svc, app)
	mustSubmit(ctx, svc, app.ID)
	mustApprove(ctx, svc, app.ID, "manager")
	report(ctx, svc, app.ID, "manager approved")

	// Comment is mandatory on RejectClose.
	if _, _, err := svc.RejectClose(ctx, app.ID, "finance-a", ""); errors.Is(err, workflow.ErrCommentRequired) {
		fmt.Println("  empty comment correctly rejected with ErrCommentRequired")
	}

	if _, _, err := svc.RejectClose(ctx, app.ID, "finance-a", "policy violation"); err != nil {
		log.Fatalf("reject close: %v", err)
	}
	report(ctx, svc, app.ID, "finance-a force-closed")

	a := mustGet(ctx, svc, app.ID)
	engine := workflow.NewEngine()
	fmt.Printf("  terminal: CanEditForm(bob)=%v   CanResubmit(bob)=%v   CanView(manager)=%v\n",
		engine.CanEditForm(a, "bob"),
		engine.CanResubmit(a, "bob"),
		engine.CanView(a, tpl, "manager"),
	)
}

func demoReflow(ctx context.Context, svc *workflow.Service, tpl workflow.WorkflowTemplate) {
	// Create one more in-flight application at stage 2.
	app := workflow.Application{ID: "claim-003", WorkflowID: tpl.ID, OwnerID: "carol"}
	mustCreateDraft(ctx, svc, app)
	mustSubmit(ctx, svc, app.ID)
	mustApprove(ctx, svc, app.ID, "manager")
	report(ctx, svc, app.ID, "carol at stage 2 ALL")

	// Re-save the template. Service.SaveTemplate atomically:
	//   - writes the new template, AND
	//   - resets every In_Review / Returned application to stage 1, AND
	//   - emits a fresh SUBMIT log so prior approvals don't auto-advance.
	// Draft and terminal applications are left alone.
	fmt.Println("\n  >> calling svc.SaveTemplate to reflow in-flight applications")
	if err := svc.SaveTemplate(ctx, tpl); err != nil {
		log.Fatalf("save template: %v", err)
	}

	report(ctx, svc, "claim-001", "claim-001 after reflow") // was Approved (terminal) — untouched
	report(ctx, svc, "claim-002", "claim-002 after reflow") // was Rejected_Closed — untouched
	report(ctx, svc, "claim-003", "claim-003 after reflow") // was In_Review — reset to stage 1

	// carol's earlier manager approval is now stale; manager must approve afresh.
	mustApprove(ctx, svc, "claim-003", "manager")
	report(ctx, svc, "claim-003", "manager re-approved (fresh round)")
}

// ---------------------------------------------------------------------------
// Plumbing helpers — pull error handling out of the scenario code.
// ---------------------------------------------------------------------------

func setup() *workflow.Service {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	store := gormstore.New(db)
	if err := store.AutoMigrate(); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	return workflow.NewService(store, nil)
}

func section(title string) {
	fmt.Fprintln(os.Stdout)
	fmt.Println("================================================================")
	fmt.Println("  " + title)
	fmt.Println("================================================================")
}

func report(ctx context.Context, svc *workflow.Service, id, label string) {
	a, err := svc.GetApplication(ctx, id)
	if err != nil {
		log.Fatalf("get %s: %v", id, err)
	}
	fmt.Printf("  %-40s  status=%-16s  stage=%d  return=%d\n",
		label, a.Status, a.CurrentStageIndex, a.ReturnStageIndex)
}

func mustGet(ctx context.Context, svc *workflow.Service, id string) workflow.Application {
	a, err := svc.GetApplication(ctx, id)
	if err != nil {
		log.Fatalf("get %s: %v", id, err)
	}
	return a
}

func mustSaveTemplate(ctx context.Context, svc *workflow.Service, tpl workflow.WorkflowTemplate) {
	if err := svc.SaveTemplate(ctx, tpl); err != nil {
		log.Fatalf("save template: %v", err)
	}
}

func mustCreateDraft(ctx context.Context, svc *workflow.Service, app workflow.Application) {
	if err := svc.CreateDraft(ctx, app); err != nil {
		log.Fatalf("create draft %s: %v", app.ID, err)
	}
}

func mustSubmit(ctx context.Context, svc *workflow.Service, id string) {
	if _, _, err := svc.Submit(ctx, id); err != nil {
		log.Fatalf("submit %s: %v", id, err)
	}
}

func mustApprove(ctx context.Context, svc *workflow.Service, id, op string) {
	if _, _, err := svc.Approve(ctx, id, op); err != nil {
		log.Fatalf("approve %s by %s: %v", id, op, err)
	}
}

func mustReturn(ctx context.Context, svc *workflow.Service, id, op, comment string) {
	if _, _, err := svc.Return(ctx, id, op, comment); err != nil {
		log.Fatalf("return %s by %s: %v", id, op, err)
	}
}

func mustResubmit(ctx context.Context, svc *workflow.Service, id string) {
	if _, _, err := svc.Resubmit(ctx, id); err != nil {
		log.Fatalf("resubmit %s: %v", id, err)
	}
}
