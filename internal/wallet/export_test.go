package wallet

// PaymentRetryPolicy is the Payment retry policy for tests.
type PaymentRetryPolicy = paymentRetryPolicy

// SetCreatePaymentAttemptHook injects a per-attempt fault for tests. A non-nil
// error fails that attempt without running the database transaction. Returns
// a restore function.
func SetCreatePaymentAttemptHook(fn func(attempt int) error) func() {
	createPaymentAttemptHook = fn
	return func() { createPaymentAttemptHook = nil }
}

// SetPaymentRetryPolicyFn overrides the Payment retry policy factory for tests.
// Returns a restore function.
func SetPaymentRetryPolicyFn(fn func() PaymentRetryPolicy) func() {
	prev := paymentRetryPolicyFn
	paymentRetryPolicyFn = fn
	return func() { paymentRetryPolicyFn = prev }
}

// PaymentMaxAttempts exposes the ADR-0003 attempt budget for tests.
const PaymentMaxAttempts = paymentMaxAttempts
