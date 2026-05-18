// Quickstart example: shortest end-to-end usage.
//
// Run with:
//
//	go run ./examples/quickstart/
//
// To switch the backing store to postgres, change only the gorm.Open line:
//
//	import "gorm.io/driver/postgres"
//	db, err := gorm.Open(postgres.Open("host=... user=... dbname=... sslmode=disable"), &gorm.Config{})
//
// Everything below the gorm.Open call is identical regardless of driver.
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

func main() {
	ctx := context.Background()

	// 1. Open any GORM-supported database. Here: in-memory sqlite.
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		log.Fatalf("open db: %v", err)
	}

	// 2. Wire the store + service. AutoMigrate creates the workflow tables.
	store := gormstore.New(db)
	if err := store.AutoMigrate(); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	svc := workflow.NewService(store, nil) // nil engine = default

	// 3. Define a 2-stage approval flow: manager → director.
	tpl := workflow.WorkflowTemplate{
		ID:         "leave-request",
		ReturnMode: workflow.ReturnModeDirect,
		Stages: []workflow.WorkflowStage{
			{StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"manager"}},
			{StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"director"}},
		},
	}
	if err := svc.SaveTemplate(ctx, tpl); err != nil {
		log.Fatalf("save template: %v", err)
	}

	// 4. Owner creates a draft.
	app := workflow.Application{
		ID:         "leave-001",
		WorkflowID: tpl.ID,
		OwnerID:    "alice",
	}
	if err := svc.CreateDraft(ctx, app); err != nil {
		log.Fatalf("create draft: %v", err)
	}
	printState(ctx, svc, app.ID, "draft created")

	// 5. Submit → moves to stage 1 In_Review.
	if _, _, err := svc.Submit(ctx, app.ID); err != nil {
		log.Fatalf("submit: %v", err)
	}
	printState(ctx, svc, app.ID, "submitted")

	// 6. Manager approves stage 1 → moves to stage 2.
	if _, _, err := svc.Approve(ctx, app.ID, "manager"); err != nil {
		log.Fatalf("manager approve: %v", err)
	}
	printState(ctx, svc, app.ID, "manager approved")

	// 7. Director approves stage 2 → status becomes Approved (terminal).
	if _, _, err := svc.Approve(ctx, app.ID, "director"); err != nil {
		log.Fatalf("director approve: %v", err)
	}
	printState(ctx, svc, app.ID, "director approved")

	// 8. Show the full audit trail.
	logs, _ := svc.ListLogs(ctx, app.ID)
	fmt.Println("\n--- audit log ---")
	for _, l := range logs {
		fmt.Printf("  stage=%d  action=%-12s  operator=%s\n", l.StageIndex, l.Action, l.OperatorID)
	}
}

func printState(ctx context.Context, svc *workflow.Service, id, label string) {
	a, err := svc.GetApplication(ctx, id)
	if err != nil {
		log.Fatalf("get %s: %v", id, err)
	}
	fmt.Printf("[%s]  status=%-15s  stage=%d\n", label, a.Status, a.CurrentStageIndex)
}
