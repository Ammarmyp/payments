package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const rollbackTimeout = 3 * time.Second

// beforeCommitHook is a test-only seam (nil in production).
var beforeCommitHook func() error

// SetBeforeCommitHook fails the commit path after fn succeeds (tests). Returns a restore func.
func SetBeforeCommitHook(fn func() error) func() {
	beforeCommitHook = fn
	return func() { beforeCommitHook = nil }
}

// InTx runs fn inside a database transaction.
// On success it commits; on error or panic it rolls back. Commit failures are CommitError.
// Rollback uses a short cleanup context so a canceled caller context cannot stick the pool.
func InTx(ctx context.Context, pool *pgxpool.Pool, fn func(ctx context.Context, tx pgx.Tx) error) (err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres: begin: %w", err)
	}

	defer func() {
		if p := recover(); p != nil {
			rollback(ctx, tx)
			panic(p)
		}
		if err != nil {
			rollback(ctx, tx)
			return
		}
		if beforeCommitHook != nil {
			if hookErr := beforeCommitHook(); hookErr != nil {
				rollback(ctx, tx)
				err = &CommitError{Err: hookErr}
				return
			}
		}
		if commitErr := tx.Commit(ctx); commitErr != nil {
			err = &CommitError{Err: commitErr}
		}
	}()

	err = fn(ctx, tx)
	return err
}

func rollback(parent context.Context, tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), rollbackTimeout)
	defer cancel()
	_ = tx.Rollback(ctx)
}
