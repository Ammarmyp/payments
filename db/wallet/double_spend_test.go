package wallet_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TestDoubleSpendWithoutAccountLocks documents Episode 6 F1 (Stage 1):
// balanced double-entry alone does not stop overdraft on this schema.
//
// Two sessions each read an Account Balance of 100, then each posts an 80
// debit with no Account row locks. Both commits succeed; the derived balance
// is -60. That negative result is the successful demonstration of the unsafe
// (pre-lock) protocol — not a failure to fix.
func TestDoubleSpendWithoutAccountLocks(t *testing.T) {
	setup := connect(t)
	ctx := context.Background()
	systemAccount, ownedAccount := seedAccounts(t, setup)

	deposit(t, setup, systemAccount, ownedAccount, 100)

	var startBal int64
	err := setup.QueryRow(ctx, `
		SELECT balance FROM account_balances WHERE account_id = $1
	`, ownedAccount).Scan(&startBal)
	if err != nil {
		t.Fatalf("read starting balance: %v", err)
	}
	if startBal != 100 {
		t.Fatalf("starting balance = %d, want 100", startBal)
	}

	// Two explicit sessions; sequencing is deliberate so both observe 100
	// before either posts — no timing luck required.
	s1 := connect(t)
	s2 := connect(t)

	tx1, err := s1.Begin(ctx)
	if err != nil {
		t.Fatalf("session1 begin: %v", err)
	}
	defer tx1.Rollback(ctx)

	tx2, err := s2.Begin(ctx)
	if err != nil {
		t.Fatalf("session2 begin: %v", err)
	}
	defer tx2.Rollback(ctx)

	bal1 := readBalance(t, tx1, ownedAccount)
	bal2 := readBalance(t, tx2, ownedAccount)
	if bal1 != 100 || bal2 != 100 {
		t.Fatalf("both sessions must see 100 before posting; got %d and %d", bal1, bal2)
	}

	// Unsafe protocol: application would check bal >= 80 here, then post.
	// No SELECT … FOR UPDATE; no sufficient-funds guard in the database.
	postOwnedDebit(t, tx1, systemAccount, ownedAccount, 80, "f1-session1-debit-80")
	postOwnedDebit(t, tx2, systemAccount, ownedAccount, 80, "f1-session2-debit-80")

	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("session1 commit: %v", err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("session2 commit: %v", err)
	}

	var finalBal int64
	err = setup.QueryRow(ctx, `
		SELECT balance FROM account_balances WHERE account_id = $1
	`, ownedAccount).Scan(&finalBal)
	if err != nil {
		t.Fatalf("read final balance: %v", err)
	}
	if finalBal != -60 {
		t.Fatalf("pre-lock double-spend evidence: final balance = %d, want -60", finalBal)
	}
}

func deposit(t *testing.T, conn *pgx.Conn, systemAccount, ownedAccount uuid.UUID, amount int64) {
	t.Helper()
	ctx := context.Background()
	txID := uuid.New()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("deposit begin: %v", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO transactions (id, description) VALUES ($1, $2)
	`, txID, "f1-deposit")
	if err != nil {
		t.Fatalf("deposit insert transaction: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES
			($1, $2, 'debit', $4, 'USD'),
			($1, $3, 'credit', $4, 'USD')
	`, txID, systemAccount, ownedAccount, amount)
	if err != nil {
		t.Fatalf("deposit insert entries: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("deposit commit: %v", err)
	}
}

func readBalance(t *testing.T, tx pgx.Tx, accountID uuid.UUID) int64 {
	t.Helper()
	var bal int64
	err := tx.QueryRow(context.Background(), `
		SELECT balance FROM account_balances WHERE account_id = $1
	`, accountID).Scan(&bal)
	if err != nil {
		t.Fatalf("read balance: %v", err)
	}
	return bal
}

// postOwnedDebit posts a balanced Ledger Transaction that reduces a
// credit-normal owned Account (debit owned, credit system). No locks.
func postOwnedDebit(t *testing.T, tx pgx.Tx, systemAccount, ownedAccount uuid.UUID, amount int64, description string) {
	t.Helper()
	ctx := context.Background()
	txID := uuid.New()

	_, err := tx.Exec(ctx, `
		INSERT INTO transactions (id, description) VALUES ($1, $2)
	`, txID, description)
	if err != nil {
		t.Fatalf("insert transaction %q: %v", description, err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES
			($1, $2, 'debit', $4, 'USD'),
			($1, $3, 'credit', $4, 'USD')
	`, txID, ownedAccount, systemAccount, amount)
	if err != nil {
		t.Fatalf("insert debit entries %q: %v", description, err)
	}
}
