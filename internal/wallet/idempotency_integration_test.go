package wallet_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/postgres"
	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDepositIdempotentReplaySameKey(t *testing.T) {
	h := newAPIHandler(t)
	created := createWallet(t, h, uuid.New().String(), "USD")
	body := map[string]any{"amount": 50, "currency": "USD"}
	headers := map[string]string{"Idempotency-Key": "dep-" + uuid.New().String()}

	first := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", body, headers)
	if first.Code != http.StatusCreated {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	second := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", body, headers)
	if second.Code != http.StatusCreated {
		t.Fatalf("second status=%d body=%s", second.Code, second.Body.String())
	}
	if second.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("expected Idempotent-Replayed on replay, got %q", second.Header().Get("Idempotent-Replayed"))
	}
	if first.Header().Get("Idempotent-Replayed") != "" {
		t.Fatal("original must not be marked replayed")
	}

	var a, b struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(first.Body.Bytes(), &a)
	_ = json.Unmarshal(second.Body.Bytes(), &b)
	if a.ID == "" || a.ID != b.ID {
		t.Fatalf("ledger ids = %q, %q; want same", a.ID, b.ID)
	}

	bal := apiRequest(t, h, http.MethodGet, "/v1/wallets/"+created.ID+"/balance", nil)
	var money struct {
		Amount int64 `json:"amount"`
	}
	_ = json.Unmarshal(bal.Body.Bytes(), &money)
	if money.Amount != 50 {
		t.Fatalf("balance=%d, want 50 (deposited once)", money.Amount)
	}
}

func TestDepositIdempotentReuseDifferentAmount(t *testing.T) {
	h := newAPIHandler(t)
	created := createWallet(t, h, uuid.New().String(), "USD")
	key := "reuse-" + uuid.New().String()
	headers := map[string]string{"Idempotency-Key": key}

	first := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", map[string]any{
		"amount": 50, "currency": "USD",
	}, headers)
	if first.Code != http.StatusCreated {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	second := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", map[string]any{
		"amount": 99, "currency": "USD",
	}, headers)
	assertAPIError(t, second, http.StatusUnprocessableEntity, "idempotency_key_reused", "")

	bal := apiRequest(t, h, http.MethodGet, "/v1/wallets/"+created.ID+"/balance", nil)
	var money struct {
		Amount int64 `json:"amount"`
	}
	_ = json.Unmarshal(bal.Body.Bytes(), &money)
	if money.Amount != 50 {
		t.Fatalf("balance=%d, want 50", money.Amount)
	}
}

func TestDepositIdempotentSameKeyDifferentAccounts(t *testing.T) {
	h := newAPIHandler(t)
	a := createWallet(t, h, uuid.New().String(), "USD")
	b := createWallet(t, h, uuid.New().String(), "USD")
	key := "shared-" + uuid.New().String()
	headers := map[string]string{"Idempotency-Key": key}
	body := map[string]any{"amount": 25, "currency": "USD"}

	ra := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+a.ID+"/deposits", body, headers)
	rb := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+b.ID+"/deposits", body, headers)
	if ra.Code != http.StatusCreated || rb.Code != http.StatusCreated {
		t.Fatalf("statuses %d %d", ra.Code, rb.Code)
	}
	var ia, ib struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(ra.Body.Bytes(), &ia)
	_ = json.Unmarshal(rb.Body.Bytes(), &ib)
	if ia.ID == ib.ID {
		t.Fatal("different scopes must produce independent ledger transactions")
	}
}

func TestDepositMissingIdempotencyKey(t *testing.T) {
	h := newAPIHandler(t)
	created := createWallet(t, h, uuid.New().String(), "USD")
	rec := apiRequest(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", map[string]any{
		"amount": 10, "currency": "USD",
	})
	assertAPIError(t, rec, http.StatusBadRequest, "invalid_argument", "")
}

func TestDepositMalformedIdempotencyKey(t *testing.T) {
	h := newAPIHandler(t)
	created := createWallet(t, h, uuid.New().String(), "USD")
	rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", map[string]any{
		"amount": 10, "currency": "USD",
	}, map[string]string{"Idempotency-Key": "bad key"})
	assertAPIError(t, rec, http.StatusBadRequest, "invalid_argument", "")
}

func TestTransferMissingIdempotencyKey(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	rec := apiRequest(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                10,
		"currency":              "USD",
	})
	assertAPIError(t, rec, http.StatusBadRequest, "invalid_argument", "")
}

