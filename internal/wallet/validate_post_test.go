package wallet

import (
	"errors"
	"math"
	"testing"

	"github.com/google/uuid"
)

func TestValidatePost(t *testing.T) {
	a := uuid.New()
	b := uuid.New()
	half1 := int64(math.MaxInt64 / 2)
	half2 := math.MaxInt64 - half1 // half1 + half2 == MaxInt64

	tests := []struct {
		name    string
		entries []EntryInput
		wantErr error
	}{
		{
			name: "balanced",
			entries: []EntryInput{
				{AccountID: a, Direction: EntryDirectionDebit, Amount: 100, Currency: "USD"},
				{AccountID: b, Direction: EntryDirectionCredit, Amount: 100, Currency: "USD"},
			},
		},
		{
			name: "unbalanced",
			entries: []EntryInput{
				{AccountID: a, Direction: EntryDirectionDebit, Amount: 100, Currency: "USD"},
				{AccountID: b, Direction: EntryDirectionCredit, Amount: 50, Currency: "USD"},
			},
			wantErr: ErrUnbalancedLedgerTransaction,
		},
		{
			name: "two entries summing to MaxInt64 succeed",
			entries: []EntryInput{
				{AccountID: a, Direction: EntryDirectionDebit, Amount: half1, Currency: "USD"},
				{AccountID: a, Direction: EntryDirectionDebit, Amount: half2, Currency: "USD"},
				{AccountID: b, Direction: EntryDirectionCredit, Amount: half1, Currency: "USD"},
				{AccountID: b, Direction: EntryDirectionCredit, Amount: half2, Currency: "USD"},
			},
		},
		{
			name: "one more unit overflows",
			entries: []EntryInput{
				{AccountID: a, Direction: EntryDirectionDebit, Amount: half1, Currency: "USD"},
				{AccountID: a, Direction: EntryDirectionDebit, Amount: half2, Currency: "USD"},
				{AccountID: a, Direction: EntryDirectionDebit, Amount: 1, Currency: "USD"},
				{AccountID: b, Direction: EntryDirectionCredit, Amount: half1, Currency: "USD"},
				{AccountID: b, Direction: EntryDirectionCredit, Amount: half2, Currency: "USD"},
				{AccountID: b, Direction: EntryDirectionCredit, Amount: 1, Currency: "USD"},
			},
			wantErr: ErrAmountOverflow,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatePost(PostLedgerTransactionParams{
				ID:      uuid.New(),
				Entries: tt.entries,
			})
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("validatePost: %v", err)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error: got %v want %v", err, tt.wantErr)
			}
		})
	}
}
