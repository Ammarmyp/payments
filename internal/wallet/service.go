package wallet

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/httpx"
	"github.com/google/uuid"
)

// SettlementAccount is the System Account name that funds deposits for a Currency.
const SettlementAccount = "settlement"

// MaxAmount is the largest single Deposit or Payment in minor units (typo ceiling).
const MaxAmount int64 = 100_000_000

// DefaultPageSize is the Entries page size when limit is omitted.
const DefaultPageSize = 20

// MaxPageSize is the largest Entries page size a client may request.
const MaxPageSize = 100

// ErrWalletNotFound means the requested owned Account does not exist (or is not visible).
var ErrWalletNotFound = fmt.Errorf("wallet: %w", apperr.ErrNotFound)

// Money is an API-facing Amount in minor units with its Currency.
type Money struct {
	Amount   int64
	Currency string
}

// PaymentCreator is the deep Payment operation (ADR-0003).
type PaymentCreator interface {
	CreatePayment(ctx context.Context, params CreatePaymentParams) (LedgerTransaction, bool, error)
}

// Service applies Wallet product rules on top of Store.
type Service struct {
	store    *Store
	payments PaymentCreator
	cache    IdempotencyCache
}

// NewService returns a Service backed by store.
func NewService(store *Store) *Service {
	return &Service{store: store, payments: store}
}

// SetIdempotencyCache sets the optional fast path. Nil disables it.
func (s *Service) SetIdempotencyCache(cache IdempotencyCache) {
	s.cache = cache
}

// CreateWallet opens an owned Account for ownerID in currency.
func (s *Service) CreateWallet(ctx context.Context, ownerID, currency string) (Account, error) {
	var v apperr.ValidationError
	parsedOwner, err := uuid.Parse(ownerID)
	if err != nil {
		v.Add("owner_id", "must be a UUID")
	}
	if !currencyPattern.MatchString(currency) {
		v.Add("currency", "must be ISO 4217 alphabetic code")
	}
	if err := v.Err(); err != nil {
		return Account{}, err
	}

	if _, err := s.store.SystemAccount(ctx, SettlementAccount, currency); err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			v.Add("currency", "unsupported currency")
			return Account{}, v.Err()
		}
		return Account{}, fmt.Errorf("wallet: lookup settlement: %w", err)
	}

	account, err := s.store.CreateAccount(ctx, CreateAccountParams{
		ID:            uuid.New(),
		OwnerID:       &parsedOwner,
		Name:          currency + " wallet",
		Currency:      currency,
		NormalBalance: NormalBalanceCredit,
		Kind:          KindWallet,
	})
	if err != nil {
		if errors.Is(err, ErrAccountExists) {
			return Account{}, err
		}
		return Account{}, fmt.Errorf("wallet: create wallet: %w", err)
	}
	return account, nil
}

// Wallet returns an owned Account by id.
func (s *Service) Wallet(ctx context.Context, id uuid.UUID) (Account, error) {
	account, err := s.ownedAccount(ctx, id)
	if err != nil {
		return Account{}, err
	}
	return account, nil
}

// Balance returns the Account Balance for an owned Account.
func (s *Service) Balance(ctx context.Context, id uuid.UUID) (Money, error) {
	if _, err := s.ownedAccount(ctx, id); err != nil {
		return Money{}, err
	}
	bal, err := s.store.GetAccountBalance(ctx, id)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return Money{}, ErrWalletNotFound
		}
		return Money{}, fmt.Errorf("wallet: balance: %w", err)
	}
	return Money{Amount: bal.Balance, Currency: bal.Currency}, nil
}

// DepositResult is a posted deposit: Ledger Transaction id and deposited Money.
type DepositResult struct {
	ID       uuid.UUID
	Money    Money
	Replayed bool
}

// PaymentResult is a posted Payment: Ledger Transaction id and moved Money.
type PaymentResult struct {
	ID       uuid.UUID
	Money    Money
	Replayed bool
}

