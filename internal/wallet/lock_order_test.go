package wallet

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// recordingLocker records LockAccount call order without touching the database.
type recordingLocker struct {
	order []uuid.UUID
}

func (r *recordingLocker) LockAccount(_ context.Context, _ pgx.Tx, id uuid.UUID) (Account, error) {
	r.order = append(r.order, id)
	return Account{ID: id}, nil
}

func TestLockAccountsInOrderIsCanonical(t *testing.T) {
	low := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	high := uuid.MustParse("ffffffff-ffff-4fff-bfff-ffffffffffff")
	want := []uuid.UUID{low, high}
	ctx := context.Background()

	var ab recordingLocker
	first, second, err := lockAccountsInOrder(ctx, &ab, nil, low, high)
	if err != nil {
		t.Fatalf("lockAccountsInOrder(low, high): %v", err)
	}
	if !slices.Equal(ab.order, want) {
		t.Fatalf("lock order for (low, high): got %v want %v", ab.order, want)
	}
	if first.ID != low || second.ID != high {
		t.Fatalf("returned accounts: got %v,%v want %v,%v", first.ID, second.ID, low, high)
	}

	var ba recordingLocker
	first, second, err = lockAccountsInOrder(ctx, &ba, nil, high, low)
	if err != nil {
		t.Fatalf("lockAccountsInOrder(high, low): %v", err)
	}
	if !slices.Equal(ba.order, want) {
		t.Fatalf("lock order for (high, low): got %v want %v", ba.order, want)
	}
	if first.ID != low || second.ID != high {
		t.Fatalf("returned accounts: got %v,%v want %v,%v", first.ID, second.ID, low, high)
	}

	if !slices.Equal(ab.order, ba.order) {
		t.Fatalf("input order must not change lock sequence: %v vs %v", ab.order, ba.order)
	}
}

func TestLockAccountsInOrderRejectsSameID(t *testing.T) {
	id := uuid.MustParse("00000000-0000-4000-8000-00000000000a")
	var r recordingLocker
	_, _, err := lockAccountsInOrder(context.Background(), &r, nil, id, id)
	if err == nil {
		t.Fatal("expected error for identical account ids")
	}
	if len(r.order) != 0 {
		t.Fatalf("must not lock when ids are equal; got calls %v", r.order)
	}
}
