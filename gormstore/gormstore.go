// Package gormstore provides a GORM-backed workflow.Store implementation.
//
// The package is driver-agnostic: callers supply a *gorm.DB connected with any
// driver (sqlite, postgres, mysql, …) and the store will create / use the same
// schema. See the package tests for an in-memory sqlite example, and the
// README for the postgres switch-over.
package gormstore

import (
	"context"
	"errors"

	"github.com/weedbox/workflow"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Store is a GORM-backed implementation of workflow.Store.
type Store struct {
	db *gorm.DB
	// inTx is true on the Store handed to Transact's callback. It triggers
	// SELECT ... FOR UPDATE on GetApplication so concurrent ALL-stage
	// approvals serialise correctly.
	inTx bool
}

// New wraps an existing *gorm.DB. The caller owns the DB lifecycle.
func New(db *gorm.DB) *Store {
	return &Store{db: db}
}

// supportsRowLocking reports whether the active driver enforces SELECT FOR
// UPDATE row locks. SQLite parses the clause but does not enforce row-level
// locking (it serialises at the database level instead), so we omit it there
// to avoid surprising no-ops while keeping the call cheap.
func supportsRowLocking(name string) bool {
	switch name {
	case "postgres", "mysql", "sqlserver":
		return true
	}
	return false
}

// AutoMigrate creates / updates the workflow tables for the configured driver.
func (s *Store) AutoMigrate() error {
	return s.db.AutoMigrate(
		&templateRow{},
		&applicationRow{},
		&reviewLogRow{},
	)
}

// DB returns the underlying *gorm.DB (useful for sharing connections / running
// custom queries against the same handle).
func (s *Store) DB() *gorm.DB { return s.db }

// ----- Template -----

func (s *Store) SaveTemplate(ctx context.Context, t workflow.WorkflowTemplate) error {
	row := templateToRow(t)
	return s.db.WithContext(ctx).Save(&row).Error
}

func (s *Store) GetTemplate(ctx context.Context, id string) (workflow.WorkflowTemplate, error) {
	var row templateRow
	if err := s.db.WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return workflow.WorkflowTemplate{}, workflow.ErrNotFound
		}
		return workflow.WorkflowTemplate{}, err
	}
	return templateFromRow(row), nil
}

// ----- Application -----

func (s *Store) SaveApplication(ctx context.Context, a workflow.Application) error {
	row := applicationToRow(a)
	return s.db.WithContext(ctx).Save(&row).Error
}

func (s *Store) GetApplication(ctx context.Context, id string) (workflow.Application, error) {
	var row applicationRow
	q := s.db.WithContext(ctx)
	if s.inTx && supportsRowLocking(s.db.Dialector.Name()) {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.First(&row, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return workflow.Application{}, workflow.ErrNotFound
		}
		return workflow.Application{}, err
	}
	return applicationFromRow(row), nil
}

// ListInFlightApplications returns every application of the given workflow
// whose Status is In_Review or Returned (i.e. all reflow targets when the
// template is updated).
func (s *Store) ListInFlightApplications(ctx context.Context, workflowID string) ([]workflow.Application, error) {
	var rows []applicationRow
	err := s.db.WithContext(ctx).
		Where("workflow_id = ? AND status IN ?", workflowID, []string{workflow.StatusInReview, workflow.StatusReturned}).
		Order("id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]workflow.Application, len(rows))
	for i, r := range rows {
		out[i] = applicationFromRow(r)
	}
	return out, nil
}

// ----- Review log -----

func (s *Store) AppendLog(ctx context.Context, l workflow.ReviewLog) error {
	row := logToRow(l)
	return s.db.WithContext(ctx).Create(&row).Error
}

func (s *Store) ListLogs(ctx context.Context, applicationID string) ([]workflow.ReviewLog, error) {
	var rows []reviewLogRow
	err := s.db.WithContext(ctx).
		Where("application_id = ?", applicationID).
		Order("seq ASC").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]workflow.ReviewLog, len(rows))
	for i, r := range rows {
		out[i] = logFromRow(r)
	}
	return out, nil
}

// ----- Transaction -----

// Transact runs fn inside a GORM transaction. The Store passed to fn is bound
// to the same transactional connection, so nested Save/AppendLog calls share
// the rollback boundary.
func (s *Store) Transact(ctx context.Context, fn func(workflow.Store) error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(&Store{db: tx, inTx: true})
	})
}
