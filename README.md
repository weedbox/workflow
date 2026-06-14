# workflow

A lightweight, state-driven approval-workflow library for Go.

The engine itself is stateless: each call takes the application snapshot, the
template, and (where relevant) the audit log, and returns the next state plus
a fresh `ReviewLog` entry. A separate `Service` wraps the engine with a `Store`
so transitions are persisted atomically. A reference store backed by GORM is
provided.

## Install

```sh
go get github.com/weedbox/workflow
```

Requires Go 1.26+.

## Quickstart

```go
package main

import (
    "context"
    "log"

    "github.com/weedbox/workflow"
    "github.com/weedbox/workflow/gormstore"

    "gorm.io/driver/sqlite"
    "gorm.io/gorm"
)

func main() {
    ctx := context.Background()

    db, _ := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
    store := gormstore.New(db)
    _ = store.AutoMigrate()
    svc := workflow.NewService(store, nil) // nil engine = default

    tpl := workflow.WorkflowTemplate{
        ID:         "leave-request",
        ReturnMode: workflow.ReturnModeDirect,
        Stages: []workflow.WorkflowStage{
            {StageIndex: 1, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"manager"}},
            {StageIndex: 2, ReviewType: workflow.ReviewTypeSingle, ApproverIDs: []string{"director"}},
        },
    }
    if err := svc.SaveTemplate(ctx, tpl); err != nil {
        log.Fatal(err)
    }

    app := workflow.Application{ID: "leave-001", WorkflowID: tpl.ID, OwnerID: "alice"}
    _ = svc.CreateDraft(ctx, app)
    _, _, _ = svc.Submit(ctx, app.ID)
    _, _, _ = svc.Approve(ctx, app.ID, "manager")
    _, _, _ = svc.Approve(ctx, app.ID, "director")
    // app.Status is now "Approved"
}
```

Switching to Postgres is a one-line change at `gorm.Open`; everything below is
identical. See `examples/quickstart` for the runnable version.

## Core concepts

### Template

A `WorkflowTemplate` is a static configuration: an ID, a return mode, and an
ordered list of stages.

```go
type WorkflowTemplate struct {
    ID         string
    ReturnMode string          // "STRICT" or "DIRECT"
    Stages     []WorkflowStage // 1-based, contiguous StageIndex
}

type WorkflowStage struct {
    StageIndex  int
    ReviewType  string   // "SINGLE" or "ALL"
    ApproverIDs []string // can be empty when using a custom ApproverResolver
}
```

### Statuses

| Status            | Meaning                                                    |
|-------------------|------------------------------------------------------------|
| `Draft`           | Created but not submitted. Owner can edit; nobody else sees it. |
| `In_Review`       | Submitted; sitting at `CurrentStageIndex`.                |
| `Returned`        | Sent back to owner from `ReturnStageIndex` for revision.  |
| `Approved`        | Terminal. All stages passed.                              |
| `Rejected_Closed` | Terminal. A reviewer force-closed the case.               |

### Review types

- `SINGLE`: any one approver in the stage's pool advances the workflow.
- `ALL`: every approver in the pool must approve before the stage advances.

Multi-sign rounds are bounded by the most recent `SUBMIT` log: a re-submission
discards prior approvals so reviewers see a fresh round.

### Return modes

When a reviewer returns an application, `Resubmit` re-enters review according
to the template's `ReturnMode`:

- `DIRECT`: resumes at the original return stage (`ReturnStageIndex`).
- `STRICT`: restarts from stage 1.

## State transitions

All transitions are methods on `Service` (which delegates to `WorkflowEngine`
inside a store transaction):

```go
svc.Submit(ctx, applicationID)                       // Draft     -> In_Review @1
svc.Approve(ctx, applicationID, operatorID)          // advances stage; terminal -> Approved
svc.Return(ctx, applicationID, operatorID, comment)  // In_Review -> Returned (comment required)
svc.Resubmit(ctx, applicationID)                     // Returned  -> In_Review (per ReturnMode)
svc.RejectClose(ctx, applicationID, op, comment)     // -> Rejected_Closed (comment required)
svc.Withdraw(ctx, applicationID, comment)            // In_Review -> Draft (owner pulls the case back)
svc.RevokeApprove(ctx, applicationID, op, comment)   // ALL stage: take back your own pending approval
```

Every call returns the updated `Application`, the appended `ReviewLog`, and an
error. Common engine errors: `ErrInvalidStatus`, `ErrNoPermission`,
`ErrCommentRequired`, `ErrAlreadyApproved`, `ErrInvalidTemplate`,
`ErrTemplateMismatch`, `ErrTemplateEmpty`, `ErrStaleReturnStage`,
`ErrRevokeNotAllowed`, `ErrNothingToRevoke`.

