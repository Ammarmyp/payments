package wallet_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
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

// TestStoreLockAccountRequestOrderDeadlock is F4: two sessions lock Accounts in
// opposite request order (A then B vs B then A). One second lock returns
// SQLSTATE 40P01; the other proceeds. A third connection logs pg_locks while
// both wait (Episode 6 Stage 3 exit evidence).
func TestStoreLockAccountRequestOrderDeadlock(t *testing.T) {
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
			Name:          "f4-" + id.String()[:8],
			Currency:      "USD",
			NormalBalance: wallet.NormalBalanceCredit,
			Kind:          wallet.KindWallet,
		})
		if err != nil {
			t.Fatalf("CreateAccount(%s): %v", id, err)
		}
	}

	tx1, pid1 := beginLockSession(t, pool, ctx)
	defer tx1.Rollback(ctx)
	tx2, pid2 := beginLockSession(t, pool, ctx)
	defer tx2.Rollback(ctx)

	// Stretch deadlock_timeout so a third session can dump pg_locks while both wait.
	for i, tx := range []pgx.Tx{tx1, tx2} {
		if _, err := tx.Exec(ctx, `SET LOCAL deadlock_timeout = '3s'`); err != nil {
			t.Fatalf("session %d deadlock_timeout: %v", i+1, err)
		}
	}

	if _, err := store.LockAccount(ctx, tx1, accountA); err != nil {
		t.Fatalf("session 1 lock A: %v", err)
	}
	if _, err := store.LockAccount(ctx, tx2, accountB); err != nil {
		t.Fatalf("session 2 lock B: %v", err)
	}

	err1Ch := make(chan error, 1)
	go func() {
		_, err := store.LockAccount(ctx, tx1, accountB)
		err1Ch <- err
	}()

	waitUntilLockWaiting(t, pool, ctx, pid1)

	err2Ch := make(chan error, 1)
	go func() {
		_, err := store.LockAccount(ctx, tx2, accountA)
		err2Ch <- err
	}()

	waitUntilLockWaiting(t, pool, ctx, pid2)
	locksDump := capturePgLocks(t, pool, ctx, pid1, pid2)
	t.Logf("F4 pg_locks while both wait (pids %d, %d):\n%s", pid1, pid2, locksDump)
	// Cycle evidence: each backend holds a granted tuple lock and waits on the
	// other's transactionid (ungranted ShareLock) — classic A↔B deadlock shape.
	for _, pid := range []int32{pid1, pid2} {
		ungranted := fmt.Sprintf("pid=%d ", pid)
		if !strings.Contains(locksDump, ungranted) {
			t.Fatalf("expected pid %d in pg_locks dump:\n%s", pid, locksDump)
		}
		if !strings.Contains(locksDump, fmt.Sprintf("pid=%d locktype=transactionid mode=ShareLock granted=false", pid)) {
			t.Fatalf("expected pid %d waiting on peer transactionid; dump:\n%s", pid, locksDump)
		}
		if !strings.Contains(locksDump, fmt.Sprintf("pid=%d locktype=tuple mode=ExclusiveLock granted=true relation=accounts", pid)) {
			t.Fatalf("expected pid %d holding accounts tuple lock; dump:\n%s", pid, locksDump)
		}
	}

	var err1, err2 error
	deadline := time.After(10 * time.Second)
	got1, got2 := false, false
	for !got1 || !got2 {
		select {
		case err1 = <-err1Ch:
			got1 = true
		case err2 = <-err2Ch:
			got2 = true
		case <-deadline:
			t.Fatalf("timed out waiting for deadlock resolution (err1=%v err2=%v got1=%v got2=%v)", err1, err2, got1, got2)
		}
	}

	deadlocks := 0
	for i, err := range []error{err1, err2} {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
			deadlocks++
			t.Logf("session %d aborted with 40P01: %s", i+1, pgErr.Message)
			continue
		}
		if err != nil {
			t.Fatalf("session %d second lock: unexpected error %v", i+1, err)
		}
		t.Logf("session %d second lock acquired after peer abort", i+1)
	}
	if deadlocks != 1 {
		t.Fatalf("40P01 count = %d, want 1 (err1=%v err2=%v)", deadlocks, err1, err2)
	}
}

func beginLockSession(t *testing.T, pool *pgxpool.Pool, ctx context.Context) (pgx.Tx, int32) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	var pid int32
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("pg_backend_pid: %v", err)
	}
	return tx, pid
}

func waitUntilLockWaiting(t *testing.T, pool *pgxpool.Pool, ctx context.Context, pid int32) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var waiting bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_locks WHERE pid = $1 AND NOT granted
			)
		`, pid).Scan(&waiting)
		if err != nil {
			t.Fatalf("poll pg_locks for pid %d: %v", pid, err)
		}
		if waiting {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid %d never showed an ungranted lock", pid)
}

func capturePgLocks(t *testing.T, pool *pgxpool.Pool, ctx context.Context, pids ...int32) string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		SELECT pid, locktype, mode, granted, relation::regclass::text AS relation
		FROM pg_locks
		WHERE pid = ANY($1::int[])
		ORDER BY pid, granted DESC, locktype, mode
	`, pids)
	if err != nil {
		t.Fatalf("pg_locks query: %v", err)
	}
	defer rows.Close()

	var b strings.Builder
	for rows.Next() {
		var (
			pid      int32
			locktype string
			mode     string
			granted  bool
			relation *string
		)
		if err := rows.Scan(&pid, &locktype, &mode, &granted, &relation); err != nil {
			t.Fatalf("pg_locks scan: %v", err)
		}
		rel := "<nil>"
		if relation != nil {
			rel = *relation
		}
		fmt.Fprintf(&b, "pid=%d locktype=%s mode=%s granted=%v relation=%s\n", pid, locktype, mode, granted, rel)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("pg_locks rows: %v", err)
	}
	return b.String()
}
