// Dynamic ApproverResolver example: reviewers are looked up at runtime from
// per-application context instead of being baked into the template.
//
// Scenario: an expense-claim flow with two stages — "your department head" then
// "finance team". The same template is reused for every claim, but the actual
// reviewers depend on the submitter's department.
//
// Run with:
//
//	go run ./examples/dynamic_resolver/
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/weedbox/workflow"
	"github.com/weedbox/workflow/gormstore"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// employee captures who the person reports to and which finance team handles
// their claims. In a real system this would come from an HR DB or RBAC service.
type employee struct {
	department string
	manager    string
}

var orgChart = map[string]employee{
	"alice":   {department: "eng", manager: "mgr-east"},
	"bob":     {department: "sales", manager: "mgr-west"},
	"charlie": {department: "eng", manager: "mgr-east"},
}

// financeByDept models a per-department finance review pool. Stage 2 is ALL —
// every listed reviewer must approve.
var financeByDept = map[string][]string{
	"eng":   {"fin-eng-1", "fin-eng-2"},
	"sales": {"fin-sales-1"},
}

// resolveApprovers is the heart of the example: it receives the Application
// and the WorkflowStage and decides who can sign off. The template stays
// generic — there are no user IDs in it.
func resolveApprovers(app workflow.Application, stage workflow.WorkflowStage) ([]string, error) {
	emp, ok := orgChart[app.OwnerID]
	if !ok {
		return nil, fmt.Errorf("unknown employee %q", app.OwnerID)
	}
	switch stage.StageIndex {
	case 1:
		return []string{emp.manager}, nil
	case 2:
		return financeByDept[emp.department], nil
	}
	return nil, fmt.Errorf("unexpected stage %d", stage.StageIndex)
}

func main() {
	ctx := context.Background()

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

	// Wire the engine with a custom resolver. Pass it to NewService so every
	// Approve / CanReview / CanView call goes through resolveApprovers.
	engine := workflow.NewEngine()
	engine.Resolver = workflow.ApproverResolverFunc(resolveApprovers)
	svc := workflow.NewService(store, engine)

	// Template carries no ApproverIDs — the resolver supplies them. Without a
	// custom resolver, SaveTemplate would reject this as ErrInvalidTemplate.
	tpl := workflow.WorkflowTemplate{
		ID:         "expense-claim",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeAll},
		},
	}
	if err := svc.SaveTemplate(ctx, tpl); err != nil {
		log.Fatalf("save template: %v", err)
	}

	// Two claims from different departments → different reviewer pools, same template.
	runClaim(ctx, svc, tpl, workflow.Application{ID: "claim-eng", WorkflowID: tpl.ID, OwnerID: "alice"})
	runClaim(ctx, svc, tpl, workflow.Application{ID: "claim-sales", WorkflowID: tpl.ID, OwnerID: "bob"})
}

func runClaim(ctx context.Context, svc *workflow.Service, tpl workflow.WorkflowTemplate, app workflow.Application) {
	fmt.Printf("\n=== %s (owner=%s, department=%s) ===\n",
		app.ID, app.OwnerID, orgChart[app.OwnerID].department)

	if err := svc.CreateDraft(ctx, app); err != nil {
		log.Fatalf("create draft: %v", err)
	}
	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		log.Fatalf("submit: %v", err)
	}

	// Stage 1 — single manager approval, determined by the resolver.
	stage1, _ := resolveApprovers(app, tpl.Stages[0])
	fmt.Printf("  stage 1 reviewer: %v\n", stage1)
	if _, _, err := svc.Approve(ctx, app.ID, stage1[0]); err != nil {
		log.Fatalf("stage 1 approve: %v", err)
	}

	// A reviewer from a different department's finance pool must NOT be able
	// to approve this claim. Pick someone we know isn't in this owner's pool.
	intruder := "fin-eng-1"
	if orgChart[app.OwnerID].department == "eng" {
		intruder = "fin-sales-1"
	}
	if _, _, err := svc.Approve(ctx, app.ID, intruder); err != nil {
		fmt.Printf("  cross-department reviewer %q correctly refused: %v\n", intruder, err)
	}

	// Stage 2 — ALL finance reviewers must approve.
	stage2, _ := resolveApprovers(app, tpl.Stages[1])
	fmt.Printf("  stage 2 reviewers: %v\n", stage2)
	for _, r := range stage2 {
		if _, _, err := svc.Approve(ctx, app.ID, r); err != nil {
			log.Fatalf("stage 2 approve by %s: %v", r, err)
		}
	}

	final, _ := svc.GetApplication(ctx, app.ID)
	fmt.Printf("  final status: %s (stage=%d)\n", final.Status, final.CurrentStageIndex)
}
