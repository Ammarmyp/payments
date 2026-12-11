package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/postgres"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestClassify(t *testing.T) {
	pg := func(code string) error {
		return &pgconn.PgError{Code: code, Message: "pg " + code}
	}
	wrappedPG := func(code string) error {
		return fmt.Errorf("wallet: op: %w", pg(code))
	}
	commitPG := func(code string) error {
		return &postgres.CommitError{Err: pg(code)}
	}

	var validation apperr.ValidationError
	validation.Add("amount", "must be greater than zero")

	tests := []struct {
		name string
		err  error
		want postgres.Class
	}{
		{name: "nil", err: nil, want: postgres.ClassOK},
		{name: "rule error", err: apperr.NewRule("insufficient_funds", "insufficient funds"), want: postgres.ClassPassThrough},
		{name: "wrapped rule error", err: fmt.Errorf("src: %w", apperr.NewRule("insufficient_funds", "insufficient funds")), want: postgres.ClassPassThrough},
		{name: "validation error", err: validation.Err(), want: postgres.ClassPassThrough},
		{name: "apperr not found", err: apperr.ErrNotFound, want: postgres.ClassPassThrough},
		{name: "wrapped apperr", err: fmt.Errorf("account: %w", apperr.ErrNotFound), want: postgres.ClassPassThrough},
		{name: "40P01 deadlock", err: pg("40P01"), want: postgres.ClassRetryable},
		{name: "40001 serialization", err: pg("40001"), want: postgres.ClassRetryable},
		{name: "wrapped 40P01", err: wrappedPG("40P01"), want: postgres.ClassRetryable},
		{name: "commit-wrapped 40P01", err: commitPG("40P01"), want: postgres.ClassRetryable},
		{name: "commit-wrapped 40001", err: commitPG("40001"), want: postgres.ClassRetryable},
		{name: "55P03 lock_not_available", err: pg("55P03"), want: postgres.ClassAborted},
		{name: "57014 query_canceled", err: pg("57014"), want: postgres.ClassAborted},
		{name: "23505 unique_violation", err: pg("23505"), want: postgres.ClassAborted},
		{name: "23514 check_violation", err: pg("23514"), want: postgres.ClassAborted},
		{name: "23503 foreign_key_violation", err: pg("23503"), want: postgres.ClassAborted},
		{name: "25P02 in_failed_sql_transaction", err: pg("25P02"), want: postgres.ClassAborted},
		{name: "wrapped 23514", err: wrappedPG("23514"), want: postgres.ClassAborted},
		{name: "commit-wrapped 23514", err: commitPG("23514"), want: postgres.ClassAborted},
		{name: "network before commit", err: errors.New("connection reset"), want: postgres.ClassUnavailable},
		{name: "context canceled before commit", err: context.Canceled, want: postgres.ClassUnavailable},
		{name: "deadline exceeded before commit", err: context.DeadlineExceeded, want: postgres.ClassUnavailable},
		{name: "wrapped canceled before commit", err: fmt.Errorf("lock: %w", context.Canceled), want: postgres.ClassUnavailable},
		{name: "commit with plain network error", err: &postgres.CommitError{Err: errors.New("conn dead")}, want: postgres.ClassOutcomeUnknown},
		{name: "commit with canceled", err: &postgres.CommitError{Err: context.Canceled}, want: postgres.ClassOutcomeUnknown},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := postgres.Classify(tc.err)
			if got != tc.want {
				t.Fatalf("Classify(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestSQLSTATE(t *testing.T) {
	err := fmt.Errorf("wrap: %w", &pgconn.PgError{Code: "40P01"})
	if got := postgres.SQLSTATE(err); got != "40P01" {
		t.Fatalf("SQLSTATE = %q, want 40P01", got)
	}
	if got := postgres.SQLSTATE(errors.New("nope")); got != "" {
		t.Fatalf("SQLSTATE = %q, want empty", got)
	}
}
