package workflow

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"time"
)

// Engine errors.
var (
	ErrInvalidStatus    = errors.New("workflow: invalid application status for this operation")
	ErrNoPermission     = errors.New("workflow: operator has no permission to perform this action")
	ErrCommentRequired  = errors.New("workflow: comment is required for this action")
	ErrTemplateEmpty    = errors.New("workflow: template has no stages")
	ErrTemplateMismatch = errors.New("workflow: template does not match application")
	ErrAlreadyApproved  = errors.New("workflow: operator has already approved in current round")
	ErrInvalidTemplate  = errors.New("workflow: invalid template configuration")
	ErrStaleReturnStage = errors.New("workflow: stored return-stage index is out of range for the current template")
	ErrRevokeNotAllowed = errors.New("workflow: approval cannot be revoked for this stage type")
	ErrNothingToRevoke  = errors.New("workflow: operator has no live approval to revoke in the current round")
)

// ApproverResolver returns the user IDs allowed to approve a stage for a
// specific application. Implementations may consult external state (RBAC,
// org chart, per-application metadata) so reviewers do not have to be
// hard-coded in the template.
//
// Stability contract: the result MUST be stable for a given (app, stage)
// within a single approval round. ALL multi-sign counting compares the
// number of distinct approvals in the round against len(Resolve(...)),
// so a list that grows or shrinks mid-round will confuse the engine.
//
// An empty list disables the stage: SINGLE can never advance, ALL
// auto-advances on the first call. Both are almost always bugs — callers
// should arrange for Resolve to fail loudly instead of returning [].
type ApproverResolver interface {
	Resolve(app Application, stage WorkflowStage) ([]string, error)
}

// ApproverResolverFunc adapts a plain function to ApproverResolver.
type ApproverResolverFunc func(app Application, stage WorkflowStage) ([]string, error)

// Resolve implements ApproverResolver.
func (f ApproverResolverFunc) Resolve(app Application, stage WorkflowStage) ([]string, error) {
	return f(app, stage)
}

// defaultApproverResolver returns stage.ApproverIDs verbatim. It is the
// resolver wired by NewEngine, preserving the "reviewers are listed in the
// template" behaviour for callers who don't need dynamic resolution.
type defaultApproverResolver struct{}

// Resolve implements ApproverResolver.
func (defaultApproverResolver) Resolve(_ Application, stage WorkflowStage) ([]string, error) {
	return stage.ApproverIDs, nil
}

// WorkflowEngine is the state-driven core of the library.
// It is stateless across calls; callers persist Application and ReviewLog values
// returned by the engine.
type WorkflowEngine struct {
	// IDGenerator produces ReviewLog IDs. Swap for deterministic IDs in tests.
	IDGenerator func() string
	// Clock returns "now" when writing CreatedAt on ReviewLog entries.
	Clock func() time.Time
	// Resolver decides which user IDs may approve each stage. Defaults to a
	// resolver that returns stage.ApproverIDs as-is. Swap in a custom
	// implementation to do role/group/department-based routing without
	// changing the template schema.
	Resolver ApproverResolver
}

// NewEngine returns a WorkflowEngine wired with default ID/clock implementations
// and the static ApproverIDs resolver.
func NewEngine() *WorkflowEngine {
	return &WorkflowEngine{
		IDGenerator: defaultIDGenerator,
		Clock:       time.Now,
		Resolver:    defaultApproverResolver{},
	}
}

// approvers fetches the reviewer list for stage via the engine's resolver.
// Centralised so every approval-related query asks the same source of truth.
func (e *WorkflowEngine) approvers(app Application, stage WorkflowStage) ([]string, error) {
	if e.Resolver == nil {
		return stage.ApproverIDs, nil
	}
	return e.Resolver.Resolve(app, stage)
}

// usingDefaultResolver reports whether the engine is wired with the built-in
// static resolver. validateTemplate only enforces the "ApproverIDs must be
// populated and unique" rule in that case; with a custom resolver, the
// template's ApproverIDs may legitimately be empty or carry role keys.
func (e *WorkflowEngine) usingDefaultResolver() bool {
	if e.Resolver == nil {
		return true
	}
	_, ok := e.Resolver.(defaultApproverResolver)
	return ok
}

func defaultIDGenerator() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return time.Now().UTC().Format("20060102T150405.000000000")
	}
	return hex.EncodeToString(b)
}

// ----- Permission / visibility queries -----

