package workflow

import "time"

// Application status values.
const (
	StatusDraft          = "Draft"
	StatusInReview       = "In_Review"
	StatusReturned       = "Returned"
	StatusApproved       = "Approved"
	StatusRejectedClosed = "Rejected_Closed"
)

// Return mode values for WorkflowTemplate.
const (
	ReturnModeStrict = "STRICT"
	ReturnModeDirect = "DIRECT"
)

// Review type values for WorkflowStage.
const (
	ReviewTypeSingle = "SINGLE"
	ReviewTypeAll    = "ALL"
)

// Action values for ReviewLog.
const (
	ActionSubmit      = "SUBMIT"
	ActionApprove     = "APPROVE"
	ActionReturn      = "RETURN"
	ActionRejectClose = "REJECT_CLOSE"
	// ActionWithdraw is recorded when the owner pulls a still-in-review
	// application back to Draft.
	ActionWithdraw = "WITHDRAW"
	// ActionRevokeApprove is recorded when a reviewer cancels their own,
	// not-yet-decisive approval within the current round.
	ActionRevokeApprove = "REVOKE_APPROVE"
)

// WorkflowTemplate defines the static configuration of a workflow.
type WorkflowTemplate struct {
	ID         string
	ReturnMode string
	Stages     []WorkflowStage
}

// WorkflowStage defines a single approval stage.
type WorkflowStage struct {
	StageIndex  int
	ReviewType  string
	ApproverIDs []string
}

// Application represents a single workflow instance and its mutable state.
type Application struct {
	ID                string
	WorkflowID        string
	OwnerID           string
	Status            string
	CurrentStageIndex int
	ReturnStageIndex  int
}

// ReviewLog records a single action performed against an Application.
type ReviewLog struct {
	ID            string
	ApplicationID string
	StageIndex    int
	OperatorID    string
	Action        string
	Comment       string
	CreatedAt     time.Time
}
