package wallet

import "time"

func NewServiceWithPayments(store *Store, payments PaymentCreator) *Service {
	return &Service{store: store, payments: payments}
}

type PaymentRetryPolicy = paymentRetryPolicy

func SetCreatePaymentAttemptHook(fn func(attempt int) error) func() {
	createPaymentAttemptHook = fn
	return func() { createPaymentAttemptHook = nil }
}

func SetPaymentRetryPolicyFn(fn func() PaymentRetryPolicy) func() {
	prev := paymentRetryPolicyFn
	paymentRetryPolicyFn = fn
	return func() { paymentRetryPolicyFn = prev }
}

func SetPaymentLockTimeoutOverride(d time.Duration) func() {
	prev := paymentLockTimeoutOverride
	paymentLockTimeoutOverride = d
	return func() { paymentLockTimeoutOverride = prev }
}

const PaymentMaxAttempts = paymentMaxAttempts
const PaymentDeadline = paymentDeadline
