package postgres

import "errors"

// ErrOutcomeUnknown means COMMIT was sent and the failure does not prove abort.
var ErrOutcomeUnknown = errors.New("postgres: transaction outcome unknown")
