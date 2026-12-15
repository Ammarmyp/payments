package wallet_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
)

func TestValidateIdempotencyKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		key  string
		want error
	}{
		{name: "empty", key: "", want: wallet.ErrIdempotencyKeyMissing},
		{name: "ok", key: "retry-1", want: nil},
		{name: "max length", key: strings.Repeat("a", 255), want: nil},
		{name: "too long", key: strings.Repeat("a", 256), want: wallet.ErrIdempotencyKeyMalformed},
		{name: "space", key: "bad key", want: wallet.ErrIdempotencyKeyMalformed},
		{name: "newline", key: "bad\nkey", want: wallet.ErrIdempotencyKeyMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := wallet.ValidateIdempotencyKey(tc.key)
			if !errors.Is(err, tc.want) {
				t.Fatalf("ValidateIdempotencyKey(%q) = %v, want %v", tc.key, err, tc.want)
			}
		})
	}
}

func TestFingerprintStableAndSensitive(t *testing.T) {
	t.Parallel()
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	a := wallet.DepositFingerprint(id, 100, "USD")
	b := wallet.DepositFingerprint(id, 100, "USD")
	if a != b {
		t.Fatalf("not stable: %q vs %q", a, b)
	}
	if a == wallet.DepositFingerprint(id, 101, "USD") {
		t.Fatal("amount change should change fingerprint")
	}
	if a == wallet.DepositFingerprint(id, 100, "ETB") {
		t.Fatal("currency change should change fingerprint")
	}
	other := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	if a == wallet.DepositFingerprint(other, 100, "USD") {
		t.Fatal("account change should change fingerprint")
	}
	pay := wallet.PaymentFingerprint(id, other, 100, "USD")
	if pay == a {
		t.Fatal("deposit and payment fingerprints must differ")
	}
}

func TestScopesIndependent(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	if wallet.DepositScope(id) == wallet.PaymentScope(id) {
		t.Fatal("deposit and payment scopes must differ")
	}
}

func TestMemoryCacheHitMissMismatch(t *testing.T) {
	t.Parallel()
	cache := wallet.NewMemoryIdempotencyCache()
	txID := uuid.New()
	rec := wallet.IdempotencyRecord{
		Scope:               "deposit:" + uuid.New().String(),
		Key:                 "k1",
		Operation:           "deposit",
		Fingerprint:         "fp1",
		Outcome:             "success",
		LedgerTransactionID: &txID,
	}
	if err := cache.Put(context.Background(), rec, time.Minute); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, ok, err := cache.Get(context.Background(), rec.Scope, rec.Key)
	if err != nil || !ok {
		t.Fatalf("Get hit: ok=%v err=%v", ok, err)
	}
	if got.Fingerprint != rec.Fingerprint || got.LedgerTransactionID == nil || *got.LedgerTransactionID != txID {
		t.Fatalf("got %#v", got)
	}
	_, ok, err = cache.Get(context.Background(), rec.Scope, "missing")
	if err != nil || ok {
		t.Fatalf("Get miss: ok=%v err=%v", ok, err)
	}
}

func TestOutcomeIsFinal(t *testing.T) {
	t.Parallel()
	if !wallet.OutcomeIsFinal("success") || !wallet.OutcomeIsFinal("insufficient_funds") {
		t.Fatal("expected success and insufficient_funds final")
	}
	if wallet.OutcomeIsFinal("unavailable") || wallet.OutcomeIsFinal("") {
		t.Fatal("transient outcomes must not be final")
	}
}
