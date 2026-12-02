package wallet

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// accountLocker locks one Account row inside an open transaction.
type accountLocker interface {
	LockAccount(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Account, error)
}

// LockAccount takes FOR NO KEY UPDATE on the Account row inside an open
// transaction (ADR-0003). The lock lasts until tx commits or rolls back.
func (s *Store) LockAccount(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Account, error) {
	if tx == nil {
		return Account{}, fmt.Errorf("wallet: lock account requires an open transaction")
	}
	row, err := s.q.WithTx(tx).LockAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("wallet: lock account: %w", err)
	}
	return accountFromDB(row)
}

// LockAccountsInOrder locks two distinct Accounts with FOR NO KEY UPDATE in
// ascending UUID order (ADR-0003), regardless of argument order. Returns the
// locked rows in that same canonical order (lower ID first).
func (s *Store) LockAccountsInOrder(ctx context.Context, tx pgx.Tx, a, b uuid.UUID) (Account, Account, error) {
	return lockAccountsInOrder(ctx, s, tx, a, b)
}

// lockAccountsInOrder is the canonical two-Account lock sequence: lower UUID
// first, then the other. Source vs destination never decides order.
func lockAccountsInOrder(ctx context.Context, locker accountLocker, tx pgx.Tx, a, b uuid.UUID) (Account, Account, error) {
	if a == b {
		return Account{}, Account{}, fmt.Errorf("wallet: lock accounts requires two distinct ids")
	}
	firstID, secondID := a, b
	if bytes.Compare(a[:], b[:]) > 0 {
		firstID, secondID = b, a
	}

	first, err := locker.LockAccount(ctx, tx, firstID)
	if err != nil {
		return Account{}, Account{}, err
	}
	second, err := locker.LockAccount(ctx, tx, secondID)
	if err != nil {
		return Account{}, Account{}, err
	}
	return first, second, nil
}
