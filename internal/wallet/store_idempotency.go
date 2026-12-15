package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ammarmyp/payments/internal/wallet/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type idempotencyClaim struct {
	Won bool
	Rec IdempotencyRecord
}

func claimIdempotency(ctx context.Context, q *db.Queries, scope, key, operation, fingerprint string) (idempotencyClaim, error) {
	row, err := q.ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{
		Scope:             scope,
		Key:               key,
		Operation:         operation,
		Fingerprint:       fingerprint,
		RetentionInterval: retentionIntervalSQL,
	})
	if err == nil {
		return idempotencyClaim{Won: true, Rec: recordFromDB(row)}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return idempotencyClaim{}, fmt.Errorf("wallet: claim idempotency key: %w", err)
	}

	existing, err := q.GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{Scope: scope, Key: key})
	if err != nil {
		return idempotencyClaim{}, fmt.Errorf("wallet: get idempotency key: %w", err)
	}
	rec := recordFromDB(existing)
	if rec.Fingerprint != fingerprint {
		return idempotencyClaim{}, ErrIdempotencyKeyReused
	}
	if rec.Outcome == "" {
		return idempotencyClaim{}, fmt.Errorf("wallet: idempotency key %q in scope %q has no outcome", key, scope)
	}
	return idempotencyClaim{Won: false, Rec: rec}, nil
}

func completeIdempotency(ctx context.Context, q *db.Queries, scope, key, outcome string, ledgerTxID *uuid.UUID) (IdempotencyRecord, error) {
	row, err := q.CompleteIdempotencyKey(ctx, db.CompleteIdempotencyKeyParams{
		Scope:               scope,
		Key:                 key,
		Outcome:             pgtype.Text{String: outcome, Valid: true},
		LedgerTransactionID: ledgerTxID,
	})
	if err != nil {
		return IdempotencyRecord{}, fmt.Errorf("wallet: complete idempotency key: %w", err)
	}
	return recordFromDB(row), nil
}

func getIdempotency(ctx context.Context, q *db.Queries, scope, key string) (IdempotencyRecord, bool, error) {
	row, err := q.GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{Scope: scope, Key: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return IdempotencyRecord{}, false, nil
	}
	if err != nil {
		return IdempotencyRecord{}, false, fmt.Errorf("wallet: get idempotency key: %w", err)
	}
	rec := recordFromDB(row)
	if rec.Outcome == "" {
		return IdempotencyRecord{}, false, nil
	}
	return rec, true, nil
}

// PurgeExpiredIdempotencyKeys deletes up to limit expired key records.
func (s *Store) PurgeExpiredIdempotencyKeys(ctx context.Context, limit int32) (int, error) {
	if limit <= 0 {
		return 0, fmt.Errorf("wallet: purge limit must be positive")
	}
	rows, err := s.q.PurgeExpiredIdempotencyKeys(ctx, limit)
	if err != nil {
		return 0, fmt.Errorf("wallet: purge idempotency keys: %w", err)
	}
	return len(rows), nil
}

func recordFromDB(row db.IdempotencyKey) IdempotencyRecord {
	rec := IdempotencyRecord{
		Scope:               row.Scope,
		Key:                 row.Key,
		Operation:           row.Operation,
		Fingerprint:         row.Fingerprint,
		LedgerTransactionID: row.LedgerTransactionID,
	}
	if row.Outcome.Valid {
		rec.Outcome = row.Outcome.String
	}
	return rec
}
