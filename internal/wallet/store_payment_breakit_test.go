package wallet_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

type breakitStats struct {
	workers      int
	operations   int
	succeeded    int64
	insufficient int64
	unavailable  int64
	unknown      int64
	deadlocks    int64
	totalBefore  int64
	totalAfter   int64
	anyNegative  bool
}

func (s breakitStats) log(t *testing.T, name string) {
	t.Helper()
	t.Logf("evidence[%s]: workers=%d ops=%d succeeded=%d insufficient=%d unavailable=%d unknown=%d deadlocks_40P01=%d total_before=%d total_after=%d any_negative=%v",
		name, s.workers, s.operations, s.succeeded, s.insufficient, s.unavailable, s.unknown, s.deadlocks, s.totalBefore, s.totalAfter, s.anyNegative)
}

func sumBalances(t *testing.T, store *wallet.Store, ids ...uuid.UUID) int64 {
	t.Helper()
	var sum int64
	for _, id := range ids {
		bal, err := store.GetAccountBalance(context.Background(), id)
		if err != nil {
			t.Fatalf("balance %s: %v", id, err)
		}
		if bal.Balance < 0 {
			t.Fatalf("negative balance on %s: %d", id, bal.Balance)
		}
		sum += bal.Balance
	}
	return sum
}

func classifyPaymentErr(err error, stats *breakitStats) {
	if err == nil {
		atomic.AddInt64(&stats.succeeded, 1)
		return
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
		atomic.AddInt64(&stats.deadlocks, 1)
	}
	var rule *apperr.RuleError
	if errors.As(err, &rule) && rule.Code == "insufficient_funds" {
		atomic.AddInt64(&stats.insufficient, 1)
		return
	}
	var app *apperr.Error
	if errors.As(err, &app) {
		switch app.Code {
		case apperr.Unavailable:
			atomic.AddInt64(&stats.unavailable, 1)
			return
		case apperr.OutcomeUnknown:
			atomic.AddInt64(&stats.unknown, 1)
			return
		}
	}
}

func TestBreakItOverspend(t *testing.T) {
	store := testStore(t)
	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	const start int64 = 20
	depositTo(t, store, source, settlement, start)

	stats := breakitStats{workers: 40, operations: 40, totalBefore: start}
	var startGate sync.WaitGroup
	startGate.Add(1)
	var wg sync.WaitGroup
	for i := 0; i < stats.operations; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			startGate.Wait()
			_, _, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
				ID:                   uuid.New(),
				SourceAccountID:      source.ID,
				DestinationAccountID: dest.ID,
				Amount:               1,
				Currency:             "USD",
			})
			classifyPaymentErr(err, &stats)
		}()
	}
	startGate.Done()
	wg.Wait()

	stats.totalAfter = sumBalances(t, store, source.ID, dest.ID)
	srcBal, _ := store.GetAccountBalance(context.Background(), source.ID)
	stats.anyNegative = srcBal.Balance < 0
	stats.log(t, "Overspend")

	if stats.succeeded != start {
		t.Fatalf("succeeded = %d, want %d", stats.succeeded, start)
	}
	if stats.insufficient != int64(stats.operations)-start {
		t.Fatalf("insufficient = %d, want %d", stats.insufficient, int64(stats.operations)-start)
	}
	if stats.totalAfter != stats.totalBefore {
		t.Fatalf("totals %d -> %d", stats.totalBefore, stats.totalAfter)
	}
	if srcBal.Balance != 0 {
		t.Fatalf("source balance = %d, want 0", srcBal.Balance)
	}
	if stats.deadlocks != 0 || stats.unknown != 0 {
		t.Fatalf("unexpected deadlocks=%d unknown=%d", stats.deadlocks, stats.unknown)
	}
}

func TestBreakItOppositeStorm(t *testing.T) {
	store := testStore(t)
	a, settlement := seedPostingAccounts(t, store)
	b := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, a, settlement, 500)
	depositTo(t, store, b, settlement, 500)

	stats := breakitStats{workers: 40, operations: 40, totalBefore: 1000}
	var startGate sync.WaitGroup
	startGate.Add(1)
	var wg sync.WaitGroup
	for i := 0; i < stats.operations; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			startGate.Wait()
			src, dst := a.ID, b.ID
			if i%2 == 1 {
				src, dst = b.ID, a.ID
			}
			_, _, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
				ID:                   uuid.New(),
				SourceAccountID:      src,
				DestinationAccountID: dst,
				Amount:               5,
				Currency:             "USD",
			})
			classifyPaymentErr(err, &stats)
		}(i)
	}
	startGate.Done()
	wg.Wait()

	stats.totalAfter = sumBalances(t, store, a.ID, b.ID)
	stats.log(t, "Opposite storm")

	if stats.totalAfter != stats.totalBefore {
		t.Fatalf("totals %d -> %d", stats.totalBefore, stats.totalAfter)
	}
	if stats.deadlocks != 0 {
		t.Fatalf("40P01 seen: %d", stats.deadlocks)
	}
	if stats.unknown != 0 {
		t.Fatalf("unknown: %d", stats.unknown)
	}
}

