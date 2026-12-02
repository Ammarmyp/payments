package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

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
