package postgres

import (
	"errors"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrOutcomeUnknown means COMMIT was sent and the failure does not prove abort.
var ErrOutcomeUnknown = errors.New("postgres: transaction outcome unknown")

// Class is how an attempt failure should be handled by retry policy.
type Class int

const (
	// ClassOK is a successful attempt (no error).
	ClassOK Class = iota
	// ClassPassThrough is a domain or validation failure: return as-is, do not retry.
	ClassPassThrough
	// ClassRetryable is a definite abort that may be retried (40P01, 40001).
	ClassRetryable
	// ClassAborted is a definite abort that must not be retried.
	ClassAborted
	// ClassUnavailable means nothing committed; safe to surface as unavailable.
	ClassUnavailable
	// ClassOutcomeUnknown means COMMIT was sent without a proving SQLSTATE.
	ClassOutcomeUnknown
)

func (c Class) String() string {
	switch c {
	case ClassOK:
		return "ok"
	case ClassPassThrough:
		return "pass_through"
	case ClassRetryable:
		return "retryable"
	case ClassAborted:
		return "aborted"
	case ClassUnavailable:
		return "unavailable"
	case ClassOutcomeUnknown:
		return "outcome_unknown"
	default:
		return "unknown"
	}
}

// CommitError is returned when tx.Commit fails. Classification treats this as
// "COMMIT was sent" when deciding outcome-unknown vs unavailable.
type CommitError struct {
	Err error
}

func (e *CommitError) Error() string {
	if e == nil || e.Err == nil {
		return "postgres: commit"
	}
	return "postgres: commit: " + e.Err.Error()
}

func (e *CommitError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Classify maps an attempt error to a retry/outcome class (ADR-0003).
func Classify(err error) Class {
	if err == nil {
		return ClassOK
	}
	if isOwnRule(err) {
		return ClassPassThrough
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "40P01", "40001":
			return ClassRetryable
		default:
			return ClassAborted
		}
	}

	var commitErr *CommitError
	if errors.As(err, &commitErr) {
		return ClassOutcomeUnknown
	}

	return ClassUnavailable
}

// SQLSTATE returns the PostgreSQL SQLSTATE when err unwraps to a PgError.
func SQLSTATE(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func isOwnRule(err error) bool {
	var rule *apperr.RuleError
	if errors.As(err, &rule) && rule != nil {
		return true
	}
	var valid *apperr.ValidationError
	if errors.As(err, &valid) && valid != nil && len(valid.Fields) > 0 {
		return true
	}
	var app *apperr.Error
	if errors.As(err, &app) && app != nil {
		switch app.Code {
		case apperr.InvalidArgument, apperr.NotFound, apperr.FailedPrecondition, apperr.Conflict:
			return true
		}
	}
	return false
}