// CanView reports whether userID is allowed to read the application.
// Owner can always view. Approvers in stages reached so far can view as well.
func (e *WorkflowEngine) CanView(app Application, template WorkflowTemplate, userID string) bool {
	if userID == app.OwnerID {
		return true
	}
	if app.Status == StatusDraft {
		return false
	}

	maxStage := max(app.CurrentStageIndex, app.ReturnStageIndex)
	if maxStage <= 0 {
		return false
	}

	for _, stage := range template.Stages {
		if stage.StageIndex > maxStage {
			continue
		}
		ids, err := e.approvers(app, stage)
		if err != nil {
			// Conservative deny: a resolver error must not silently grant
			// visibility. The caller can surface the error via Approve.
			return false
		}
		if slices.Contains(ids, userID) {
			return true
		}
	}
	return false
}

// CanEditForm reports whether userID may modify the application form fields.
// Only the owner, and only while in Draft or Returned, may edit.
func (e *WorkflowEngine) CanEditForm(app Application, userID string) bool {
	if userID != app.OwnerID {
		return false
	}
	return app.Status == StatusDraft || app.Status == StatusReturned
}

// CanReview reports whether userID is one of the approvers for the current stage.
// It performs the static permission check; the "already approved in current round"
// check is enforced inside Approve.
func (e *WorkflowEngine) CanReview(app Application, template WorkflowTemplate, userID string) bool {
	if app.Status != StatusInReview {
		return false
	}
	if app.CurrentStageIndex < 1 || app.CurrentStageIndex > len(template.Stages) {
		return false
	}
	stage := template.Stages[app.CurrentStageIndex-1]
	ids, err := e.approvers(app, stage)
	if err != nil {
		return false
	}
	return slices.Contains(ids, userID)
}

// CanResubmit reports whether userID may re-submit a returned application.
func (e *WorkflowEngine) CanResubmit(app Application, userID string) bool {
	if userID != app.OwnerID {
		return false
	}
	return app.Status == StatusReturned
}

// CanWithdraw reports whether userID may pull the application back to Draft.
// Only the owner, and only while the case is still In_Review, may withdraw —
// once a case is Returned it is already in the owner's hands, and terminal
// states cannot be reopened.
func (e *WorkflowEngine) CanWithdraw(app Application, userID string) bool {
	if userID != app.OwnerID {
		return false
	}
	return app.Status == StatusInReview
}

// CanRevokeApprove reports whether operatorID may cancel their own approval at
// the current stage. Revocation is only meaningful for an ALL (multi-sign)
// stage that has NOT yet collected enough approvals to advance: once the stage
// advances, the operator is no longer the current-stage reviewer and CanReview
// already returns false. SINGLE stages advance on the first approval, so there
// is never a pending approval to take back.
func (e *WorkflowEngine) CanRevokeApprove(app Application, template WorkflowTemplate, operatorID string, logs []ReviewLog) bool {
	if app.WorkflowID != template.ID {
		return false
	}
	if !e.CanReview(app, template, operatorID) {
		return false
	}
	if template.Stages[app.CurrentStageIndex-1].ReviewType != ReviewTypeAll {
		return false
	}
	return hasUserApprovedInCurrentRound(logs, app.CurrentStageIndex, operatorID)
}

// ----- State transitions -----

// Submit transitions a Draft application into In_Review at stage 1.
func (e *WorkflowEngine) Submit(app Application, template WorkflowTemplate) (Application, ReviewLog, error) {
	if app.Status != StatusDraft {
		return app, ReviewLog{}, ErrInvalidStatus
	}
	if err := e.validateTemplate(template); err != nil {
		return app, ReviewLog{}, err
	}
	if app.WorkflowID != template.ID {
		return app, ReviewLog{}, ErrTemplateMismatch
	}

	app.Status = StatusInReview
	app.CurrentStageIndex = 1
	app.ReturnStageIndex = 0

	log := ReviewLog{
		ID:            e.IDGenerator(),
		ApplicationID: app.ID,
		StageIndex:    1,
		OperatorID:    app.OwnerID,
		Action:        ActionSubmit,
		CreatedAt:     e.Clock(),
	}
	return app, log, nil
}