### Taking decisions back

Two transitions let participants undo their own action without an admin reflow:

- **`Withdraw`** — the owner pulls a still-`In_Review` case back to `Draft` to
  edit and re-submit (or abandon). Approvals collected so far stay in the log
  but go inert: the next `Submit` opens a fresh round that excludes them. Only
  valid while `In_Review`; a `Returned` case is already in the owner's hands.
- **`RevokeApprove`** — a reviewer cancels their own approval *before it becomes
  decisive*. This window only exists on an `ALL` (multi-sign) stage whose quorum
  is still outstanding: a `REVOKE_APPROVE` log nets out the earlier `APPROVE`,
  the stage stays put, and the reviewer may approve again later. `SINGLE` stages
  advance on the first signature (`ErrRevokeNotAllowed`), and once an `ALL`
  stage's last approval lands it advances — after which the reviewer is no
  longer the current-stage approver (`ErrNoPermission`).

## Permission helpers

The engine exposes pure query methods for UI / API gating. They answer
**workflow-routing** questions, not authentication:

```go
engine.CanView(app, tpl, userID)        // owner + reviewers in reached stages
engine.CanEditForm(app, userID)         // owner-only, while Draft or Returned
engine.CanReview(app, tpl, userID)      // is operator the current-stage approver?
engine.CanResubmit(app, userID)         // owner-only, while Returned
engine.CanWithdraw(app, userID)         // owner-only, while In_Review
engine.CanRevokeApprove(app, tpl, userID, logs) // reviewer with a pending ALL-stage approval
```

`CanView` is a convenience. Coarse-grained roles like "admin sees everything"
belong in your authentication layer — combine them as
`isAdmin(uid) || engine.CanView(...)`.

## Dynamic approvers

`ApproverResolver` lets you compute the reviewer list at runtime instead of
baking IDs into the template — useful for role-based, department-based, or
amount-based routing.

```go
engine := workflow.NewEngine()
engine.Resolver = workflow.ApproverResolverFunc(
    func(app workflow.Application, stage workflow.WorkflowStage) ([]string, error) {
        return orgChartLookup(app.OwnerID, stage.StageIndex), nil
    },
)
svc := workflow.NewService(store, engine)
```

With a custom resolver, `WorkflowStage.ApproverIDs` may be left empty; the
resolver supplies the list per `(app, stage)`. The result must be **stable for
a given (app, stage) within a single approval round** so `ALL` multi-sign
counting stays coherent.

The default resolver returns `stage.ApproverIDs` verbatim, preserving the
static-template behaviour for callers who don't need dynamic routing.

See `examples/dynamic_resolver` for a runnable case.

## Template updates and reflow

`Service.SaveTemplate` writes the new template **and** resets every in-flight
application bound to it atomically:

- `In_Review` / `Returned` applications: reset to `In_Review`, `CurrentStageIndex=1`,
  a fresh `SUBMIT` log is appended so prior approvals no longer auto-advance.
- `Approved` / `Rejected_Closed`: terminal, untouched.

This is intentionally aggressive: any `SaveTemplate` triggers reflow, even when
the definition is unchanged. Skip the call upstream if you want a no-op.

## Storage

`gormstore` is the reference implementation. Use any GORM driver:

```go
db, _ := gorm.Open(postgres.Open(dsn), &gorm.Config{})
store := gormstore.New(db)
_ = store.AutoMigrate()
```

Transactional reads acquire row locks (`FOR UPDATE`) on Postgres, MySQL, and
SQL Server; SQLite falls back to its single-writer semantics. The log table
carries an internal auto-increment `seq` column for stable ordering across
drivers.

To plug in your own backend, implement the `Store` interface in `store.go`.

## Authorization boundary

The library does **not** authenticate callers. `Submit`, `Resubmit`, `Withdraw`,
and `SaveTemplate` trust the caller to have already verified the requester (the
typical rule is `requester == app.OwnerID` for submit-side actions, and a
workflow-admin role for `SaveTemplate`). `Approve` / `Return` / `RejectClose` /
`RevokeApprove` take an `operatorID` and the engine checks it against the
resolved approver list — that is workflow routing, not identity verification.
Wire authentication in the layer above.

## Examples

| Path                              | Demonstrates                                                |
|-----------------------------------|-------------------------------------------------------------|
| `examples/quickstart/`            | Minimal end-to-end usage.                                   |
| `examples/full_workflow/`         | Multi-sign stages, return/resubmit, RejectClose, template reflow. |
| `examples/dynamic_resolver/`      | Per-application reviewer lookup via `ApproverResolver`.    |

Run any of them with:

```sh
go run ./examples/<name>/
```

## Tests

```sh
go test ./...
```

## License

See [LICENSE](LICENSE).