// Payment moves Amount from sourceAccountID to destinationAccountID.
func (s *Service) Payment(ctx context.Context, sourceAccountID, destinationAccountID uuid.UUID, amount int64, currency, idemKey string) (PaymentResult, error) {
	ctx, cancel := withPaymentDeadline(ctx)
	defer cancel()

	if err := ValidateIdempotencyKey(idemKey); err != nil {
		return PaymentResult{}, err
	}
	if _, err := s.ownedAccount(ctx, sourceAccountID); err != nil {
		return PaymentResult{}, err
	}

	scope := PaymentScope(sourceAccountID)
	fp := PaymentFingerprint(sourceAccountID, destinationAccountID, amount, currency)
	if rec, ok := s.cacheGet(ctx, scope, idemKey, fp); ok {
		result, err := replayPaymentResult(rec, amount, currency)
		if err != nil {
			return PaymentResult{}, err
		}
		return result, nil
	}

	txID := uuid.New()
	posted, replayed, err := s.payments.CreatePayment(ctx, CreatePaymentParams{
		ID:                     txID,
		SourceAccountID:        sourceAccountID,
		DestinationAccountID:   destinationAccountID,
		Amount:                 amount,
		Currency:               currency,
		IdempotencyScope:       scope,
		IdempotencyKey:         idemKey,
		IdempotencyFingerprint: fp,
	})
	if err != nil {
		if errors.Is(err, ErrIdempotencyKeyReused) {
			return PaymentResult{}, err
		}
		if errors.Is(err, ErrAccountNotFound) {
			return PaymentResult{}, ErrWalletNotFound
		}
		if errors.Is(err, ErrInsufficientFunds) {
			if IsReplayed(err) {
				return PaymentResult{}, err
			}
			s.cachePut(ctx, IdempotencyRecord{
				Scope:       scope,
				Key:         idemKey,
				Operation:   operationPayment,
				Fingerprint: fp,
				Outcome:     outcomeInsufficientFunds,
			})
			return PaymentResult{}, err
		}
		var valid *apperr.ValidationError
		if errors.As(err, &valid) {
			return PaymentResult{}, mapPaymentValidationFields(valid)
		}
		var app *apperr.Error
		if errors.As(err, &app) && app != nil {
			return PaymentResult{}, err
		}
		return PaymentResult{}, fmt.Errorf("wallet: payment: %w", err)
	}
	rec := IdempotencyRecord{
		Scope:               scope,
		Key:                 idemKey,
		Operation:           operationPayment,
		Fingerprint:         fp,
		Outcome:             outcomeSuccess,
		LedgerTransactionID: &posted.ID,
	}
	if !replayed {
		s.cachePut(ctx, rec)
	}
	return PaymentResult{
		ID:       posted.ID,
		Money:    Money{Amount: amount, Currency: currency},
		Replayed: replayed,
	}, nil
}

func mapPaymentValidationFields(v *apperr.ValidationError) error {
	if v == nil || len(v.Fields) == 0 {
		return v
	}
	var out apperr.ValidationError
	for field, problem := range v.Fields {
		switch field {
		case "destination_account_id":
			out.Add("destination_wallet_id", problem)
		case "source_account_id":
			out.Add("id", problem)
		default:
			out.Add(field, problem)
		}
	}
	return out.Err()
}

// Deposit adds external funds to an owned Account via Settlement.
func (s *Service) Deposit(ctx context.Context, id uuid.UUID, amount int64, currency, idemKey string) (DepositResult, error) {
	if err := ValidateIdempotencyKey(idemKey); err != nil {
		return DepositResult{}, err
	}
	account, err := s.ownedAccount(ctx, id)
	if err != nil {
		return DepositResult{}, err
	}

	var v apperr.ValidationError
	if amount <= 0 {
		v.Add("amount", "must be greater than zero")
	} else if amount > MaxAmount {
		v.Add("amount", "exceeds maximum")
	}
	if currency != account.Currency {
		v.Add("currency", "must match wallet currency")
	}
	if err := v.Err(); err != nil {
		return DepositResult{}, err
	}

	scope := DepositScope(account.ID)
	fp := DepositFingerprint(account.ID, amount, currency)
	if rec, ok := s.cacheGet(ctx, scope, idemKey, fp); ok {
		return replayDepositResult(rec, amount, account.Currency)
	}

	settlement, err := s.store.SystemAccount(ctx, SettlementAccount, account.Currency)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return DepositResult{}, fmt.Errorf("wallet: settlement missing for %s", account.Currency)
		}
		return DepositResult{}, fmt.Errorf("wallet: lookup settlement: %w", err)
	}

	txID := uuid.New()
	posted, rec, replayed, err := s.store.DepositIdempotent(ctx, DepositIdempotentParams{
		LedgerTxID:   txID,
		AccountID:    account.ID,
		SettlementID: settlement.ID,
		Amount:       amount,
		Currency:     account.Currency,
		Scope:        scope,
		Key:          idemKey,
		Fingerprint:  fp,
	})
	if err != nil {
		return DepositResult{}, err
	}
	if replayed {
		return replayDepositResult(rec, amount, account.Currency)
	}
	s.cachePut(ctx, rec)
	return DepositResult{
		ID:       posted.ID,
		Money:    Money{Amount: amount, Currency: account.Currency},
		Replayed: false,
	}, nil
}

