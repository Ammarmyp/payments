package wallet

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/Ammarmyp/payments/internal/platform/postgres"
)

const (
	paymentMaxAttempts = 5
	paymentBaseDelay   = 20 * time.Millisecond
	paymentCapDelay    = 500 * time.Millisecond
	paymentDeadline    = 5 * time.Second
	paymentLockTimeout = 1 * time.Second
)

var paymentLockTimeoutOverride time.Duration // test override; 0 uses paymentLockTimeout

type paymentAttemptEvent struct {
	Attempt  int
	SQLSTATE string
	Class    postgres.Class
	Err      error
	Terminal bool
}

type paymentRetryPolicy struct {
	MaxAttempts int
	Base        time.Duration
	Cap         time.Duration
	RandFloat   func() float64
	Sleep       func(context.Context, time.Duration) error
	OnAttempt   func(paymentAttemptEvent)
}

func defaultPaymentRetryPolicy() paymentRetryPolicy {
	return paymentRetryPolicy{
		MaxAttempts: paymentMaxAttempts,
		Base:        paymentBaseDelay,
		Cap:         paymentCapDelay,
		RandFloat:   rand.Float64,
		Sleep:       postgres.Sleep,
	}
}

func retryPayment(ctx context.Context, policy paymentRetryPolicy, fn func(context.Context) error) error {
	maxAttempts := policy.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = paymentMaxAttempts
	}
	base := policy.Base
	if base <= 0 {
		base = paymentBaseDelay
	}
	capDelay := policy.Cap
	if capDelay <= 0 {
		capDelay = paymentCapDelay
	}
	randFloat := policy.RandFloat
	if randFloat == nil {
		randFloat = rand.Float64
	}
	sleep := policy.Sleep
	if sleep == nil {
		sleep = postgres.Sleep
	}

	var last error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		err := fn(ctx)
		if err == nil {
			if policy.OnAttempt != nil {
				policy.OnAttempt(paymentAttemptEvent{Attempt: attempt, Class: postgres.ClassOK, Terminal: true})
			}
			return nil
		}
		last = err
		class := postgres.Classify(err)
		terminal := class != postgres.ClassRetryable || attempt == maxAttempts
		if policy.OnAttempt != nil {
			policy.OnAttempt(paymentAttemptEvent{
				Attempt:  attempt,
				SQLSTATE: postgres.SQLSTATE(err),
				Class:    class,
				Err:      err,
				Terminal: terminal,
			})
		}

		switch class {
		case postgres.ClassRetryable:
			if attempt == maxAttempts {
				return apperr.Wrap(apperr.Unavailable, "retries exhausted", err)
			}
			delay := postgres.FullJitterDelay(attempt-1, base, capDelay, randFloat)
			if sleepErr := sleep(ctx, delay); sleepErr != nil {
				return sleepErr
			}
		case postgres.ClassOutcomeUnknown:
			return fmt.Errorf("%w: %w", postgres.ErrOutcomeUnknown, err)
		case postgres.ClassUnavailable:
			return apperr.Wrap(apperr.Unavailable, "operation did not commit", err)
		case postgres.ClassAborted:
			switch postgres.SQLSTATE(err) {
			case "55P03", "57014":
				return apperr.Wrap(apperr.Unavailable, "lock wait timed out", err)
			default:
				return err
			}
		default:
			return err
		}
	}
	return apperr.Wrap(apperr.Unavailable, "retries exhausted", last)
}
