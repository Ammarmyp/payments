package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/postgres"
	"github.com/Ammarmyp/payments/internal/wallet/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// CreatePaymentParams moves Amount from one owned Account to another as one
// Ledger Transaction (glossary: Payment). ID must be application-generated.
type CreatePaymentParams struct {
	ID                   uuid.UUID
	SourceAccountID      uuid.UUID
	DestinationAccountID uuid.UUID
	Amount               int64
	Currency             string
}

// CreatePayment locks both Accounts in canonical order, checks the source
// Account Balance, then posts debit source / credit destination in one tx
// (ADR-0003). Persist nothing when funds are insufficient.
func (s *Store) CreatePayment(ctx context.Context, params CreatePaymentParams) (LedgerTransaction, error) {
	if err := validateCreatePayment(params); err != nil {
		return LedgerTransaction{}, err
	}

	postParams := PostLedgerTransactionParams{
		ID:          params.ID,
		Description: "payment",
		Entries: []EntryInput{
			{
				AccountID: params.SourceAccountID,
				Direction: EntryDirectionDebit,
				Amount:    params.Amount,
				Currency:  params.Currency,
			},
			{
				AccountID: params.DestinationAccountID,
				Direction: EntryDirectionCredit,
				Amount:    params.Amount,
				Currency:  params.Currency,
			},
		},
	}
	if err := validatePost(postParams); err != nil {
		return LedgerTransaction{}, err
	}

	var posted LedgerTransaction
	err := postgres.InTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		q := s.q.WithTx(tx)

		rows, err := q.LockAccounts(ctx, db.LockAccountsParams{
			ID:   params.SourceAccountID,
			ID_2: params.DestinationAccountID,
		})
		if err != nil {
			return fmt.Errorf("wallet: lock accounts: %w", err)
		}
		if len(rows) != 2 {
			return ErrAccountNotFound
		}

		byID := make(map[uuid.UUID]db.Account, 2)
		for _, row := range rows {
			byID[row.ID] = row
		}
		src, okSrc := byID[params.SourceAccountID]
		dst, okDst := byID[params.DestinationAccountID]
		if !okSrc || !okDst {
			return ErrAccountNotFound
		}
		if src.Kind != db.AccountKindWallet || dst.Kind != db.AccountKindWallet {
			return ErrAccountNotFound
		}
		if src.Currency != params.Currency || dst.Currency != params.Currency {
			var v apperr.ValidationError
			v.Add("currency", "must match account currency")
			return v.Err()
		}

		bal, err := q.GetAccountBalance(ctx, params.SourceAccountID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrAccountNotFound
			}
			return fmt.Errorf("wallet: get source balance: %w", err)
		}
		if bal.Balance < params.Amount {
			return ErrInsufficientFunds
		}

		posted, err = postLedgerTransactionTx(ctx, q, postParams)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrInsufficientFunds) || errors.Is(err, ErrAccountNotFound) {
			return LedgerTransaction{}, err
		}
		var valid *apperr.ValidationError
		if errors.As(err, &valid) {
			return LedgerTransaction{}, err
		}
		return LedgerTransaction{}, mapPostError(err)
	}
	return posted, nil
}

func validateCreatePayment(params CreatePaymentParams) error {
	var v apperr.ValidationError
	if params.ID == uuid.Nil {
		v.Add("id", "must be application-generated")
	}
	if params.SourceAccountID == uuid.Nil {
		v.Add("source_account_id", "must be a UUID")
	}
	if params.DestinationAccountID == uuid.Nil {
		v.Add("destination_account_id", "must be a UUID")
	}
	if params.SourceAccountID != uuid.Nil && params.DestinationAccountID != uuid.Nil &&
		params.SourceAccountID == params.DestinationAccountID {
		v.Add("destination_account_id", "must differ from source_account_id")
	}
	if params.Amount <= 0 {
		v.Add("amount", "must be greater than zero")
	} else if params.Amount > MaxAmount {
		v.Add("amount", "exceeds maximum")
	}
	if !currencyPattern.MatchString(params.Currency) {
		v.Add("currency", "must be ISO 4217 alphabetic code")
	}
	return v.Err()
}
