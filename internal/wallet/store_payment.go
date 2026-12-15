package wallet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/httpx"
	"github.com/Ammarmyp/payments/internal/platform/postgres"
	"github.com/Ammarmyp/payments/internal/wallet/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// CreatePaymentParams is one Payment; ID must be application-generated.
// When IdempotencyKey is set, the claim runs inside the payment transaction.
type CreatePaymentParams struct {
	ID                     uuid.UUID
	SourceAccountID        uuid.UUID
	DestinationAccountID   uuid.UUID
	Amount                 int64
	Currency               string
	IdempotencyScope       string
	IdempotencyKey         string
	IdempotencyFingerprint string
}

var (
	createPaymentAttemptHook func(attempt int) error
	paymentRetryPolicyFn     = defaultPaymentRetryPolicy
)

// CreatePayment locks, checks balance, and posts in one transaction.
// The bool is true when the result is an idempotent replay.
func (s *Store) CreatePayment(ctx context.Context, params CreatePaymentParams) (LedgerTransaction, bool, error) {
	if err := validateCreatePayment(params); err != nil {
		return LedgerTransaction{}, false, err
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
		return LedgerTransaction{}, false, err
	}

	ctx, cancel := withPaymentDeadline(ctx)
	defer cancel()

	policy := paymentRetryPolicyFn()
	policy.OnAttempt = paymentAttemptLogger(ctx, params.ID, policy.OnAttempt)

	var posted LedgerTransaction
	var replayed bool
	var attempt int
	err := retryPayment(ctx, policy, func(ctx context.Context) error {
		attempt++
		if createPaymentAttemptHook != nil {
			if hookErr := createPaymentAttemptHook(attempt); hookErr != nil {
				return hookErr
			}
		}
		var onceErr error
		posted, replayed, onceErr = s.createPaymentOnce(ctx, params, postParams)
		return onceErr
	})
	if err != nil {
		if errors.Is(err, ErrIdempotencyKeyReused) {
			return LedgerTransaction{}, false, err
		}
		if errors.Is(err, ErrInsufficientFunds) || errors.Is(err, ErrAccountNotFound) {
			return LedgerTransaction{}, false, err
		}
		var valid *apperr.ValidationError
		if errors.As(err, &valid) {
			return LedgerTransaction{}, false, err
		}
		var app *apperr.Error
		if errors.As(err, &app) && app != nil &&
			(app.Code == apperr.Unavailable || app.Code == apperr.OutcomeUnknown) {
			return LedgerTransaction{}, false, err
		}
		if errors.Is(err, postgres.ErrOutcomeUnknown) {
			return LedgerTransaction{}, false, apperr.Wrap(apperr.OutcomeUnknown, "transaction outcome unknown", err)
		}
		return LedgerTransaction{}, false, mapPostError(err)
	}
	return posted, replayed, nil
}

func (s *Store) createPaymentOnce(ctx context.Context, params CreatePaymentParams, postParams PostLedgerTransactionParams) (LedgerTransaction, bool, error) {
	var posted LedgerTransaction
	var replayed bool
	var replayedFunds bool
	var recordedFunds bool
	err := postgres.InTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%s'", lockTimeoutSetting())); err != nil {
			return fmt.Errorf("wallet: set lock_timeout: %w", err)
		}

		q := s.q.WithTx(tx)

		if params.IdempotencyKey != "" {
			claim, err := claimIdempotency(ctx, q, params.IdempotencyScope, params.IdempotencyKey, operationPayment, params.IdempotencyFingerprint)
			if err != nil {
				return err
			}
			if !claim.Won {
				replayed = true
				switch claim.Rec.Outcome {
				case outcomeSuccess:
					if claim.Rec.LedgerTransactionID == nil {
						return fmt.Errorf("wallet: success idempotency record missing ledger transaction")
					}
					posted = LedgerTransaction{ID: *claim.Rec.LedgerTransactionID}
					return nil
				case outcomeInsufficientFunds:
					replayedFunds = true
					return nil
				default:
					return fmt.Errorf("wallet: unexpected payment idempotency outcome %q", claim.Rec.Outcome)
				}
			}
		}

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
			if params.IdempotencyKey != "" {
				if _, err := completeIdempotency(ctx, q, params.IdempotencyScope, params.IdempotencyKey, outcomeInsufficientFunds, nil); err != nil {
					return err
				}
				recordedFunds = true
				return nil
			}
			return ErrInsufficientFunds
		}

		posted, err = postLedgerTransactionTx(ctx, q, postParams)
		if err != nil {
			return err
		}
		if params.IdempotencyKey != "" {
			txID := posted.ID
			_, err = completeIdempotency(ctx, q, params.IdempotencyScope, params.IdempotencyKey, outcomeSuccess, &txID)
			return err
		}
		return nil
	})
	if err != nil {
		return LedgerTransaction{}, false, err
	}
	if replayedFunds {
		return LedgerTransaction{}, true, asReplayed(ErrInsufficientFunds)
	}
	if recordedFunds {
		return LedgerTransaction{}, false, ErrInsufficientFunds
	}
	return posted, replayed, nil
}

func paymentAttemptLogger(ctx context.Context, ledgerTxID uuid.UUID, next func(paymentAttemptEvent)) func(paymentAttemptEvent) {
	return func(e paymentAttemptEvent) {
		attrs := []any{
			"attempt", e.Attempt,
			"class", e.Class.String(),
			"terminal", e.Terminal,
			"ledger_transaction_id", ledgerTxID.String(),
		}
		if rid := httpx.RequestIDFrom(ctx); rid != "" {
			attrs = append(attrs, "request_id", rid)
		}
		if e.SQLSTATE != "" {
			attrs = append(attrs, "sqlstate", e.SQLSTATE)
		}
		if e.Err != nil {
			attrs = append(attrs, "err", e.Err)
		}
		slog.InfoContext(ctx, "wallet payment attempt", attrs...)
		if next != nil {
			next(e)
		}
	}
}

func lockTimeoutSetting() string {
	d := paymentLockTimeout
	if paymentLockTimeoutOverride > 0 {
		d = paymentLockTimeoutOverride
	}
	return d.String()
}

func withPaymentDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		if time.Until(deadline) <= paymentDeadline {
			return context.WithCancel(ctx)
		}
	}
	return context.WithTimeout(ctx, paymentDeadline)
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
