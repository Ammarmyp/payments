package wallet

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/postgres"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestRetryPaymentSucceedsWithoutSleep(t *testing.T) {
	var attempts int
	var slept bool
	err := retryPayment(context.Background(), paymentRetryPolicy{
		MaxAttempts: 5,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 1 },
		Sleep: func(context.Context, time.Duration) error {
			slept = true
			return nil
		},
	}, func(context.Context) error {
		attempts++
		return nil
	})
	if err != nil {
		t.Fatalf("retryPayment: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if slept {
		t.Fatal("unexpected sleep on success")
	}
}

func TestRetryPaymentRetryableThenSuccess(t *testing.T) {
	var attempts int
	var sleeps []time.Duration
	deadlock := &pgconn.PgError{Code: "40P01", Message: "deadlock"}

	err := retryPayment(context.Background(), paymentRetryPolicy{
		MaxAttempts: 5,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 1 },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	}, func(context.Context) error {
		attempts++
		if attempts == 1 {
			return deadlock
		}
		return nil
	})
	if err != nil {
		t.Fatalf("retryPayment: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if len(sleeps) != 1 || sleeps[0] != 20*time.Millisecond {
		t.Fatalf("sleeps = %v, want one base delay", sleeps)
	}
}

func TestRetryPaymentExhaustionReturnsUnavailable(t *testing.T) {
	deadlock := &pgconn.PgError{Code: "40P01", Message: "deadlock"}
	var attempts int

	err := retryPayment(context.Background(), paymentRetryPolicy{
		MaxAttempts: 5,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 0 },
		Sleep:       func(context.Context, time.Duration) error { return nil },
	}, func(context.Context) error {
		attempts++
		return deadlock
	})
	if attempts != 5 {
		t.Fatalf("attempts = %d, want 5", attempts)
	}
	var app *apperr.Error
	if !errors.As(err, &app) || app.Code != apperr.Unavailable {
		t.Fatalf("got %v, want Unavailable", err)
	}
	if !errors.As(err, &deadlock) {
		t.Fatalf("cause not reachable via errors.As: %v", err)
	}
}

func TestRetryPaymentNonRetryableSingleAttempt(t *testing.T) {
	fk := &pgconn.PgError{Code: "23503", Message: "fk"}
	var attempts int

	err := retryPayment(context.Background(), paymentRetryPolicy{
		MaxAttempts: 5,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 1 },
		Sleep: func(context.Context, time.Duration) error {
			t.Fatal("must not sleep on non-retryable")
			return nil
		},
	}, func(context.Context) error {
		attempts++
		return fk
	})
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if !errors.As(err, &fk) {
		t.Fatalf("got %v, want fk cause", err)
	}
}

func TestRetryPaymentNoSleepAfterFinalAttempt(t *testing.T) {
	deadlock := &pgconn.PgError{Code: "40P01"}
	var sleeps int

	_ = retryPayment(context.Background(), paymentRetryPolicy{
		MaxAttempts: 3,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 1 },
		Sleep: func(context.Context, time.Duration) error {
			sleeps++
			return nil
		},
	}, func(context.Context) error {
		return deadlock
	})
	if sleeps != 2 {
		t.Fatalf("sleeps = %d, want 2 (no sleep after final attempt)", sleeps)
	}
}

func TestRetryPaymentStopsWhenContextEndsDuringBackoff(t *testing.T) {
	deadlock := &pgconn.PgError{Code: "40P01"}
	ctx, cancel := context.WithCancel(context.Background())
	var attempts int

	err := retryPayment(ctx, paymentRetryPolicy{
		MaxAttempts: 5,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 1 },
		Sleep: func(context.Context, time.Duration) error {
			cancel()
			return context.Canceled
		},
	}, func(context.Context) error {
		attempts++
		return deadlock
	})
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestRetryPaymentOutcomeUnknownNotRetried(t *testing.T) {
	commitFail := &postgres.CommitError{Err: errors.New("conn dead")}
	var attempts int

	err := retryPayment(context.Background(), paymentRetryPolicy{
		MaxAttempts: 5,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 1 },
		Sleep: func(context.Context, time.Duration) error {
			t.Fatal("must not sleep on outcome-unknown")
			return nil
		},
	}, func(context.Context) error {
		attempts++
		return commitFail
	})
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if !errors.Is(err, postgres.ErrOutcomeUnknown) {
		t.Fatalf("got %v, want ErrOutcomeUnknown", err)
	}
	if !errors.As(err, &commitFail) {
		t.Fatalf("cause not preserved: %v", err)
	}
}

func TestRetryPaymentLockTimeoutMapsUnavailable(t *testing.T) {
	lockTimeout := &pgconn.PgError{Code: "55P03", Message: "canceling statement due to lock timeout"}
	var attempts int
	err := retryPayment(context.Background(), paymentRetryPolicy{
		MaxAttempts: 5,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 1 },
		Sleep: func(context.Context, time.Duration) error {
			t.Fatal("must not retry lock_timeout")
			return nil
		},
	}, func(context.Context) error {
		attempts++
		return lockTimeout
	})
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	var app *apperr.Error
	if !errors.As(err, &app) || app.Code != apperr.Unavailable {
		t.Fatalf("got %v, want Unavailable", err)
	}
	if !errors.As(err, &lockTimeout) {
		t.Fatalf("cause not reachable: %v", err)
	}
}

func TestRetryPaymentPassThroughRuleError(t *testing.T) {
	rule := apperr.NewRule("insufficient_funds", "insufficient funds")
	var attempts int

	err := retryPayment(context.Background(), paymentRetryPolicy{
		MaxAttempts: 5,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 1 },
		Sleep: func(context.Context, time.Duration) error {
			t.Fatal("must not sleep on rule error")
			return nil
		},
	}, func(context.Context) error {
		attempts++
		return rule
	})
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if !errors.Is(err, rule) {
		t.Fatalf("got %v, want rule", err)
	}
}

func TestRetryPaymentOnAttemptObservability(t *testing.T) {
	deadlock := &pgconn.PgError{Code: "40P01"}
	var events []paymentAttemptEvent

	err := retryPayment(context.Background(), paymentRetryPolicy{
		MaxAttempts: 2,
		Base:        20 * time.Millisecond,
		Cap:         500 * time.Millisecond,
		RandFloat:   func() float64 { return 0 },
		Sleep:       func(context.Context, time.Duration) error { return nil },
		OnAttempt:   func(e paymentAttemptEvent) { events = append(events, e) },
	}, func(context.Context) error {
		return deadlock
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[0].Attempt != 1 || events[0].SQLSTATE != "40P01" || events[0].Class != postgres.ClassRetryable {
		t.Fatalf("event0 = %+v", events[0])
	}
	if events[1].Attempt != 2 || !events[1].Terminal {
		t.Fatalf("event1 = %+v", events[1])
	}
}