func TestDepositConcurrentSameKey(t *testing.T) {
	h := newAPIHandler(t)
	created := createWallet(t, h, uuid.New().String(), "USD")
	key := "conc-" + uuid.New().String()
	body := map[string]any{"amount": 70, "currency": "USD"}
	const n = 16

	var wg sync.WaitGroup
	ids := make([]string, n)
	codes := make([]int, n)
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			rec := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", body, map[string]string{
				"Idempotency-Key": key,
			})
			codes[i] = rec.Code
			var body struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			ids[i] = body.ID
		}(i)
	}
	wg.Wait()

	var firstID string
	for i := 0; i < n; i++ {
		if codes[i] != http.StatusCreated {
			t.Fatalf("goroutine %d status=%d", i, codes[i])
		}
		if ids[i] == "" {
			t.Fatalf("goroutine %d empty id", i)
		}
		if firstID == "" {
			firstID = ids[i]
		} else if ids[i] != firstID {
			t.Fatalf("distinct ledger ids under one key: %q vs %q", firstID, ids[i])
		}
	}

	bal := apiRequest(t, h, http.MethodGet, "/v1/wallets/"+created.ID+"/balance", nil)
	var money struct {
		Amount int64 `json:"amount"`
	}
	_ = json.Unmarshal(bal.Body.Bytes(), &money)
	if money.Amount != 70 {
		t.Fatalf("balance=%d, want 70", money.Amount)
	}
}

func TestPaymentIdempotentInsufficientFundsRecorded(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 10, "USD")
	key := "funds-" + uuid.New().String()
	headers := map[string]string{"Idempotency-Key": key}
	body := map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                50,
		"currency":              "USD",
	}

	first := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", body, headers)
	assertAPIError(t, first, http.StatusUnprocessableEntity, "insufficient_funds", "")

	deposit(t, h, src.ID, 100, "USD")
	second := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", body, headers)
	assertAPIError(t, second, http.StatusUnprocessableEntity, "insufficient_funds", "")
	if second.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("expected replayed insufficient_funds, header=%q", second.Header().Get("Idempotent-Replayed"))
	}
}

func TestPaymentIdempotentReplay(t *testing.T) {
	h := newAPIHandler(t)
	src := createWallet(t, h, uuid.New().String(), "USD")
	dst := createWallet(t, h, uuid.New().String(), "USD")
	deposit(t, h, src.ID, 100, "USD")
	key := "pay-" + uuid.New().String()
	headers := map[string]string{"Idempotency-Key": key}
	body := map[string]any{
		"destination_wallet_id": dst.ID,
		"amount":                30,
		"currency":              "USD",
	}

	first := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", body, headers)
	second := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+src.ID+"/transfers", body, headers)
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("statuses %d %d bodies %s %s", first.Code, second.Code, first.Body.String(), second.Body.String())
	}
	if second.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatal("expected replay header")
	}
	var a, b struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(first.Body.Bytes(), &a)
	_ = json.Unmarshal(second.Body.Bytes(), &b)
	if a.ID != b.ID {
		t.Fatalf("ids %q %q", a.ID, b.ID)
	}
	assertBalance(t, h, src.ID, 70, "USD")
	assertBalance(t, h, dst.ID, 30, "USD")
}

func TestIdempotencyPurgeExpired(t *testing.T) {
	store := testStore(t)
	pool := testPool(t)
	ctx := context.Background()

	scope := "deposit:" + uuid.New().String()
	key := "purge-" + uuid.New().String()
	_, err := pool.Exec(ctx, `
		INSERT INTO idempotency_keys (scope, key, operation, fingerprint, outcome, retained_until)
		VALUES ($1, $2, 'deposit', 'fp', 'insufficient_funds', now() - interval '1 hour')
	`, scope, key)
	if err != nil {
		t.Fatalf("insert expired: %v", err)
	}

	n, err := store.PurgeExpiredIdempotencyKeys(ctx, 100)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n < 1 {
		t.Fatalf("deleted=%d, want at least 1", n)
	}

	_, ok, err := store.LookupIdempotency(ctx, scope, key)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if ok {
		t.Fatal("expired key still present")
	}
}

func TestDepositAfterPurgeRunsAgain(t *testing.T) {
	h := newAPIHandler(t)
	store := testStore(t)
	pool := testPool(t)
	created := createWallet(t, h, uuid.New().String(), "USD")
	key := "f10-" + uuid.New().String()
	headers := map[string]string{"Idempotency-Key": key}
	body := map[string]any{"amount": 12, "currency": "USD"}

	first := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", body, headers)
	if first.Code != http.StatusCreated {
		t.Fatalf("first: %d %s", first.Code, first.Body.String())
	}

	scope := wallet.DepositScope(uuid.MustParse(created.ID))
	_, err := pool.Exec(t.Context(), `
		UPDATE idempotency_keys SET retained_until = now() - interval '1 minute'
		WHERE scope = $1 AND key = $2
	`, scope, key)
	if err != nil {
		t.Fatalf("expire: %v", err)
	}
	if _, err := store.PurgeExpiredIdempotencyKeys(t.Context(), 10); err != nil {
		t.Fatalf("purge: %v", err)
	}

	second := apiRequestHeaders(t, h, http.MethodPost, "/v1/wallets/"+created.ID+"/deposits", body, headers)
	if second.Code != http.StatusCreated {
		t.Fatalf("second after purge: %d %s", second.Code, second.Body.String())
	}
	if second.Header().Get("Idempotent-Replayed") != "" {
		t.Fatal("after purge the operation must run again, not replay")
	}
	var a, b struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(first.Body.Bytes(), &a)
	_ = json.Unmarshal(second.Body.Bytes(), &b)
	if a.ID == "" || a.ID == b.ID {
		t.Fatalf("expected new ledger transaction after purge, got %q %q", a.ID, b.ID)
	}
}

