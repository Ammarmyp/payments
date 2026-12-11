package postgres_test

import (
	"testing"
	"time"

	"github.com/Ammarmyp/payments/internal/platform/postgres"
)

func TestFullJitterDelayBounds(t *testing.T) {
	base := 20 * time.Millisecond
	capDelay := 500 * time.Millisecond

	tests := []struct {
		name    string
		attempt int
		rand    float64
		wantMax time.Duration
		want    time.Duration // exact when rand is fixed
	}{
		{name: "attempt 0 rand 0", attempt: 0, rand: 0, wantMax: base, want: 0},
		{name: "attempt 0 rand 1", attempt: 0, rand: 1, wantMax: base, want: base},
		{name: "attempt 1 rand 1", attempt: 1, rand: 1, wantMax: 40 * time.Millisecond, want: 40 * time.Millisecond},
		{name: "attempt 2 rand 1", attempt: 2, rand: 1, wantMax: 80 * time.Millisecond, want: 80 * time.Millisecond},
		{name: "attempt 5 capped", attempt: 5, rand: 1, wantMax: capDelay, want: capDelay},
		{name: "attempt 10 stays capped", attempt: 10, rand: 1, wantMax: capDelay, want: capDelay},
		{name: "negative attempt treated as 0", attempt: -1, rand: 1, wantMax: base, want: base},
		{name: "rand above 1 clamped", attempt: 0, rand: 2, wantMax: base, want: base},
		{name: "rand below 0 clamped", attempt: 0, rand: -1, wantMax: base, want: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := postgres.FullJitterDelay(tc.attempt, base, capDelay, func() float64 { return tc.rand })
			if got < 0 {
				t.Fatalf("delay = %v, want non-negative", got)
			}
			if got > tc.wantMax {
				t.Fatalf("delay = %v, want <= %v", got, tc.wantMax)
			}
			if got != tc.want {
				t.Fatalf("delay = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFullJitterDelayNeverNegativeWithZeroBase(t *testing.T) {
	got := postgres.FullJitterDelay(3, 0, 500*time.Millisecond, func() float64 { return 1 })
	if got != 0 {
		t.Fatalf("delay = %v, want 0", got)
	}
}