// Withdraw lets the owner pull a still-in-review application back to Draft so
// it can be edited and submitted again (or abandoned). The originating stage is
// recorded on the WITHDRAW log for audit; the application's stage pointers are
// cleared. Any approvals collected so far are left in the log but become
// inert: the next Submit appends a fresh SUBMIT entry, which starts a new round
// and excludes them from the count.
//
// Caller identity is trusted, mirroring Submit/Resubmit: the engine only
// enforces that the case is In_Review and stamps the log with app.OwnerID.
// Use CanWithdraw to gate the action on owner identity in the layer above.
func (e *WorkflowEngine) Withdraw(app Application, template WorkflowTemplate, comment string) (Application, ReviewLog, error) {
	if app.WorkflowID != template.ID {
		return app, ReviewLog{}, ErrTemplateMismatch
	}
	if app.Status != StatusInReview {
		return app, ReviewLog{}, ErrInvalidStatus
	}

	log := ReviewLog{
		ID:            e.IDGenerator(),
		ApplicationID: app.ID,
		StageIndex:    app.CurrentStageIndex,
		OperatorID:    app.OwnerID,
		Action:        ActionWithdraw,
		Comment:       comment,
		CreatedAt:     e.Clock(),
	}

	app.Status = StatusDraft
	app.CurrentStageIndex = 0
	app.ReturnStageIndex = 0
	return app, log, nil
}

// Approve records an approval. With ReviewTypeAll it counts approvals collected
// in the current round; the stage advances only when the full set has approved.
func (e *WorkflowEngine) Approve(app Application, template WorkflowTemplate, operatorID string, logs []ReviewLog) (Application, ReviewLog, error) {
	if app.WorkflowID != template.ID {
		return app, ReviewLog{}, ErrTemplateMismatch
	}
	if !e.CanReview(app, template, operatorID) {
		return app, ReviewLog{}, ErrNoPermission
	}

	currentStage := app.CurrentStageIndex
	stage := template.Stages[currentStage-1]

	if hasUserApprovedInCurrentRound(logs, currentStage, operatorID) {
		return app, ReviewLog{}, ErrAlreadyApproved
	}

	log := ReviewLog{
		ID:            e.IDGenerator(),
		ApplicationID: app.ID,
		StageIndex:    currentStage,
		OperatorID:    operatorID,
		Action:        ActionApprove,
		CreatedAt:     e.Clock(),
	}

	advance := false
	switch stage.ReviewType {
	case ReviewTypeSingle:
		advance = true
	case ReviewTypeAll:
		ids, err := e.approvers(app, stage)
		if err != nil {
			return app, ReviewLog{}, err
		}
		already := countCurrentRoundApprovers(logs, currentStage)
		if already+1 >= len(ids) {
			advance = true
		}
	default:
		return app, ReviewLog{}, ErrInvalidTemplate
	}

	if advance {
		app.CurrentStageIndex++
		if app.CurrentStageIndex > len(template.Stages) {
			// Pin to the last stage so historical approvers retain visibility
			// (CanView relies on max(CurrentStageIndex, ReturnStageIndex)).
			app.Status = StatusApproved
			app.CurrentStageIndex = len(template.Stages)
		}
	}
	return app, log, nil
}

// RevokeApprove cancels the operator's own approval at the current stage,
// appending a REVOKE_APPROVE log that nets out their earlier APPROVE for the
// round. The application state is unchanged — the stage has not advanced, so
// only the running approval count drops by one and the operator is free to
// approve again later.
//
// It is intentionally limited: a reviewer can only take back an approval that
// has NOT yet pushed the stage forward. That window exists only for ALL
// (multi-sign) stages with an outstanding quorum — see CanRevokeApprove.
//   - SINGLE stages advance immediately, so there is nothing pending to revoke
//     (returns ErrRevokeNotAllowed).
//   - Once an ALL stage collects its last approval it advances, after which the
//     operator fails CanReview (returns ErrNoPermission).
func (e *WorkflowEngine) RevokeApprove(app Application, template WorkflowTemplate, operatorID string, comment string, logs []ReviewLog) (Application, ReviewLog, error) {
	if app.WorkflowID != template.ID {
		return app, ReviewLog{}, ErrTemplateMismatch
	}
	if !e.CanReview(app, template, operatorID) {
		return app, ReviewLog{}, ErrNoPermission
	}

	currentStage := app.CurrentStageIndex
	stage := template.Stages[currentStage-1]
	if stage.ReviewType != ReviewTypeAll {
		return app, ReviewLog{}, ErrRevokeNotAllowed
	}
	if !hasUserApprovedInCurrentRound(logs, currentStage, operatorID) {
		return app, ReviewLog{}, ErrNothingToRevoke
	}

	log := ReviewLog{
		ID:            e.IDGenerator(),
		ApplicationID: app.ID,
		StageIndex:    currentStage,
		OperatorID:    operatorID,
		Action:        ActionRevokeApprove,
		Comment:       comment,
		CreatedAt:     e.Clock(),
	}
	// State is deliberately untouched: an ALL stage with an outstanding quorum
	// stays at the same stage in In_Review; only the netted approval count moves.
	return app, log, nil
}

