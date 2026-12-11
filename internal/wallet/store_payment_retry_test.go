package wallet_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/httpx"
	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func testPaymentRetryPolicy() wallet.PaymentRetryPolicy {
	return wallet.PaymentRetryPolicy{
		MaxAttempts: wallet.PaymentMaxAttempts,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 0 },
		Sleep:       func(context.Context, time.Duration) error { return nil },
	}
}

// F8: one retryable abort then success — one Ledger Transaction, one ID, attempt 2 in the log.
func TestStoreCreatePaymentRetriesRetryableAbortThenSucceeds(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, source, settlement, 100)

	restorePolicy := wallet.SetPaymentRetryPolicyFn(func() wallet.PaymentRetryPolicy {
		return testPaymentRetryPolicy()
	})
	defer restorePolicy()

	var attempts int
	restoreHook := wallet.SetCreatePaymentAttemptHook(func(attempt int) error {
		attempts = attempt
		if attempt == 1 {
			return &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
		}
		return nil
	})
	defer restoreHook()

	var logBuf bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prevLog)

	txID := uuid.New()
	reqCtx := httpx.WithRequestID(ctx, "f8-req")
	posted, err := store.CreatePayment(reqCtx, wallet.CreatePaymentParams{
		ID:                   txID,
		SourceAccountID:      source.ID,
		DestinationAccountID: dest.ID,
		Amount:               40,
		Currency:             "USD",
	})
	if err != nil {
		t.Fatalf("CreatePayment: %v", err)
	}
	if posted.ID != txID {
		t.Fatalf("posted.ID = %s, want %s", posted.ID, txID)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}

	srcBal, err := store.GetAccountBalance(ctx, source.ID)
	if err != nil {
		t.Fatalf("source balance: %v", err)
	}
	if srcBal.Balance != 60 {
		t.Fatalf("source balance = %d, want 60", srcBal.Balance)
	}

	logText := logBuf.String()
	if !strings.Contains(logText, "attempt=2") {
		t.Fatalf("log missing attempt=2: %s", logText)
	}
	if !strings.Contains(logText, "sqlstate=40P01") {
		t.Fatalf("log missing sqlstate: %s", logText)
	}
	if !strings.Contains(logText, txID.String()) {
		t.Fatalf("log missing ledger_transaction_id: %s", logText)
	}
	if !strings.Contains(logText, "f8-req") {
		t.Fatalf("log missing request_id: %s", logText)
	}
}

// F9: retryable abort on every attempt — fixed attempts, unavailable, cause preserved.
func TestStoreCreatePaymentRetryExhaustion(t *testing.T) {
	store := testStore(t)
	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, source, settlement, 100)

	restorePolicy := wallet.SetPaymentRetryPolicyFn(func() wallet.PaymentRetryPolicy {
		return testPaymentRetryPolicy()
	})
	defer restorePolicy()

	deadlock := &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
	var attempts int
	restoreHook := wallet.SetCreatePaymentAttemptHook(func(attempt int) error {
		attempts = attempt
		return deadlock
	})
	defer restoreHook()

	txID := uuid.New()
	_, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
		ID:                   txID,
		SourceAccountID:      source.ID,
		DestinationAccountID: dest.ID,
		Amount:               40,
		Currency:             "USD",
	})
	if attempts != wallet.PaymentMaxAttempts {
		t.Fatalf("attempts = %d, want %d", attempts, wallet.PaymentMaxAttempts)
	}
	var app *apperr.Error
	if !errors.As(err, &app) || app.Code != apperr.Unavailable {
		t.Fatalf("got %v, want Unavailable", err)
	}
	if !errors.As(err, &deadlock) {
		t.Fatalf("cause not reachable: %v", err)
	}

	srcBal, errBal := store.GetAccountBalance(context.Background(), source.ID)
	if errBal != nil {
		t.Fatalf("balance: %v", errBal)
	}
	if srcBal.Balance != 100 {
		t.Fatalf("balance = %d, want 100 (nothing persisted)", srcBal.Balance)
	}
}

// F10: non-retryable database error — exactly one attempt.
func TestStoreCreatePaymentNonRetryableSingleAttempt(t *testing.T) {
	store := testStore(t)
	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, source, settlement, 100)

	restorePolicy := wallet.SetPaymentRetryPolicyFn(func() wallet.PaymentRetryPolicy {
		return testPaymentRetryPolicy()
	})
	defer restorePolicy()

	fk := &pgconn.PgError{Code: "23503", Message: "foreign_key_violation"}
	var attempts int
	restoreHook := wallet.SetCreatePaymentAttemptHook(func(attempt int) error {
		attempts = attempt
		return fk
	})
	defer restoreHook()

	_, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
		ID:                   uuid.New(),
		SourceAccountID:      source.ID,
		DestinationAccountID: dest.ID,
		Amount:               40,
		Currency:             "USD",
	})
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if !errors.Is(err, wallet.ErrLedgerInvariant) {
		t.Fatalf("got %v, want ErrLedgerInvariant", err)
	}
}
