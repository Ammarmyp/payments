package wallet_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func testRedisURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		if os.Getenv("REQUIRE_REDIS") == "1" || os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_REDIS_URL is required when REQUIRE_DB=1 or REQUIRE_REDIS=1")
		}
		t.Skip("TEST_REDIS_URL not set; skipping Redis idempotency tests")
	}
	return url
}

func testRedisCache(t *testing.T) *wallet.RedisIdempotencyCache {
	t.Helper()
	opt, err := redis.ParseURL(testRedisURL(t))
	if err != nil {
		t.Fatalf("ParseURL: %v", err)
	}
	opt.DialTimeout = 100 * time.Millisecond
	opt.ReadTimeout = 100 * time.Millisecond
	opt.WriteTimeout = 100 * time.Millisecond
	client := redis.NewClient(opt)
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("redis ping: %v", err)
	}
	return wallet.NewRedisIdempotencyCache(client, "wallet:test:idem:")
}

func TestRedisIdempotencyCacheRoundTrip(t *testing.T) {
	cache := testRedisCache(t)
	txID := uuid.New()
	rec := wallet.IdempotencyRecord{
		Scope:               "deposit:" + uuid.New().String(),
		Key:                 "r-" + uuid.New().String(),
		Operation:           "deposit",
		Fingerprint:         "fp",
		Outcome:             "success",
		LedgerTransactionID: &txID,
	}
	ctx := context.Background()
	if err := cache.Put(ctx, rec, time.Minute); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, ok, err := cache.Get(ctx, rec.Scope, rec.Key)
	if err != nil || !ok {
		t.Fatalf("Get: ok=%v err=%v", ok, err)
	}
	if got.Fingerprint != rec.Fingerprint || got.LedgerTransactionID == nil || *got.LedgerTransactionID != txID {
		t.Fatalf("got %#v", got)
	}
}

func TestServiceFallsThroughWhenRedisDown(t *testing.T) {
	_ = testDatabaseURL(t)
	store := testStore(t)
	svc := wallet.NewService(store)
	svc.SetIdempotencyCache(&failingCache{getErr: errors.New("redis down"), putErr: errors.New("redis down")})

	ctx := context.Background()
	owner := uuid.New()
	acct, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
		ID: uuid.New(), OwnerID: &owner, Name: "USD wallet", Currency: "USD",
		NormalBalance: wallet.NormalBalanceCredit, Kind: wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	key := "redis-down-" + uuid.New().String()
	first, err := svc.Deposit(ctx, acct.ID, 15, "USD", key)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := svc.Deposit(ctx, acct.ID, 15, "USD", key)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if !second.Replayed || first.ID != second.ID {
		t.Fatalf("replay via postgres failed: %#v %#v", first, second)
	}
}

func TestServiceIgnoresRedisWriteFailure(t *testing.T) {
	_ = testDatabaseURL(t)
	store := testStore(t)
	mem := wallet.NewMemoryIdempotencyCache()
	svc := wallet.NewService(store)
	svc.SetIdempotencyCache(&failingCache{inner: mem, putErr: errors.New("write failed")})

	ctx := context.Background()
	owner := uuid.New()
	acct, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
		ID: uuid.New(), OwnerID: &owner, Name: "USD wallet", Currency: "USD",
		NormalBalance: wallet.NormalBalanceCredit, Kind: wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	key := "redis-write-" + uuid.New().String()
	first, err := svc.Deposit(ctx, acct.ID, 15, "USD", key)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	// Postgres still has the record despite Redis write failure.
	second, err := svc.Deposit(ctx, acct.ID, 15, "USD", key)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if !second.Replayed || first.ID != second.ID {
		t.Fatalf("expected postgres replay after redis write fail")
	}
}

func TestRedisPhantomHitTrusted(t *testing.T) {
	// F14: Redis holds a success record PostgreSQL does not → trusted hit returns phantom.
	cache := testRedisCache(t)
	store := testStore(t)
	svc := wallet.NewService(store)
	svc.SetIdempotencyCache(cache)

	ctx := context.Background()
	owner := uuid.New()
	acct, err := store.CreateAccount(ctx, wallet.CreateAccountParams{
		ID: uuid.New(), OwnerID: &owner, Name: "USD wallet", Currency: "USD",
		NormalBalance: wallet.NormalBalanceCredit, Kind: wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	phantomTx := uuid.New()
	key := "phantom-" + uuid.New().String()
	fp := wallet.DepositFingerprint(acct.ID, 10, "USD")
	rec := wallet.IdempotencyRecord{
		Scope:               wallet.DepositScope(acct.ID),
		Key:                 key,
		Operation:           "deposit",
		Fingerprint:         fp,
		Outcome:             "success",
		LedgerTransactionID: &phantomTx,
	}
	if err := cache.Put(ctx, rec, time.Minute); err != nil {
		t.Fatalf("Put phantom: %v", err)
	}

	got, err := svc.Deposit(ctx, acct.ID, 10, "USD", key)
	if err != nil {
		t.Fatalf("deposit: %v", err)
	}
	if got.ID != phantomTx || !got.Replayed {
		t.Fatalf("F14: expected phantom replay id=%s replayed=%v got=%#v", phantomTx, got.Replayed, got)
	}
}

type failingCache struct {
	inner    wallet.IdempotencyCache
	getErr   error
	putErr   error
	getDelay time.Duration
}

func (f *failingCache) Get(ctx context.Context, scope, key string) (wallet.IdempotencyRecord, bool, error) {
	if f.getDelay > 0 {
		select {
		case <-time.After(f.getDelay):
		case <-ctx.Done():
			return wallet.IdempotencyRecord{}, false, ctx.Err()
		}
	}
	if f.getErr != nil {
		return wallet.IdempotencyRecord{}, false, f.getErr
	}
	if f.inner == nil {
		return wallet.IdempotencyRecord{}, false, nil
	}
	return f.inner.Get(ctx, scope, key)
}

func (f *failingCache) Put(ctx context.Context, rec wallet.IdempotencyRecord, ttl time.Duration) error {
	if f.putErr != nil {
		return f.putErr
	}
	if f.inner == nil {
		return nil
	}
	return f.inner.Put(ctx, rec, ttl)
}
