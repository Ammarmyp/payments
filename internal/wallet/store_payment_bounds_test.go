package wallet_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/postgres"
	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestStoreCreatePaymentCancelWhileWaitingForLock(t *testing.T) {
	pool := testPool(t)
	store := wallet.NewStore(pool)
	ctx := context.Background()

	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, source, settlement, 100)

	restoreTimeout := wallet.SetPaymentLockTimeoutOverride(2 * time.Second)
	defer restoreTimeout()

	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("hold begin: %v", err)
	}
	defer hold.Rollback(ctx)

	if _, err := store.LockAccount(ctx, hold, source.ID); err != nil {
		t.Fatalf("hold lock: %v", err)
	}

	baseline := pool.Stat().AcquiredConns()
	payCtx, cancel := context.WithCancel(ctx)
	txID := uuid.New()

	errCh := make(chan error, 1)
	go func() {
		_, _, payErr := store.CreatePayment(payCtx, wallet.CreatePaymentParams{
			ID:                   txID,
			SourceAccountID:      source.ID,
			DestinationAccountID: dest.ID,
			Amount:               40,
			Currency:             "USD",
		})
		errCh <- payErr
	}()

	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case payErr := <-errCh:
		if payErr == nil {
			t.Fatal("expected error after cancel")
		}
		if !errors.Is(payErr, context.Canceled) {
			var app *apperr.Error
			if !errors.As(payErr, &app) || app.Code != apperr.Unavailable {
				t.Fatalf("got %v, want context.Canceled or Unavailable", payErr)
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CreatePayment did not return after cancel")
	}

	srcBal, balErr := store.GetAccountBalance(ctx, source.ID)
	if balErr != nil {
		t.Fatalf("balance: %v", balErr)
	}
	if srcBal.Balance != 100 {
		t.Fatalf("balance = %d, want 100 (nothing persisted)", srcBal.Balance)
	}
	entries, listErr := store.ListEntriesByAccountKeyset(ctx, source.ID, nil, 50)
	if listErr != nil {
		t.Fatalf("list entries: %v", listErr)
	}
	for _, e := range entries {
		if e.TransactionID == txID {
			t.Fatalf("found ledger rows for canceled Payment ID %s", txID)
		}
	}

	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("release hold: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if pool.Stat().AcquiredConns() <= baseline {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("acquired conns = %d, want <= baseline %d", pool.Stat().AcquiredConns(), baseline)
}

func TestStoreCreatePaymentOutcomeUnknown(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, source, settlement, 100)

	restore := postgres.SetBeforeCommitHook(func() error {
		return errors.New("conn dead at commit")
	})
	defer restore()

	txID := uuid.New()
	_, _, err := store.CreatePayment(ctx, wallet.CreatePaymentParams{
		ID:                   txID,
		SourceAccountID:      source.ID,
		DestinationAccountID: dest.ID,
		Amount:               40,
		Currency:             "USD",
	})
	var app *apperr.Error
	if !errors.As(err, &app) || app.Code != apperr.OutcomeUnknown {
		t.Fatalf("got %v, want OutcomeUnknown", err)
	}
	if !errors.Is(err, postgres.ErrOutcomeUnknown) {
		t.Fatalf("got %v, want ErrOutcomeUnknown in chain", err)
	}

	srcBal, balErr := store.GetAccountBalance(ctx, source.ID)
	if balErr != nil {
		t.Fatalf("balance: %v", balErr)
	}
	if srcBal.Balance != 100 {
		t.Fatalf("balance = %d, want 100 (rolled back after simulated commit failure)", srcBal.Balance)
	}

	entries, listErr := store.ListEntriesByAccountKeyset(ctx, source.ID, nil, 50)
	if listErr != nil {
		t.Fatalf("list entries: %v", listErr)
	}
	for _, e := range entries {
		if e.TransactionID == txID {
			t.Fatalf("found ledger rows for outcome-unknown ID %s", txID)
		}
	}
}

func TestStoreCreatePaymentHotAccountLockPileUp(t *testing.T) {
	url := testDatabaseURL(t)
	cfg := postgres.DefaultConfig(url)
	cfg.MaxConns = 4
	cfg.MinConns = 1

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := postgres.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)

	store := wallet.NewStore(pool)
	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	other := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, source, settlement, 1000)
	depositTo(t, store, other, settlement, 50)

	restoreTimeout := wallet.SetPaymentLockTimeoutOverride(150 * time.Millisecond)
	defer restoreTimeout()

	hold, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("hold begin: %v", err)
	}
	defer hold.Rollback(context.Background())
	if _, err := store.LockAccount(context.Background(), hold, source.ID); err != nil {
		t.Fatalf("hold lock: %v", err)
	}

	workers := int(cfg.MaxConns) + 4
	var wg sync.WaitGroup
	errs := make([]error, workers)
	start := time.Now()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, errs[i] = store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
				ID:                   uuid.New(),
				SourceAccountID:      source.ID,
				DestinationAccountID: dest.ID,
				Amount:               1,
				Currency:             "USD",
			})
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(start)

	if elapsed > 3*time.Second {
		t.Fatalf("elapsed %v, want bounded well under payment deadline", elapsed)
	}
	for i, payErr := range errs {
		if payErr == nil {
			t.Fatalf("worker %d: unexpected success while lock held", i)
		}
		var app *apperr.Error
		if !errors.As(payErr, &app) || app.Code != apperr.Unavailable {
			t.Fatalf("worker %d: got %v, want Unavailable", i, payErr)
		}
	}

	bal, balErr := store.GetAccountBalance(context.Background(), other.ID)
	if balErr != nil {
		t.Fatalf("other balance while hot lock held: %v", balErr)
	}
	if bal.Balance != 50 {
		t.Fatalf("other balance = %d, want 50", bal.Balance)
	}

	gate := wallet.NewReadyGate()
	gate.SetReady(true)
	health := wallet.NewHealthHandler(poolPinger{pool}, gate)
	mux := http.NewServeMux()
	health.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz status = %d, want 200\nbody=%s", rec.Code, rec.Body.String())
	}

	if err := hold.Rollback(context.Background()); err != nil {
		t.Fatalf("release hold: %v", err)
	}
}

type poolPinger struct {
	pool *pgxpool.Pool
}

func (p poolPinger) Ping(ctx context.Context) error {
	return p.pool.Ping(ctx)
}
