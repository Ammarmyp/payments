package wallet_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestStoreLockAccountBlocksSecondSession proves LockAccount takes a real
// row lock: while session A holds FOR NO KEY UPDATE, session B with a short
// lock_timeout fails with 55P03; after A releases, B can lock.
func TestStoreLockAccountBlocksSecondSession(t *testing.T) {
	pool := testPool(t)
	store := wallet.NewStore(pool)
	ctx := context.Background()

	ownerID := uuid.New()
	accountID := uuid.New()
	_, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
		ID:            accountID,
		OwnerID:       &ownerID,
		Name:          "lock target",
		Currency:      "USD",
		NormalBalance: wallet.NormalBalanceCredit,
		Kind:          wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	txA, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("session A begin: %v", err)
	}
	defer txA.Rollback(ctx)

	locked, err := store.LockAccount(ctx, txA, accountID)
	if err != nil {
		t.Fatalf("session A LockAccount: %v", err)
	}
	if locked.ID != accountID {
		t.Fatalf("locked ID = %v, want %v", locked.ID, accountID)
	}

	txB, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("session B begin: %v", err)
	}
	defer txB.Rollback(ctx)

	_, err = txB.Exec(ctx, `SET LOCAL lock_timeout = '100ms'`)
	if err != nil {
		t.Fatalf("session B lock_timeout: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, lockErr := store.LockAccount(ctx, txB, accountID)
		errCh <- lockErr
	}()

	select {
	case err := <-errCh:
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("session B while A holds lock: got %v, want SQLSTATE 55P03", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session B did not return; expected lock_timeout while A holds the row")
	}

	if err := txA.Commit(ctx); err != nil {
		t.Fatalf("session A commit: %v", err)
	}

	// Fresh session after A released: lock must succeed.
	txC, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("session C begin: %v", err)
	}
	defer txC.Rollback(ctx)

	got, err := store.LockAccount(ctx, txC, accountID)
	if err != nil {
		t.Fatalf("LockAccount after release: %v", err)
	}
	if got.ID != accountID {
		t.Fatalf("after release ID = %v, want %v", got.ID, accountID)
	}
}

func TestStoreLockAccountRequiresTransaction(t *testing.T) {
	store := testStore(t)
	_, err := store.LockAccount(context.Background(), nil, uuid.New())
	if err == nil {
		t.Fatal("expected error when tx is nil")
	}
}

func TestStoreLockAccountMissingIsNotFound(t *testing.T) {
	pool := testPool(t)
	store := wallet.NewStore(pool)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	_, err = store.LockAccount(ctx, tx, uuid.New())
	if !errors.Is(err, wallet.ErrAccountNotFound) {
		t.Fatalf("got %v, want ErrAccountNotFound", err)
	}
}

// TestStoreLockAccountsInOrderNoDeadlock runs a short burst of opposite
// argument orders (A,B) and (B,A). Canonical UUID order should yield zero 40P01.
func TestStoreLockAccountsInOrderNoDeadlock(t *testing.T) {
	pool := testPool(t)
	store := wallet.NewStore(pool)
	ctx := context.Background()

	accountA := uuid.New()
	accountB := uuid.New()
	for _, id := range []uuid.UUID{accountA, accountB} {
		owner := uuid.New()
		_, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
			ID:            id,
			OwnerID:       &owner,
			Name:          "pair-" + id.String()[:8],
			Currency:      "USD",
			NormalBalance: wallet.NormalBalanceCredit,
			Kind:          wallet.KindWallet,
		})
		if err != nil {
			t.Fatalf("CreateAccount(%s): %v", id, err)
		}
	}

	const workers = 16
	const rounds = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers*rounds)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				first, second := accountA, accountB
				if (i+r)%2 == 1 {
					first, second = accountB, accountA
				}
				tx, err := pool.Begin(ctx)
				if err != nil {
					errCh <- err
					return
				}
				_, _, err = store.LockAccountsInOrder(ctx, tx, first, second)
				if err != nil {
					_ = tx.Rollback(ctx)
					errCh <- err
					return
				}
				if err := tx.Commit(ctx); err != nil {
					errCh <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
			t.Fatalf("deadlock under canonical lock order: %v", err)
		}
		t.Fatalf("LockAccountsInOrder burst: %v", err)
	}
}
