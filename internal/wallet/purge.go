package wallet

import (
	"context"
	"log/slog"
	"time"
)

const (
	defaultPurgeInterval = time.Hour
	defaultPurgeBatch    = 100
)

// IdempotencyPurger deletes expired idempotency key records.
type IdempotencyPurger interface {
	PurgeExpiredIdempotencyKeys(ctx context.Context, limit int32) (int, error)
}

// PurgeJob periodically purges expired idempotency keys.
type PurgeJob struct {
	purger   IdempotencyPurger
	interval time.Duration
	batch    int32
	logger   *slog.Logger
}

// NewPurgeJob returns a purge job. interval and batch use defaults when non-positive.
func NewPurgeJob(purger IdempotencyPurger, interval time.Duration, batch int32, logger *slog.Logger) *PurgeJob {
	if interval <= 0 {
		interval = defaultPurgeInterval
	}
	if batch <= 0 {
		batch = defaultPurgeBatch
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &PurgeJob{purger: purger, interval: interval, batch: batch, logger: logger}
}

// Run blocks until ctx is canceled, then returns after the in-flight batch finishes.
func (j *PurgeJob) Run(ctx context.Context) {
	ticker := time.NewTicker(j.interval)
	defer ticker.Stop()

	j.runOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			j.runOnce(ctx)
		}
	}
}

func (j *PurgeJob) runOnce(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		n, err := j.purger.PurgeExpiredIdempotencyKeys(ctx, j.batch)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			j.logger.Error("idempotency purge failed", "err", err)
			return
		}
		if n == 0 {
			return
		}
		j.logger.Info("idempotency purge", "deleted", n)
		if n < int(j.batch) {
			return
		}
	}
}
