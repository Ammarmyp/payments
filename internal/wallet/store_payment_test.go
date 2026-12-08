package wallet_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/wallet"
	"github.com/google/uuid"
)

func seedOwnedWallet(t *testing.T, store *wallet.Store, currency string) wallet.Account {
	t.Helper()
	owner := uuid.New()
	account, err := store.CreateAccount(context.Background(), wallet.CreateAccountParams{
		ID:            uuid.New(),
		OwnerID:       &owner,
		Name:          currency + " wallet",
		Currency:      currency,
		NormalBalance: wallet.NormalBalanceCredit,
		Kind:          wallet.KindWallet,
	})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	return account
}

func depositTo(t *testing.T, store *wallet.Store, owned, settlement wallet.Account, amount int64) {
	t.Helper()
	_, err := store.PostLedgerTransaction(context.Background(), wallet.PostLedgerTransactionParams{
		ID:          uuid.New(),
		Description: "deposit",
		Entries: []wallet.EntryInput{
			{AccountID: settlement.ID, Direction: wallet.EntryDirectionDebit, Amount: amount, Currency: owned.Currency},
			{AccountID: owned.ID, Direction: wallet.EntryDirectionCredit, Amount: amount, Currency: owned.Currency},
		},
	})
	if err != nil {
		t.Fatalf("deposit: %v", err)
	}
}

func TestStoreCreatePaymentMovesFunds(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, source, settlement, 100)

	txID := uuid.New()
	posted, err := store.CreatePayment(ctx, wallet.CreatePaymentParams{
		ID:                   txID,
		SourceAccountID:      source.ID,
		DestinationAccountID: dest.ID,
		Amount:               40,
		Currency:             "USD",
	})
	if err != nil {
		t.Fatalf("CreatePayment: %v", err)
	}
	if posted.ID != txID || posted.Description != "payment" || len(posted.Entries) != 2 {
		t.Fatalf("posted = %+v", posted)
	}

	srcBal, err := store.GetAccountBalance(ctx, source.ID)
	if err != nil {
		t.Fatalf("source balance: %v", err)
	}
	dstBal, err := store.GetAccountBalance(ctx, dest.ID)
	if err != nil {
		t.Fatalf("dest balance: %v", err)
	}
	if srcBal.Balance != 60 || dstBal.Balance != 40 {
		t.Fatalf("balances source=%d dest=%d, want 60 and 40", srcBal.Balance, dstBal.Balance)
	}
}

func TestStoreCreatePaymentInsufficientFundsPersistsNothing(t *testing.T) {
	pool := testPool(t)
	store := wallet.NewStore(pool)
	ctx := context.Background()
	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, source, settlement, 50)

	txID := uuid.New()
	_, err := store.CreatePayment(ctx, wallet.CreatePaymentParams{
		ID:                   txID,
		SourceAccountID:      source.ID,
		DestinationAccountID: dest.ID,
		Amount:               80,
		Currency:             "USD",
	})
	if !errors.Is(err, wallet.ErrInsufficientFunds) {
		t.Fatalf("got %v, want ErrInsufficientFunds", err)
	}
	var rule *apperr.RuleError
	if !errors.As(err, &rule) || rule.Code != "insufficient_funds" {
		t.Fatalf("RuleError code: got %#v", err)
	}

	txs, entries := countLedgerRows(t, pool, txID)
	if txs != 0 || entries != 0 {
		t.Fatalf("persisted transactions=%d entries=%d, want 0 and 0", txs, entries)
	}

	srcBal, err := store.GetAccountBalance(ctx, source.ID)
	if err != nil {
		t.Fatalf("source balance: %v", err)
	}
	if srcBal.Balance != 50 {
		t.Fatalf("source balance = %d, want 50", srcBal.Balance)
	}
}

func TestStoreCreatePaymentRejectsSameAccount(t *testing.T) {
	store := testStore(t)
	source, _ := seedPostingAccounts(t, store)

	_, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
		ID:                   uuid.New(),
		SourceAccountID:      source.ID,
		DestinationAccountID: source.ID,
		Amount:               10,
		Currency:             "USD",
	})
	var valid *apperr.ValidationError
	if !errors.As(err, &valid) {
		t.Fatalf("got %v, want ValidationError", err)
	}
	if _, ok := valid.Fields["destination_account_id"]; !ok {
		t.Fatalf("fields = %#v, want destination_account_id", valid.Fields)
	}
}

func TestStoreCreatePaymentRejectsAmountAboveMax(t *testing.T) {
	store := testStore(t)
	source, _ := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")

	_, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
		ID:                   uuid.New(),
		SourceAccountID:      source.ID,
		DestinationAccountID: dest.ID,
		Amount:               wallet.MaxAmount + 1,
		Currency:             "USD",
	})
	var valid *apperr.ValidationError
	if !errors.As(err, &valid) {
		t.Fatalf("got %v, want ValidationError", err)
	}
	if valid.Fields["amount"] != "exceeds maximum" {
		t.Fatalf("amount field = %q", valid.Fields["amount"])
	}
}

