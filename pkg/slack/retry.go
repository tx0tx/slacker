package slack

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/tx0tx/retry/pkg/retry"
)

const defaultMaxRetries = 3

// newRetryPolicy is the default policy: up to maxRetries retries of HTTP 429, each after
// exactly the Retry-After Slack sent. Nothing else is retried, because a write that failed
// in transit may still have been applied. There is no retry budget: Slack itself paces
// these retries. A Retry-After over 30 seconds ends the retry (github.com/tx0tx/retry).
func newRetryPolicy(maxRetries int, log *slog.Logger) *retry.Policy {
	return retry.New(
		retry.Name("slack"),
		retry.Attempts(max(maxRetries, 0)+1),
		retry.NoBackoff(),
		retry.NoBudget(),
		retry.If(IsRateLimited),
		retry.Slog(log),
	)
}

// IsRateLimited reports whether err is an HTTP 429 from Slack. Use it in a custom policy's
// retry.If, combined with your own predicate.
func IsRateLimited(err error) bool { return errors.Is(err, ErrRateLimited) }

// rateLimited returns the error one rate-limited attempt yields: a *RateLimitedError carrying
// Retry-After as the retry delay hint.
func rateLimited(method string, wait time.Duration) error {
	return retry.After(&RateLimitedError{Method: method, RetryAfter: wait}, wait) //nolint:wrapcheck // a hint wrapper around our own error
}

// do runs fn under p. An error from a single attempt is returned as is; after retries, the
// *retry.Exhausted says how many attempts ran and unwraps to the last error.
func do[T any](ctx context.Context, p *retry.Policy, fn func(context.Context) (T, error)) (T, error) {
	out, err := retry.DoWith(ctx, p, fn)
	if x, ok := errors.AsType[*retry.Exhausted](err); ok && x.Attempts() == 1 {
		return out, x.Last() //nolint:wrapcheck // our own attempt error, already prefixed
	}

	return out, err //nolint:wrapcheck // *retry.Exhausted unwraps to the attempt's own error
}
