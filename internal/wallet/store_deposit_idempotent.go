package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ammarmyp/payments/internal/platform/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DepositIdempotentParams posts a deposit under an idempotency claim.
type DepositIdempotentParams struct {
	LedgerTxID    uuid.UUID
	AccountID     uuid.UUID
	SettlementID  uuid.UUID
	Amount        int64
	Currency      string
	Scope         string
	Key           string
	Fingerprint   string
}

// DepositIdempotent claims the key and posts the deposit in one transaction.
// When replayed is true, the LedgerTransaction ID is the original; Entries may be empty.
func (s *Store) DepositIdempotent(ctx context.Context, params DepositIdempotentParams) (LedgerTransaction, IdempotencyRecord, bool, error) {
	var posted LedgerTransaction
	var rec IdempotencyRecord
	var replayed bool

	err := postgres.InTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		claim, err := claimIdempotency(ctx, q, params.Scope, params.Key, operationDeposit, params.Fingerprint)
		if err != nil {
			return err
		}
		if !claim.Won {
			replayed = true
			rec = claim.Rec
			if rec.Outcome == outcomeSuccess && rec.LedgerTransactionID != nil {
				posted = LedgerTransaction{ID: *rec.LedgerTransactionID}
			}
			return nil
		}

		posted, err = postLedgerTransactionTx(ctx, q, PostLedgerTransactionParams{
			ID:          params.LedgerTxID,
			Description: "deposit",
			Entries: []EntryInput{
				{AccountID: params.SettlementID, Direction: EntryDirectionDebit, Amount: params.Amount, Currency: params.Currency},
				{AccountID: params.AccountID, Direction: EntryDirectionCredit, Amount: params.Amount, Currency: params.Currency},
			},
		})
		if err != nil {
			return err
		}
		txID := posted.ID
		rec, err = completeIdempotency(ctx, q, params.Scope, params.Key, outcomeSuccess, &txID)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrIdempotencyKeyReused) {
			return LedgerTransaction{}, IdempotencyRecord{}, false, err
		}
		return LedgerTransaction{}, IdempotencyRecord{}, false, mapPostError(err)
	}
	return posted, rec, replayed, nil
}

// LookupIdempotency returns a committed final record when present.
func (s *Store) LookupIdempotency(ctx context.Context, scope, key string) (IdempotencyRecord, bool, error) {
	return getIdempotency(ctx, s.q, scope, key)
}

func replayDepositResult(rec IdempotencyRecord, amount int64, currency string) (DepositResult, error) {
	switch rec.Outcome {
	case outcomeSuccess:
		if rec.LedgerTransactionID == nil {
			return DepositResult{}, fmt.Errorf("wallet: success idempotency record missing ledger transaction")
		}
		return DepositResult{
			ID:       *rec.LedgerTransactionID,
			Money:    Money{Amount: amount, Currency: currency},
			Replayed: true,
		}, nil
	default:
		return DepositResult{}, fmt.Errorf("wallet: unexpected deposit idempotency outcome %q", rec.Outcome)
	}
}

func replayPaymentResult(rec IdempotencyRecord, amount int64, currency string) (PaymentResult, error) {
	switch rec.Outcome {
	case outcomeSuccess:
		if rec.LedgerTransactionID == nil {
			return PaymentResult{}, fmt.Errorf("wallet: success idempotency record missing ledger transaction")
		}
		return PaymentResult{
			ID:       *rec.LedgerTransactionID,
			Money:    Money{Amount: amount, Currency: currency},
			Replayed: true,
		}, nil
	case outcomeInsufficientFunds:
		return PaymentResult{}, asReplayed(ErrInsufficientFunds)
	default:
		return PaymentResult{}, fmt.Errorf("wallet: unexpected payment idempotency outcome %q", rec.Outcome)
	}
}
