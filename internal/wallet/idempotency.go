package wallet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/Ammarmyp/payments/internal/platform/apperr"
	"github.com/google/uuid"
)

const (
	idempotencyKeyHeader     = "Idempotency-Key"
	idempotentReplayedHeader = "Idempotent-Replayed"

	maxIdempotencyKeyLen = 255
	idempotencyRetention = 7 * 24 * time.Hour
	retentionIntervalSQL = "7 days"
	redisCacheTimeout    = 50 * time.Millisecond

	operationDeposit = "deposit"
	operationPayment = "payment"

	outcomeSuccess           = "success"
	outcomeInsufficientFunds = "insufficient_funds"
)

// Idempotency key errors (HTTP: missing/malformed → 400; reused → 422).
var (
	ErrIdempotencyKeyMissing   = apperr.New(apperr.InvalidArgument, "Idempotency-Key header is required")
	ErrIdempotencyKeyMalformed = apperr.New(apperr.InvalidArgument, "Idempotency-Key is malformed")
	ErrIdempotencyKeyReused    = apperr.NewRule("idempotency_key_reused", "Idempotency-Key was reused with different parameters")
)

// printable ASCII excluding space: IETF-style token subset commonly used by APIs.
var idempotencyKeyPattern = regexp.MustCompile(`^[!-~]+$`)

// IdempotencyRecord is a stored final outcome for one scope and key.
type IdempotencyRecord struct {
	Scope               string
	Key                 string
	Operation           string
	Fingerprint         string
	Outcome             string
	LedgerTransactionID *uuid.UUID
}

// IdempotencyCache is the optional fast path (ADR-0004). Implementations must
// never fail the request: errors are treated as misses.
type IdempotencyCache interface {
	Get(ctx context.Context, scope, key string) (IdempotencyRecord, bool, error)
	Put(ctx context.Context, rec IdempotencyRecord, ttl time.Duration) error
}

// ValidateIdempotencyKey checks length and character set. Empty is missing.
func ValidateIdempotencyKey(key string) error {
	if key == "" {
		return ErrIdempotencyKeyMissing
	}
	if utf8.RuneCountInString(key) > maxIdempotencyKeyLen {
		return ErrIdempotencyKeyMalformed
	}
	if !idempotencyKeyPattern.MatchString(key) {
		return ErrIdempotencyKeyMalformed
	}
	return nil
}

// DepositScope scopes a deposit key to the credited owned Account.
func DepositScope(accountID uuid.UUID) string {
	return operationDeposit + ":" + accountID.String()
}

// PaymentScope scopes a payment key to the source owned Account.
func PaymentScope(sourceAccountID uuid.UUID) string {
	return operationPayment + ":" + sourceAccountID.String()
}

// DepositFingerprint hashes parsed deposit parameters.
func DepositFingerprint(accountID uuid.UUID, amount int64, currency string) string {
	return fingerprint("deposit", accountID.String(), strconv.FormatInt(amount, 10), currency)
}

// PaymentFingerprint hashes parsed payment parameters.
func PaymentFingerprint(sourceID, destID uuid.UUID, amount int64, currency string) string {
	return fingerprint(
		"payment",
		sourceID.String(),
		destID.String(),
		strconv.FormatInt(amount, 10),
		currency,
	)
}

func fingerprint(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s\n", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// OutcomeIsFinal reports whether an operation error/result should be recorded.
func OutcomeIsFinal(outcome string) bool {
	switch outcome {
	case outcomeSuccess, outcomeInsufficientFunds:
		return true
	default:
		return false
	}
}

// replayedError marks a domain error that came from an idempotent replay.
type replayedError struct {
	err error
}

func (e *replayedError) Error() string {
	if e == nil || e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *replayedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// IsReplayed reports whether err (or a successful result flag) is an idempotent replay.
func IsReplayed(err error) bool {
	var r *replayedError
	return errors.As(err, &r)
}

func asReplayed(err error) error {
	if err == nil {
		return nil
	}
	return &replayedError{err: err}
}
