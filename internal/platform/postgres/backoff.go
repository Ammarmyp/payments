package postgres

import (
	"context"
	"time"
)

// Sleep waits for d or until ctx is done.
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// FullJitterDelay returns sleep duration random(0, min(cap, base×2^attempt)).
// randFloat must return a value in [0,1]; values outside are clamped.
func FullJitterDelay(attempt int, base, cap time.Duration, randFloat func() float64) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if base <= 0 || cap <= 0 {
		return 0
	}

	ceiling := base
	for i := 0; i < attempt; i++ {
		if ceiling >= cap || ceiling > cap/2 {
			ceiling = cap
			break
		}
		ceiling *= 2
	}
	if ceiling > cap {
		ceiling = cap
	}

	r := randFloat()
	if r < 0 {
		r = 0
	}
	if r > 1 {
		r = 1
	}
	return time.Duration(float64(ceiling) * r)
}