// Return puts the application back to the owner for modification.
// Records the originating stage in ReturnStageIndex for DIRECT-mode resubmission.
func (e *WorkflowEngine) Return(app Application, template WorkflowTemplate, operatorID string, comment string) (Application, ReviewLog, error) {
	if app.WorkflowID != template.ID {
		return app, ReviewLog{}, ErrTemplateMismatch
	}
	if !e.CanReview(app, template, operatorID) {
		return app, ReviewLog{}, ErrNoPermission
	}
	if comment == "" {
		return app, ReviewLog{}, ErrCommentRequired
	}

	log := ReviewLog{
		ID:            e.IDGenerator(),
		ApplicationID: app.ID,
		StageIndex:    app.CurrentStageIndex,
		OperatorID:    operatorID,
		Action:        ActionReturn,
		Comment:       comment,
		CreatedAt:     e.Clock(),
	}

	app.ReturnStageIndex = app.CurrentStageIndex
	app.CurrentStageIndex = 0
	app.Status = StatusReturned
	return app, log, nil
}

// Resubmit moves a Returned application back into review. STRICT mode restarts
// from stage 1; DIRECT mode resumes at the original return stage.
func (e *WorkflowEngine) Resubmit(app Application, template WorkflowTemplate) (Application, ReviewLog, error) {
	if app.Status != StatusReturned {
		return app, ReviewLog{}, ErrInvalidStatus
	}
	if err := e.validateTemplate(template); err != nil {
		return app, ReviewLog{}, err
	}
	if app.WorkflowID != template.ID {
		return app, ReviewLog{}, ErrTemplateMismatch
	}

	switch template.ReturnMode {
	case ReturnModeStrict:
		app.CurrentStageIndex = 1
	case ReturnModeDirect:
		if app.ReturnStageIndex < 1 || app.ReturnStageIndex > len(template.Stages) {
			// Template changed underneath us; do not silently relocate the
			// application — let the caller decide (e.g. reflow to stage 1).
			return app, ReviewLog{}, ErrStaleReturnStage
		}
		app.CurrentStageIndex = app.ReturnStageIndex
	default:
		return app, ReviewLog{}, ErrInvalidTemplate
	}

	enteringStage := app.CurrentStageIndex
	app.Status = StatusInReview
	app.ReturnStageIndex = 0

	log := ReviewLog{
		ID:            e.IDGenerator(),
		ApplicationID: app.ID,
		StageIndex:    enteringStage,
		OperatorID:    app.OwnerID,
		Action:        ActionSubmit,
		CreatedAt:     e.Clock(),
	}
	return app, log, nil
}

// ResetToFirstSubmit rolls a non-terminal application back to the state it
// occupied immediately after the very first Submit: Status = In_Review,
// CurrentStageIndex = 1, ReturnStageIndex = 0. A fresh SUBMIT log is produced
// so the engine's round-boundary logic invalidates every stale APPROVE.
//
// Service.SaveTemplate calls this on every in-flight application whenever the
// template definition changes, so reviewers re-approve the new flow.
func (e *WorkflowEngine) ResetToFirstSubmit(app Application, template WorkflowTemplate) (Application, ReviewLog, error) {
	if app.Status != StatusInReview && app.Status != StatusReturned {
		return app, ReviewLog{}, ErrInvalidStatus
	}
	if err := e.validateTemplate(template); err != nil {
		return app, ReviewLog{}, err
	}
	if app.WorkflowID != template.ID {
		return app, ReviewLog{}, ErrTemplateMismatch
	}

	app.Status = StatusInReview
	app.CurrentStageIndex = 1
	app.ReturnStageIndex = 0

	log := ReviewLog{
		ID:            e.IDGenerator(),
		ApplicationID: app.ID,
		StageIndex:    1,
		OperatorID:    app.OwnerID,
		Action:        ActionSubmit,
		Comment:       "template updated; flow reset to first submission",
		CreatedAt:     e.Clock(),
	}
	return app, log, nil
}