func (s *Service) cacheGet(ctx context.Context, scope, key, fingerprint string) (IdempotencyRecord, bool) {
	if s.cache == nil {
		return IdempotencyRecord{}, false
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), redisCacheTimeout)
	defer cancel()
	rec, ok, err := s.cache.Get(cctx, scope, key)
	rid := httpx.RequestIDFrom(ctx)
	if err != nil {
		slog.InfoContext(ctx, "idempotency fast path miss", "reason", "error", "request_id", rid)
		return IdempotencyRecord{}, false
	}
	if !ok {
		slog.InfoContext(ctx, "idempotency fast path miss", "reason", "absent", "request_id", rid)
		return IdempotencyRecord{}, false
	}
	if rec.Fingerprint != fingerprint {
		slog.InfoContext(ctx, "idempotency fast path miss", "reason", "fingerprint_mismatch", "request_id", rid)
		return IdempotencyRecord{}, false
	}
	if rec.Outcome == "" {
		return IdempotencyRecord{}, false
	}
	slog.InfoContext(ctx, "idempotency fast path hit", "request_id", rid, "outcome", rec.Outcome)
	return rec, true
}

func (s *Service) cachePut(ctx context.Context, rec IdempotencyRecord) {
	if s.cache == nil || rec.Outcome == "" {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), redisCacheTimeout)
	defer cancel()
	_ = s.cache.Put(cctx, rec, idempotencyRetention)
}

// EntriesPage is one page of owned-Account Entries with an optional next cursor.
type EntriesPage struct {
	Entries    []Entry
	NextCursor string
}

// Entries lists Entries for an owned Account newest-first with keyset paging.
// limit 0 means DefaultPageSize; values outside 1..MaxPageSize are rejected.
func (s *Service) Entries(ctx context.Context, id uuid.UUID, limit int, cursor string) (EntriesPage, error) {
	if _, err := s.ownedAccount(ctx, id); err != nil {
		return EntriesPage{}, err
	}

	if limit == 0 {
		limit = DefaultPageSize
	}
	var v apperr.ValidationError
	if limit < 1 || limit > MaxPageSize {
		v.Add("limit", "out of range")
	}
	var beforeID *int64
	if cursor != "" {
		decoded, err := decodeEntryCursor(cursor)
		if err != nil {
			v.Add("cursor", "invalid cursor")
		} else {
			beforeID = &decoded
		}
	}
	if err := v.Err(); err != nil {
		return EntriesPage{}, err
	}

	rows, err := s.store.ListEntriesByAccountKeyset(ctx, id, beforeID, int32(limit+1))
	if err != nil {
		return EntriesPage{}, fmt.Errorf("wallet: list entries: %w", err)
	}

	nextCursor := ""
	if len(rows) > limit {
		nextCursor = encodeEntryCursor(rows[limit-1].ID)
		rows = rows[:limit]
	}
	if rows == nil {
		rows = []Entry{}
	}
	return EntriesPage{Entries: rows, NextCursor: nextCursor}, nil
}

func encodeEntryCursor(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

func decodeEntryCursor(cursor string) (int64, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, err
	}
	id, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid entry id")
	}
	return id, nil
}

func (s *Service) ownedAccount(ctx context.Context, id uuid.UUID) (Account, error) {
	account, err := s.store.GetAccount(ctx, id)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return Account{}, ErrWalletNotFound
		}
		return Account{}, fmt.Errorf("wallet: get wallet: %w", err)
	}
	if account.Kind == KindSystem {
		return Account{}, ErrWalletNotFound
	}
	return account, nil
}
