package wallet

import (
	"errors"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
)

var (
	// ErrEmptyLedgerTransaction is returned when a post has no Entries.
	ErrEmptyLedgerTransaction = errors.New("wallet: ledger transaction has no entries")

	// ErrUnbalancedLedgerTransaction is returned when debits and credits differ
	// for any Currency, either from Go pre-validation or a Postgres check_violation.
	ErrUnbalancedLedgerTransaction = errors.New("wallet: ledger transaction is not balanced")

	// ErrLedgerInvariant is returned when Postgres rejects a post for a ledger
	// constraint other than the balance/non-empty check (for example FK failures).
	ErrLedgerInvariant = errors.New("wallet: ledger invariant violated")

	// ErrAmountOverflow is returned when adding Entry Amounts would overflow int64.
	ErrAmountOverflow = errors.New("wallet: amount overflow")

	// ErrInsufficientFunds means the source owned Account Balance cannot cover the Amount.
	ErrInsufficientFunds = apperr.NewRule("insufficient_funds", "insufficient funds")
)
