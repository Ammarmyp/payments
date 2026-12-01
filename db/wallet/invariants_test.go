package wallet_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func testDatabaseURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_DATABASE_URL is required when REQUIRE_DB=1")
		}
		t.Skip("TEST_DATABASE_URL not set; skipping ledger schema tests")
	}
	return url
}

func connect(t *testing.T) *pgx.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	conn, err := pgx.Connect(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// seedAccounts returns a debit-normal System Account and a credit-normal owned
// Account (ADR-0002). Callers debit the system row and credit the owned row.
func seedAccounts(t *testing.T, conn *pgx.Conn) (systemAccount, ownedAccount uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	systemAccount = uuid.New()
	ownedAccount = uuid.New()

	_, err := conn.Exec(ctx, `
		INSERT INTO accounts (id, owner_id, name, currency, normal_balance, kind)
		VALUES
			($1, NULL, $2, 'USD', 'debit', 'system'),
			($3, $4, 'USD wallet', 'USD', 'credit', 'wallet')
	`, systemAccount, fmt.Sprintf("sys-%s", systemAccount), ownedAccount, uuid.New())
	if err != nil {
		t.Fatalf("seed accounts: %v", err)
	}
	return systemAccount, ownedAccount
}

func isPGCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

func TestLedgerTransactionRejectsEmptyCommit(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	txID := uuid.New()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO transactions (id, description) VALUES ($1, 'empty')
	`, txID)
	if err != nil {
		t.Fatalf("insert transaction: %v", err)
	}

	err = tx.Commit(ctx)
	if err == nil {
		t.Fatal("expected empty Ledger Transaction commit to fail")
	}
	if !isPGCode(err, "23514") { // check_violation
		t.Fatalf("expected check_violation, got %v", err)
	}
}

func TestLedgerTransactionRejectsUnbalancedCommit(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	systemAccount, _ := seedAccounts(t, conn)
	txID := uuid.New()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO transactions (id, description) VALUES ($1, 'unbalanced')
	`, txID)
	if err != nil {
		t.Fatalf("insert transaction: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES ($1, $2, 'debit', 100, 'USD')
	`, txID, systemAccount)
	if err != nil {
		t.Fatalf("insert entry: %v", err)
	}

	err = tx.Commit(ctx)
	if err == nil {
		t.Fatal("expected unbalanced Ledger Transaction commit to fail")
	}
	if !isPGCode(err, "23514") {
		t.Fatalf("expected check_violation, got %v", err)
	}
}

func TestLedgerTransactionAcceptsBalancedCommit(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	systemAccount, ownedAccount := seedAccounts(t, conn)
	txID := uuid.New()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO transactions (id, description) VALUES ($1, 'balanced')
	`, txID)
	if err != nil {
		t.Fatalf("insert transaction: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES
			($1, $2, 'debit', 50, 'USD'),
			($1, $3, 'credit', 50, 'USD')
	`, txID, systemAccount, ownedAccount)
	if err != nil {
		t.Fatalf("insert entries: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("balanced commit: %v", err)
	}
}

func postBalanced(t *testing.T, conn *pgx.Conn, description string, amount int64) (txID uuid.UUID, entryID int64) {
	t.Helper()
	ctx := context.Background()
	systemAccount, ownedAccount := seedAccounts(t, conn)
	txID = uuid.New()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO transactions (id, description) VALUES ($1, $2)
	`, txID, description)
	if err != nil {
		t.Fatalf("insert transaction: %v", err)
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES ($1, $2, 'debit', $3, 'USD')
		RETURNING id
	`, txID, systemAccount, amount).Scan(&entryID)
	if err != nil {
		t.Fatalf("insert debit entry: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES ($1, $2, 'credit', $3, 'USD')
	`, txID, ownedAccount, amount)
	if err != nil {
		t.Fatalf("insert credit entry: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit balanced post: %v", err)
	}
	return txID, entryID
}

func TestLedgerTransactionIsAppendOnly(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	txID, _ := postBalanced(t, conn, "locked", 25)

	_, err := conn.Exec(ctx, `UPDATE transactions SET description = 'mutated' WHERE id = $1`, txID)
	if err == nil {
		t.Fatal("expected UPDATE on transactions to fail")
	}
	if !isPGCode(err, "23001") { // restrict_violation
		t.Fatalf("expected restrict_violation on UPDATE transactions, got %v", err)
	}

	_, err = conn.Exec(ctx, `DELETE FROM transactions WHERE id = $1`, txID)
	if err == nil {
		t.Fatal("expected DELETE on transactions to fail")
	}
	if !isPGCode(err, "23001") {
		t.Fatalf("expected restrict_violation on DELETE transactions, got %v", err)
	}
}

func TestEntriesAreAppendOnly(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	_, entryID := postBalanced(t, conn, "entries-locked", 10)

	_, err := conn.Exec(ctx, `UPDATE entries SET amount = 99 WHERE id = $1`, entryID)
	if err == nil {
		t.Fatal("expected UPDATE on entries to fail")
	}
	if !isPGCode(err, "23001") {
		t.Fatalf("expected restrict_violation on UPDATE entries, got %v", err)
	}

	_, err = conn.Exec(ctx, `DELETE FROM entries WHERE id = $1`, entryID)
	if err == nil {
		t.Fatal("expected DELETE on entries to fail")
	}
	if !isPGCode(err, "23001") {
		t.Fatalf("expected restrict_violation on DELETE entries, got %v", err)
	}
}

func TestAccountEconomicFieldsAreImmutable(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	_, accountID := seedAccounts(t, conn)

	cases := []struct {
		name string
		sql  string
		args []any
	}{
		{name: "currency", sql: `UPDATE accounts SET currency = 'ETB' WHERE id = $1`, args: []any{accountID}},
		{name: "normal_balance", sql: `UPDATE accounts SET normal_balance = 'debit' WHERE id = $1`, args: []any{accountID}},
		{name: "kind", sql: `UPDATE accounts SET kind = 'system' WHERE id = $1`, args: []any{accountID}},
		{name: "owner_id", sql: `UPDATE accounts SET owner_id = $2 WHERE id = $1`, args: []any{accountID, uuid.New()}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := conn.Exec(ctx, tc.sql, tc.args...)
			if err == nil {
				t.Fatalf("expected UPDATE of %s to fail", tc.name)
			}
			if !isPGCode(err, "23001") { // restrict_violation
				t.Fatalf("expected restrict_violation on UPDATE accounts.%s, got %v", tc.name, err)
			}
		})
	}

	_, err := conn.Exec(ctx, `UPDATE accounts SET name = 'renamed wallet' WHERE id = $1`, accountID)
	if err != nil {
		t.Fatalf("updating name should succeed: %v", err)
	}

	var name string
	err = conn.QueryRow(ctx, `SELECT name FROM accounts WHERE id = $1`, accountID).Scan(&name)
	if err != nil {
		t.Fatalf("select name: %v", err)
	}
	if name != "renamed wallet" {
		t.Fatalf("name = %q, want renamed wallet", name)
	}
}

func TestLedgerTransactionCreatedAtDefaults(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	systemAccount, ownedAccount := seedAccounts(t, conn)
	txID := uuid.New()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO transactions (id, description) VALUES ($1, 'default created_at')
	`, txID)
	if err != nil {
		t.Fatalf("insert without created_at: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES
			($1, $2, 'debit', 5, 'USD'),
			($1, $3, 'credit', 5, 'USD')
	`, txID, systemAccount, ownedAccount)
	if err != nil {
		t.Fatalf("insert entries: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var createdAt time.Time
	err = conn.QueryRow(ctx, `SELECT created_at FROM transactions WHERE id = $1`, txID).Scan(&createdAt)
	if err != nil {
		t.Fatalf("select created_at: %v", err)
	}
	if createdAt.IsZero() {
		t.Fatal("expected created_at default to be set")
	}
}

func TestCommittedLedgerTransactionRejectsNewEntries(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	txID, _ := postBalanced(t, conn, "finalized", 40)
	systemAccount, ownedAccount := seedAccounts(t, conn)

	// New session: stapling a balanced pair onto last week's receipt must fail.
	other := connect(t)
	_, err := other.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES
			($1, $2, 'debit', 7, 'USD'),
			($1, $3, 'credit', 7, 'USD')
	`, txID, systemAccount, ownedAccount)
	if err == nil {
		t.Fatal("expected insert into committed Ledger Transaction to fail")
	}
	if !isPGCode(err, "23001") { // restrict_violation
		t.Fatalf("expected restrict_violation, got %v", err)
	}

	var n int
	err = conn.QueryRow(ctx, `SELECT count(*) FROM entries WHERE transaction_id = $1`, txID).Scan(&n)
	if err != nil {
		t.Fatalf("count entries: %v", err)
	}
	if n != 2 {
		t.Fatalf("entry count = %d, want 2 (composition frozen)", n)
	}
}

func TestLedgerTransactionRollbackLeavesNoRows(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	systemAccount, ownedAccount := seedAccounts(t, conn)
	txID := uuid.New()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO transactions (id, description) VALUES ($1, 'rolled-back')
	`, txID)
	if err != nil {
		t.Fatalf("insert transaction: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES
			($1, $2, 'debit', 15, 'USD'),
			($1, $3, 'credit', 15, 'USD')
	`, txID, systemAccount, ownedAccount)
	if err != nil {
		t.Fatalf("insert entries: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	var txCount, entryCount int
	err = conn.QueryRow(ctx, `SELECT count(*) FROM transactions WHERE id = $1`, txID).Scan(&txCount)
	if err != nil {
		t.Fatalf("count transactions: %v", err)
	}
	err = conn.QueryRow(ctx, `SELECT count(*) FROM entries WHERE transaction_id = $1`, txID).Scan(&entryCount)
	if err != nil {
		t.Fatalf("count entries: %v", err)
	}
	if txCount != 0 || entryCount != 0 {
		t.Fatalf("after rollback: transactions=%d entries=%d, want 0 and 0", txCount, entryCount)
	}
}

func TestLedgerTransactionAllowsEntriesAfterSavepointRelease(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	systemAccount, ownedAccount := seedAccounts(t, conn)
	txID := uuid.New()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `SAVEPOINT sp_header`)
	if err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO transactions (id, description) VALUES ($1, 'under-savepoint')
	`, txID)
	if err != nil {
		t.Fatalf("insert transaction under savepoint: %v", err)
	}
	_, err = tx.Exec(ctx, `RELEASE SAVEPOINT sp_header`)
	if err != nil {
		t.Fatalf("release savepoint: %v", err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
		VALUES
			($1, $2, 'debit', 9, 'USD'),
			($1, $3, 'credit', 9, 'USD')
	`, txID, systemAccount, ownedAccount)
	if err != nil {
		t.Fatalf("entries after released savepoint should be allowed: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}
