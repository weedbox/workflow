package workflow

import (
	"context"
	"errors"
)

// ErrNotFound is returned by Store implementations when a record cannot be located.
var ErrNotFound = errors.New("workflow: record not found")

// Store abstracts the persistence layer for templates, applications and logs.
//
// Implementations must keep ReviewLog ordering stable (insertion order) since
// the engine treats the latest SUBMIT entry as the "current round" boundary.
type Store interface {
	// Templates
	SaveTemplate(ctx context.Context, t WorkflowTemplate) error
	GetTemplate(ctx context.Context, id string) (WorkflowTemplate, error)

	// Applications
	SaveApplication(ctx context.Context, a Application) error
	GetApplication(ctx context.Context, id string) (Application, error)
	// ListInFlightApplications returns every application bound to workflowID
	// whose Status is In_Review or Returned. Used by Service.SaveTemplate to
	// reflow in-flight applications whenever the template is updated.
	ListInFlightApplications(ctx context.Context, workflowID string) ([]Application, error)

	// Review logs
	AppendLog(ctx context.Context, l ReviewLog) error
	ListLogs(ctx context.Context, applicationID string) ([]ReviewLog, error)

	// Transact runs fn inside a single transaction. The Store handed to fn is
	// scoped to that transaction; commits/rollbacks are managed by the impl.
	Transact(ctx context.Context, fn func(s Store) error) error
}
