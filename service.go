package workflow

import "context"

// Service is a convenience facade that combines a WorkflowEngine with a Store.
// Each public method loads the application, invokes the engine, then persists
// the new state and log inside a single transaction.
//
// Authorization boundary: Service is *not* an authentication layer. Submit,
// Resubmit and SaveTemplate do not take an operator argument and trust the
// caller to have already verified that the requester is allowed to perform
// the action (typically: requester == app.OwnerID for Submit/Resubmit, and a
// workflow admin role for SaveTemplate). Approve / Return / RejectClose do
// take an operatorID and the engine checks it against the stage's
// ApproverIDs, but that is a workflow-routing check, not a caller-identity
// check — wire authentication in the layer above.
type Service struct {
	Engine *WorkflowEngine
	Store  Store
}

// NewService wires an Engine (or a default one) with the provided Store.
func NewService(store Store, engine *WorkflowEngine) *Service {
	if engine == nil {
		engine = NewEngine()
	}
	return &Service{Engine: engine, Store: store}
}

// CreateDraft persists a brand new draft application. It is a thin helper —
// callers can also write the application themselves via Store.SaveApplication.
func (s *Service) CreateDraft(ctx context.Context, app Application) error {
	if app.Status == "" {
		app.Status = StatusDraft
	}
	return s.Store.SaveApplication(ctx, app)
}

// SaveTemplate persists a workflow template definition and, in the same
// transaction, reflows every in-flight application bound to that template.
//
// Reflow semantics: every application whose Status is In_Review or Returned is
// reset to the post-first-Submit state (Status=In_Review, CurrentStageIndex=1,
// ReturnStageIndex=0) and gets a new SUBMIT log appended. Approved /
// Rejected_Closed applications are terminal and are left untouched.
//
// This is intentionally aggressive — calling SaveTemplate again with the same
// definition still reflows. Callers who want a no-op update should compare
// templates upstream and skip the call.
func (s *Service) SaveTemplate(ctx context.Context, tpl WorkflowTemplate) error {
	return s.Store.Transact(ctx, func(st Store) error {
		if err := st.SaveTemplate(ctx, tpl); err != nil {
			return err
		}
		apps, err := st.ListInFlightApplications(ctx, tpl.ID)
		if err != nil {
			return err
		}
		for _, app := range apps {
			nextApp, log, err := s.Engine.ResetToFirstSubmit(app, tpl)
			if err != nil {
				return err
			}
			if err := st.SaveApplication(ctx, nextApp); err != nil {
				return err
			}
			if err := st.AppendLog(ctx, log); err != nil {
				return err
			}
		}
		return nil
	})
}

// Submit moves a Draft application to In_Review.
func (s *Service) Submit(ctx context.Context, applicationID string) (Application, ReviewLog, error) {
	return s.runTx(ctx, applicationID, func(st Store, app Application, tpl WorkflowTemplate, _ []ReviewLog) (Application, ReviewLog, error) {
		return s.Engine.Submit(app, tpl)
	})
}

// Approve records a stage approval, advancing the workflow when conditions are met.
func (s *Service) Approve(ctx context.Context, applicationID, operatorID string) (Application, ReviewLog, error) {
	return s.runTx(ctx, applicationID, func(st Store, app Application, tpl WorkflowTemplate, logs []ReviewLog) (Application, ReviewLog, error) {
		return s.Engine.Approve(app, tpl, operatorID, logs)
	})
}

// Return sends the application back to the owner for revision.
func (s *Service) Return(ctx context.Context, applicationID, operatorID, comment string) (Application, ReviewLog, error) {
	return s.runTx(ctx, applicationID, func(st Store, app Application, tpl WorkflowTemplate, _ []ReviewLog) (Application, ReviewLog, error) {
		return s.Engine.Return(app, tpl, operatorID, comment)
	})
}

// Withdraw pulls a still-in-review application back to Draft on the owner's
// behalf. Like Submit/Resubmit it trusts the caller to have verified that the
// requester is the owner; gate with Engine.CanWithdraw upstream if needed.
func (s *Service) Withdraw(ctx context.Context, applicationID, comment string) (Application, ReviewLog, error) {
	return s.runTx(ctx, applicationID, func(st Store, app Application, tpl WorkflowTemplate, _ []ReviewLog) (Application, ReviewLog, error) {
		return s.Engine.Withdraw(app, tpl, comment)
	})
}

// RevokeApprove cancels operatorID's own pending approval at the current stage.
// Only valid for an ALL stage whose quorum is still outstanding.
func (s *Service) RevokeApprove(ctx context.Context, applicationID, operatorID, comment string) (Application, ReviewLog, error) {
	return s.runTx(ctx, applicationID, func(st Store, app Application, tpl WorkflowTemplate, logs []ReviewLog) (Application, ReviewLog, error) {
		return s.Engine.RevokeApprove(app, tpl, operatorID, comment, logs)
	})
}

// Resubmit puts a Returned application back into the review queue.
func (s *Service) Resubmit(ctx context.Context, applicationID string) (Application, ReviewLog, error) {
	return s.runTx(ctx, applicationID, func(st Store, app Application, tpl WorkflowTemplate, _ []ReviewLog) (Application, ReviewLog, error) {
		return s.Engine.Resubmit(app, tpl)
	})
}

// RejectClose terminally closes the application.
func (s *Service) RejectClose(ctx context.Context, applicationID, operatorID, comment string) (Application, ReviewLog, error) {
	return s.runTx(ctx, applicationID, func(st Store, app Application, tpl WorkflowTemplate, _ []ReviewLog) (Application, ReviewLog, error) {
		return s.Engine.RejectClose(app, tpl, operatorID, comment)
	})
}

// ListLogs returns the chronological review log for an application.
func (s *Service) ListLogs(ctx context.Context, applicationID string) ([]ReviewLog, error) {
	return s.Store.ListLogs(ctx, applicationID)
}

// GetApplication loads a snapshot of the application state.
func (s *Service) GetApplication(ctx context.Context, applicationID string) (Application, error) {
	return s.Store.GetApplication(ctx, applicationID)
}

// runTx loads template/application/logs, hands them to the engine action, and
// persists the result atomically.
func (s *Service) runTx(
	ctx context.Context,
	applicationID string,
	action func(st Store, app Application, tpl WorkflowTemplate, logs []ReviewLog) (Application, ReviewLog, error),
) (Application, ReviewLog, error) {
	var updated Application
	var newLog ReviewLog

	err := s.Store.Transact(ctx, func(st Store) error {
		app, err := st.GetApplication(ctx, applicationID)
		if err != nil {
			return err
		}
		tpl, err := st.GetTemplate(ctx, app.WorkflowID)
		if err != nil {
			return err
		}
		logs, err := st.ListLogs(ctx, applicationID)
		if err != nil {
			return err
		}

		nextApp, log, err := action(st, app, tpl, logs)
		if err != nil {
			return err
		}
		if err := st.SaveApplication(ctx, nextApp); err != nil {
			return err
		}
		if err := st.AppendLog(ctx, log); err != nil {
			return err
		}
		updated, newLog = nextApp, log
		return nil
	})
	return updated, newLog, err
}