func TestStoreCreatePaymentMissingAccountIsNotFound(t *testing.T) {
	store := testStore(t)
	source, settlement := seedPostingAccounts(t, store)
	depositTo(t, store, source, settlement, 100)

	_, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
		ID:                   uuid.New(),
		SourceAccountID:      source.ID,
		DestinationAccountID: uuid.New(),
		Amount:               10,
		Currency:             "USD",
	})
	if !errors.Is(err, wallet.ErrAccountNotFound) {
		t.Fatalf("got %v, want ErrAccountNotFound", err)
	}
}

func TestStoreCreatePaymentSystemAccountIsNotFound(t *testing.T) {
	store := testStore(t)
	source, settlement := seedPostingAccounts(t, store)
	depositTo(t, store, source, settlement, 100)

	_, err := store.CreatePayment(context.Background(), wallet.CreatePaymentParams{
		ID:                   uuid.New(),
		SourceAccountID:      source.ID,
		DestinationAccountID: settlement.ID,
		Amount:               10,
		Currency:             "USD",
	})
	if !errors.Is(err, wallet.ErrAccountNotFound) {
		t.Fatalf("got %v, want ErrAccountNotFound", err)
	}
}

// TestStoreCreatePaymentConcurrentNoOverdraft is F1 after the protocol: balance
// 100, two Payments of 80 — exactly one succeeds, balance 20, loser is
// insufficient_funds with no ledger rows for its ID.
func TestStoreCreatePaymentConcurrentNoOverdraft(t *testing.T) {
	pool := testPool(t)
	store := wallet.NewStore(pool)
	ctx := context.Background()
	source, settlement := seedPostingAccounts(t, store)
	dest := seedOwnedWallet(t, store, "USD")
	depositTo(t, store, source, settlement, 100)

	id1, id2 := uuid.New(), uuid.New()
	var (
		wg      sync.WaitGroup
		err1    error
		err2    error
		posted1 wallet.LedgerTransaction
		posted2 wallet.LedgerTransaction
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		posted1, err1 = store.CreatePayment(ctx, wallet.CreatePaymentParams{
			ID:                   id1,
			SourceAccountID:      source.ID,
			DestinationAccountID: dest.ID,
			Amount:               80,
			Currency:             "USD",
		})
	}()
	go func() {
		defer wg.Done()
		posted2, err2 = store.CreatePayment(ctx, wallet.CreatePaymentParams{
			ID:                   id2,
			SourceAccountID:      source.ID,
			DestinationAccountID: dest.ID,
			Amount:               80,
			Currency:             "USD",
		})
	}()
	wg.Wait()

	successes := 0
	var failID uuid.UUID
	for _, attempt := range []struct {
		id      uuid.UUID
		err     error
		posted  wallet.LedgerTransaction
	}{
		{id1, err1, posted1},
		{id2, err2, posted2},
	} {
		switch {
		case attempt.err == nil:
			successes++
			if attempt.posted.ID != attempt.id {
				t.Fatalf("success id = %v, want %v", attempt.posted.ID, attempt.id)
			}
		case errors.Is(attempt.err, wallet.ErrInsufficientFunds):
			var rule *apperr.RuleError
			if !errors.As(attempt.err, &rule) || rule.Code != "insufficient_funds" {
				t.Fatalf("loser %v: want RuleError insufficient_funds, got %#v", attempt.id, attempt.err)
			}
			failID = attempt.id
		default:
			t.Fatalf("unexpected error for %v: %v", attempt.id, attempt.err)
		}
	}
	if successes != 1 {
		t.Fatalf("successes = %d, want 1 (err1=%v err2=%v)", successes, err1, err2)
	}

	txs, entries := countLedgerRows(t, pool, failID)
	if txs != 0 || entries != 0 {
		t.Fatalf("failed payment %v persisted transactions=%d entries=%d", failID, txs, entries)
	}

	srcBal, err := store.GetAccountBalance(ctx, source.ID)
	if err != nil {
		t.Fatalf("source balance: %v", err)
	}
	if srcBal.Balance != 20 {
		t.Fatalf("source balance = %d, want 20", srcBal.Balance)
	}
	dstBal, err := store.GetAccountBalance(ctx, dest.ID)
	if err != nil {
		t.Fatalf("dest balance: %v", err)
	}
	if dstBal.Balance != 80 {
		t.Fatalf("dest balance = %d, want 80", dstBal.Balance)
	}
}