func TestBreakItRing(t *testing.T) {
	store := testStore(t)
	a, settlement := seedPostingAccounts(t, store)
	b := seedOwnedWallet(t, store, "USD")
	c := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, a, settlement, 300)
	depositTo(t, store, b, settlement, 300)
	depositTo(t, store, c, settlement, 300)

	accounts := []uuid.UUID{a.ID, b.ID, c.ID}
	stats := breakitStats{workers: 30, operations: 30, totalBefore: 900}
	var startGate sync.WaitGroup
	startGate.Add(1)
	var wg sync.WaitGroup
	for i := 0; i < stats.operations; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			startGate.Wait()
			src := accounts[i%3]
			dst := accounts[(i+1)%3]
			_, _, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
				ID:                   uuid.New(),
				SourceAccountID:      src,
				DestinationAccountID: dst,
				Amount:               10,
				Currency:             "USD",
			})
			classifyPaymentErr(err, &stats)
		}(i)
	}
	startGate.Done()
	wg.Wait()

	stats.totalAfter = sumBalances(t, store, a.ID, b.ID, c.ID)
	stats.log(t, "Ring")

	if stats.totalAfter != stats.totalBefore {
		t.Fatalf("totals %d -> %d", stats.totalBefore, stats.totalAfter)
	}
	if stats.deadlocks != 0 || stats.unknown != 0 {
		t.Fatalf("deadlocks=%d unknown=%d", stats.deadlocks, stats.unknown)
	}
}

func TestBreakItHotAccount(t *testing.T) {
	store := testStore(t)
	source, settlement := seedPostingAccounts(t, store)
	const start int64 = 100
	depositTo(t, store, source, settlement, start)

	dests := make([]wallet.Account, 20)
	for i := range dests {
		dests[i] = seedOwnedWallet(t, store, "USD")
	}

	stats := breakitStats{workers: 20, operations: 20, totalBefore: start}
	ids := []uuid.UUID{source.ID}
	for _, d := range dests {
		ids = append(ids, d.ID)
	}

	var startGate sync.WaitGroup
	startGate.Add(1)
	var wg sync.WaitGroup
	for i := 0; i < stats.operations; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			startGate.Wait()
			_, _, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
				ID:                   uuid.New(),
				SourceAccountID:      source.ID,
				DestinationAccountID: dests[i].ID,
				Amount:               5,
				Currency:             "USD",
			})
			classifyPaymentErr(err, &stats)
		}(i)
	}
	startGate.Done()
	wg.Wait()

	stats.totalAfter = sumBalances(t, store, ids...)
	srcBal, _ := store.GetAccountBalance(context.Background(), source.ID)
	stats.anyNegative = srcBal.Balance < 0
	stats.log(t, "Hot Account")

	if stats.totalAfter != stats.totalBefore {
		t.Fatalf("totals %d -> %d", stats.totalBefore, stats.totalAfter)
	}
	if stats.anyNegative {
		t.Fatal("negative source balance")
	}
	if stats.succeeded+stats.insufficient != int64(stats.operations) {
		t.Fatalf("outcomes %d+%d != %d", stats.succeeded, stats.insufficient, stats.operations)
	}
}

func TestBreakItDepositsVsPayments(t *testing.T) {
	store := testStore(t)
	owned, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, owned, settlement, 50)

	stats := breakitStats{workers: 40, operations: 40, totalBefore: 50}
	var depositOK int64
	var depositErr int64
	var startGate sync.WaitGroup
	startGate.Add(1)
	var wg sync.WaitGroup

	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			startGate.Wait()
			_, _, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
				ID:                   uuid.New(),
				SourceAccountID:      owned.ID,
				DestinationAccountID: dest.ID,
				Amount:               5,
				Currency:             "USD",
			})
			classifyPaymentErr(err, &stats)
		}()
	}
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			startGate.Wait()
			_, err := store.PostLedgerTransaction(context.Background(), wallet.PostLedgerTransactionParams{
				ID:          uuid.New(),
				Description: "deposit",
				Entries: []wallet.EntryInput{
					{AccountID: settlement.ID, Direction: wallet.EntryDirectionDebit, Amount: 5, Currency: "USD"},
					{AccountID: owned.ID, Direction: wallet.EntryDirectionCredit, Amount: 5, Currency: "USD"},
				},
			})
			if err != nil {
				atomic.AddInt64(&depositErr, 1)
				return
			}
			atomic.AddInt64(&depositOK, 1)
		}()
	}
	startGate.Done()
	wg.Wait()

	ownedBal, err := store.GetAccountBalance(context.Background(), owned.ID)
	if err != nil {
		t.Fatalf("owned balance: %v", err)
	}
	destBal, err := store.GetAccountBalance(context.Background(), dest.ID)
	if err != nil {
		t.Fatalf("dest balance: %v", err)
	}
	stats.anyNegative = ownedBal.Balance < 0 || destBal.Balance < 0
	stats.totalAfter = ownedBal.Balance + destBal.Balance
	stats.log(t, "Deposits vs transfers")
	t.Logf("evidence[Deposits vs transfers]: deposit_ok=%d deposit_err=%d payment_succeeded=%d payment_insufficient=%d",
		depositOK, depositErr, stats.succeeded, stats.insufficient)

	if depositErr != 0 {
		t.Fatalf("deposit errors: %d", depositErr)
	}
	if stats.anyNegative {
		t.Fatalf("negative balance owned=%d dest=%d", ownedBal.Balance, destBal.Balance)
	}
	if stats.deadlocks != 0 {
		t.Fatalf("deadlock under FOR NO KEY UPDATE + deposit: %d", stats.deadlocks)
	}
	wantTotal := 50 + depositOK*5
	if ownedBal.Balance+destBal.Balance != wantTotal {
		t.Fatalf("owned+dest=%d, want %d (start 50 + deposits)", ownedBal.Balance+destBal.Balance, wantTotal)
	}
}
