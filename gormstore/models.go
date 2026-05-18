package gormstore

import (
	"time"

	"github.com/weedbox/workflow"
)

// templateRow is the GORM-side representation of WorkflowTemplate.
// Stages are persisted as JSON to keep the schema portable across drivers.
type templateRow struct {
	ID         string                   `gorm:"primaryKey;column:id;size:191"`
	ReturnMode string                   `gorm:"column:return_mode;size:32"`
	Stages     []workflow.WorkflowStage `gorm:"serializer:json;column:stages;type:text"`
}

func (templateRow) TableName() string { return "wf_templates" }

type applicationRow struct {
	ID                string `gorm:"primaryKey;column:id;size:191"`
	WorkflowID        string `gorm:"column:workflow_id;size:191;index"`
	OwnerID           string `gorm:"column:owner_id;size:191;index"`
	Status            string `gorm:"column:status;size:32;index"`
	CurrentStageIndex int    `gorm:"column:current_stage_index"`
	ReturnStageIndex  int    `gorm:"column:return_stage_index"`
}

func (applicationRow) TableName() string { return "wf_applications" }

type reviewLogRow struct {
	// Seq is an autoincrementing column that preserves insertion order across
	// drivers regardless of CreatedAt resolution (sqlite stores ns; postgres
	// truncates to µs, etc).
	Seq           uint64    `gorm:"primaryKey;autoIncrement;column:seq"`
	ID            string    `gorm:"column:id;size:191;uniqueIndex"`
	ApplicationID string    `gorm:"column:application_id;size:191;index"`
	StageIndex    int       `gorm:"column:stage_index"`
	OperatorID    string    `gorm:"column:operator_id;size:191"`
	Action        string    `gorm:"column:action;size:32"`
	Comment       string    `gorm:"column:comment;type:text"`
	CreatedAt     time.Time `gorm:"column:created_at"`
}

func (reviewLogRow) TableName() string { return "wf_review_logs" }

func templateFromRow(r templateRow) workflow.WorkflowTemplate {
	return workflow.WorkflowTemplate{
		ID:         r.ID,
		ReturnMode: r.ReturnMode,
		Stages:     r.Stages,
	}
}

func templateToRow(t workflow.WorkflowTemplate) templateRow {
	return templateRow{
		ID:         t.ID,
		ReturnMode: t.ReturnMode,
		Stages:     t.Stages,
	}
}

func applicationFromRow(r applicationRow) workflow.Application {
	return workflow.Application{
		ID:                r.ID,
		WorkflowID:        r.WorkflowID,
		OwnerID:           r.OwnerID,
		Status:            r.Status,
		CurrentStageIndex: r.CurrentStageIndex,
		ReturnStageIndex:  r.ReturnStageIndex,
	}
}

func applicationToRow(a workflow.Application) applicationRow {
	return applicationRow{
		ID:                a.ID,
		WorkflowID:        a.WorkflowID,
		OwnerID:           a.OwnerID,
		Status:            a.Status,
		CurrentStageIndex: a.CurrentStageIndex,
		ReturnStageIndex:  a.ReturnStageIndex,
	}
}

func logFromRow(r reviewLogRow) workflow.ReviewLog {
	return workflow.ReviewLog{
		ID:            r.ID,
		ApplicationID: r.ApplicationID,
		StageIndex:    r.StageIndex,
		OperatorID:    r.OperatorID,
		Action:        r.Action,
		Comment:       r.Comment,
		CreatedAt:     r.CreatedAt,
	}
}

func logToRow(l workflow.ReviewLog) reviewLogRow {
	return reviewLogRow{
		ID:            l.ID,
		ApplicationID: l.ApplicationID,
		StageIndex:    l.StageIndex,
		OperatorID:    l.OperatorID,
		Action:        l.Action,
		Comment:       l.Comment,
		CreatedAt:     l.CreatedAt,
	}
}
