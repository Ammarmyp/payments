package wallet

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// RedisIdempotencyCache is the optional fast path backed by Redis (ADR-0004).
type RedisIdempotencyCache struct {
	client *redis.Client
	prefix string
}

// NewRedisIdempotencyCache wraps client. prefix namespaces keys (e.g. "wallet:idem:").
func NewRedisIdempotencyCache(client *redis.Client, prefix string) *RedisIdempotencyCache {
	if prefix == "" {
		prefix = "wallet:idem:"
	}
	return &RedisIdempotencyCache{client: client, prefix: prefix}
}

type redisIdempotencyPayload struct {
	Scope               string `json:"scope"`
	Key                 string `json:"key"`
	Operation           string `json:"operation"`
	Fingerprint         string `json:"fingerprint"`
	Outcome             string `json:"outcome"`
	LedgerTransactionID string `json:"ledger_transaction_id,omitempty"`
}

func (c *RedisIdempotencyCache) redisKey(scope, key string) string {
	return c.prefix + scope + ":" + key
}

// Get loads a cached record. Errors are returned to the caller (treated as miss).
func (c *RedisIdempotencyCache) Get(ctx context.Context, scope, key string) (IdempotencyRecord, bool, error) {
	raw, err := c.client.Get(ctx, c.redisKey(scope, key)).Bytes()
	if err == redis.Nil {
		return IdempotencyRecord{}, false, nil
	}
	if err != nil {
		return IdempotencyRecord{}, false, err
	}
	var p redisIdempotencyPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return IdempotencyRecord{}, false, err
	}
	rec := IdempotencyRecord{
		Scope:       p.Scope,
		Key:         p.Key,
		Operation:   p.Operation,
		Fingerprint: p.Fingerprint,
		Outcome:     p.Outcome,
	}
	if p.LedgerTransactionID != "" {
		id, err := uuid.Parse(p.LedgerTransactionID)
		if err != nil {
			return IdempotencyRecord{}, false, fmt.Errorf("wallet: redis idempotency ledger id: %w", err)
		}
		rec.LedgerTransactionID = &id
	}
	return rec, true, nil
}

// Put stores a record with ttl. A non-positive ttl uses idempotencyRetention.
func (c *RedisIdempotencyCache) Put(ctx context.Context, rec IdempotencyRecord, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = idempotencyRetention
	}
	p := redisIdempotencyPayload{
		Scope:       rec.Scope,
		Key:         rec.Key,
		Operation:   rec.Operation,
		Fingerprint: rec.Fingerprint,
		Outcome:     rec.Outcome,
	}
	if rec.LedgerTransactionID != nil {
		p.LedgerTransactionID = rec.LedgerTransactionID.String()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return c.client.Set(ctx, c.redisKey(rec.Scope, rec.Key), raw, ttl).Err()
}

// Close closes the underlying Redis client.
func (c *RedisIdempotencyCache) Close() error {
	return c.client.Close()
}