func TestPaymentOutcomeUnknownThenRetrySameKey(t *testing.T) {
	store := testStore(t)
	svc := wallet.NewService(store)
	ctx := context.Background()
	owner := uuid.New()
	src, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
		ID: uuid.New(), OwnerID: &owner, Name: "USD wallet", Currency: "USD",
		NormalBalance: wallet.NormalBalanceCredit, Kind: wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("src: %v", err)
	}
	dstOwner := uuid.New()
	dst, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
		ID: uuid.New(), OwnerID: &dstOwner, Name: "USD wallet", Currency: "USD",
		NormalBalance: wallet.NormalBalanceCredit, Kind: wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("dst: %v", err)
	}
	if _, err := svc.Deposit(ctx, src.ID, 100, "USD", "seed-"+uuid.New().String()); err != nil {
		t.Fatalf("seed: %v", err)
	}

	restore := postgres.SetBeforeCommitHook(func() error {
		return errors.New("conn dead at commit")
	})
	key := "f6-" + uuid.New().String()
	_, err = svc.Payment(ctx, src.ID, dst.ID, 40, "USD", key)
	restore()
	var app *apperr.Error
	if !errors.As(err, &app) || app.Code != apperr.OutcomeUnknown {
		t.Fatalf("first payment: got %v, want OutcomeUnknown", err)
	}

	result, err := svc.Payment(ctx, src.ID, dst.ID, 40, "USD", key)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if result.Replayed {
		t.Fatal("after rolled-back unknown outcome, retry should execute, not replay")
	}
	bal, err := store.GetAccountBalance(ctx, src.ID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if bal.Balance != 60 {
		t.Fatalf("balance=%d, want 60 (exactly one payment)", bal.Balance)
	}

	again, err := svc.Payment(ctx, src.ID, dst.ID, 40, "USD", key)
	if err != nil {
		t.Fatalf("second retry: %v", err)
	}
	if !again.Replayed || again.ID != result.ID {
		t.Fatalf("expected replay of successful retry, got %#v vs %#v", again, result)
	}
}

func TestServiceDepositIdempotentReplay(t *testing.T) {
	store := testStore(t)
	svc := wallet.NewService(store)
	ctx := context.Background()
	owner := uuid.New()
	acct, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
		ID: uuid.New(), OwnerID: &owner, Name: "USD wallet", Currency: "USD",
		NormalBalance: wallet.NormalBalanceCredit, Kind: wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	key := "svc-" + uuid.New().String()
	first, err := svc.Deposit(ctx, acct.ID, 40, "USD", key)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := svc.Deposit(ctx, acct.ID, 40, "USD", key)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if !second.Replayed || first.ID != second.ID {
		t.Fatalf("replay=%v ids %s %s", second.Replayed, first.ID, second.ID)
	}
}

func TestPaymentIdempotentWithDeadlockRetry(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	owner := uuid.New()
	src, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
		ID: uuid.New(), OwnerID: &owner, Name: "USD wallet", Currency: "USD",
		NormalBalance: wallet.NormalBalanceCredit, Kind: wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("src: %v", err)
	}
	dstOwner := uuid.New()
	dst, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
		ID: uuid.New(), OwnerID: &dstOwner, Name: "USD wallet", Currency: "USD",
		NormalBalance: wallet.NormalBalanceCredit, Kind: wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("dst: %v", err)
	}
	svc := wallet.NewService(store)
	if _, err := svc.Deposit(ctx, src.ID, 200, "USD", "seed-"+uuid.New().String()); err != nil {
		t.Fatalf("seed: %v", err)
	}

	attempts := 0
	restore := wallet.SetCreatePaymentAttemptHook(func(attempt int) error {
		attempts = attempt
		if attempt == 1 {
			return &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
		}
		return nil
	})
	defer restore()
	restorePolicy := wallet.SetPaymentRetryPolicyFn(func() wallet.PaymentRetryPolicy {
		return testPaymentRetryPolicy()
	})
	defer restorePolicy()

	key := "dl-" + uuid.New().String()
	result, err := svc.Payment(ctx, src.ID, dst.ID, 25, "USD", key)
	if err != nil {
		t.Fatalf("payment: %v", err)
	}
	if attempts < 2 {
		t.Fatalf("attempts=%d, want retry", attempts)
	}
	again, err := svc.Payment(ctx, src.ID, dst.ID, 25, "USD", key)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !again.Replayed || again.ID != result.ID {
		t.Fatalf("replay=%v ids %s %s", again.Replayed, result.ID, again.ID)
	}
}
