package contract

import "time"

// ModelRetryPolicy retries only explicit rate-limit or overload rejections before
// a stream exists. It applies to ordinary and compaction-summary requests alike.
// Each attempt consumes the Run's request and input budgets before dispatch.
// Providers and openers must send at most one external generation request per
// call; internal retries would bypass this accounting. A retryable rejection
// must return a nil stream and leave no request in flight.
type ModelRetryPolicy struct {
	// MaxAttempts includes the first request. Zero and one disable retries.
	// The supported range is 0..10.
	MaxAttempts uint32
	// InitialBackoff doubles between retries, capped by MaxBackoff.
	// Enabled retries require 0 < InitialBackoff <= MaxBackoff <= one minute.
	// Both must be zero when retries are disabled.
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}