// RejectClose terminally closes the application. Requires a comment.
func (e *WorkflowEngine) RejectClose(app Application, template WorkflowTemplate, operatorID string, comment string) (Application, ReviewLog, error) {
	if app.WorkflowID != template.ID {
		return app, ReviewLog{}, ErrTemplateMismatch
	}
	if !e.CanReview(app, template, operatorID) {
		return app, ReviewLog{}, ErrNoPermission
	}
	if comment == "" {
		return app, ReviewLog{}, ErrCommentRequired
	}

	log := ReviewLog{
		ID:            e.IDGenerator(),
		ApplicationID: app.ID,
		StageIndex:    app.CurrentStageIndex,
		OperatorID:    operatorID,
		Action:        ActionRejectClose,
		Comment:       comment,
		CreatedAt:     e.Clock(),
	}

	// Preserve CurrentStageIndex (the stage where rejection happened) so that
	// approvers at and below that stage keep visibility via CanView.
	app.Status = StatusRejectedClosed
	app.ReturnStageIndex = 0
	return app, log, nil
}

// ----- helpers -----

func (e *WorkflowEngine) validateTemplate(template WorkflowTemplate) error {
	if len(template.Stages) == 0 {
		return ErrTemplateEmpty
	}
	switch template.ReturnMode {
	case ReturnModeStrict, ReturnModeDirect:
	default:
		return ErrInvalidTemplate
	}
	checkApproverIDs := e.usingDefaultResolver()
	for i, stage := range template.Stages {
		if stage.StageIndex != i+1 {
			// StageIndex must be 1-based and contiguous; otherwise the
			// engine's stage[currentStage-1] indexing breaks.
			return ErrInvalidTemplate
		}
		switch stage.ReviewType {
		case ReviewTypeSingle, ReviewTypeAll:
		default:
			return ErrInvalidTemplate
		}
		if !checkApproverIDs {
			// A custom resolver supplies approvers at runtime; the template's
			// ApproverIDs may legitimately be empty or carry opaque role keys
			// the engine cannot validate here.
			continue
		}
		if len(stage.ApproverIDs) == 0 {
			// An ALL stage with no approvers would auto-advance; a SINGLE
			// stage with no approvers can never advance. Disallow both.
			return ErrInvalidTemplate
		}
		seen := make(map[string]struct{}, len(stage.ApproverIDs))
		for _, aid := range stage.ApproverIDs {
			if aid == "" {
				return ErrInvalidTemplate
			}
			if _, dup := seen[aid]; dup {
				// Duplicates would let len(ApproverIDs) exceed the number of
				// distinct approvers, locking an ALL stage forever.
				return ErrInvalidTemplate
			}
			seen[aid] = struct{}{}
		}
	}
	return nil
}

// latestSubmitIndex returns the slice index of the most recent SUBMIT log,
// which marks the boundary between approval rounds.
func latestSubmitIndex(logs []ReviewLog) int {
	idx := -1
	for i, l := range logs {
		if l.Action == ActionSubmit {
			idx = i
		}
	}
	return idx
}

// netRoundApprovers returns the set of operators who currently hold a live
// approval for stage within the latest round. Each operator's standing is
// decided by their LAST APPROVE / REVOKE_APPROVE entry: a later REVOKE_APPROVE
// cancels an earlier APPROVE, and a subsequent APPROVE reinstates it. With no
// revocations in play this reduces to "everyone who approved", preserving the
// original counting behaviour.
func netRoundApprovers(logs []ReviewLog, stage int) map[string]struct{} {
	start := latestSubmitIndex(logs) + 1
	standing := make(map[string]bool)
	for i := start; i < len(logs); i++ {
		l := logs[i]
		if l.StageIndex != stage {
			continue
		}
		switch l.Action {
		case ActionApprove:
			standing[l.OperatorID] = true
		case ActionRevokeApprove:
			standing[l.OperatorID] = false
		}
	}
	approvers := make(map[string]struct{}, len(standing))
	for op, live := range standing {
		if live {
			approvers[op] = struct{}{}
		}
	}
	return approvers
}

func hasUserApprovedInCurrentRound(logs []ReviewLog, stage int, userID string) bool {
	_, ok := netRoundApprovers(logs, stage)[userID]
	return ok
}

func countCurrentRoundApprovers(logs []ReviewLog, stage int) int {
	return len(netRoundApprovers(logs, stage))
}
