package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

const (
	defaultHandlerTimeout = 5 * time.Minute
	defaultMaxConcurrency = 64
	defaultDedupTTL       = 10 * time.Minute
)

// ErrShuttingDown is returned for payloads that arrive after Shutdown began.
// The HTTP handler answers it with 503, so Slack delivers the payload again later.
var ErrShuttingDown = errors.New("events: router is shutting down")

// WithHandlerTimeout bounds how long a background handler may run; default 5 minutes.
func WithHandlerTimeout(d time.Duration) RouterOption {
	return func(r *Router) { r.timeout = d }
}

// WithMaxConcurrency caps how many background handlers run at once; default 64.
// A payload that finds every slot taken waits for one, up to its own deadline.
func WithMaxConcurrency(n int) RouterOption {
	return func(r *Router) { r.sem = make(chan struct{}, max(n, 1)) }
}

// WithDedup sets the store that drops Events API deliveries whose event_id was
// already seen; default NewMemoryDedup(10 * time.Minute). WithDedup(nil) turns it off.
func WithDedup(d Dedup) RouterOption {
	return func(r *Router) { r.dedup = d }
}

// WithOnError sets the function called with each background handler error,
// after it is logged. Use it for metrics or alerting.
func WithOnError(fn func(ctx context.Context, err error)) RouterOption {
	return func(r *Router) { r.onError = fn }
}

// Retry describes a redelivery: Slack sets it when an earlier attempt was not
// acknowledged in time or failed. Num is 0 on the first delivery.
type Retry struct {
	Num    int
	Reason string
}

type retryKey struct{}

// ContextWithRetry returns ctx carrying the delivery's retry information, for
// transports to pass to the Handle methods. The router copies it into
// EventCallback.Retry.
func ContextWithRetry(ctx context.Context, r Retry) context.Context {
	return context.WithValue(ctx, retryKey{}, r)
}

func retryFrom(ctx context.Context) Retry {
	if r, ok := ctx.Value(retryKey{}).(Retry); ok {
		return r
	}

	return Retry{}
}

// Dedup remembers keys. Seen reports whether key was seen before and records it.
type Dedup interface {
	Seen(ctx context.Context, key string) (bool, error)
}

// MemoryDedup is an in-process Dedup that forgets keys after a TTL. Use a
// shared store instead when several processes serve the same app.
type MemoryDedup struct {
	ttl time.Duration
	now func() time.Time

	mu        sync.Mutex
	seen      map[string]time.Time
	lastSweep time.Time
}

// NewMemoryDedup returns a MemoryDedup that remembers each key for ttl.
func NewMemoryDedup(ttl time.Duration) *MemoryDedup {
	return &MemoryDedup{ttl: ttl, now: time.Now, seen: map[string]time.Time{}}
}

// Seen reports whether key was recorded within the TTL, and records it.
func (d *MemoryDedup) Seen(_ context.Context, key string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := d.now()
	if now.Sub(d.lastSweep) >= d.ttl {
		for k, at := range d.seen {
			if now.Sub(at) >= d.ttl {
				delete(d.seen, k)
			}
		}

		d.lastSweep = now
	}

	if at, ok := d.seen[key]; ok && now.Sub(at) < d.ttl {
		return true, nil
	}

	d.seen[key] = now

	return false, nil
}

// background runs fn after the caller has been answered. The handler's context
// keeps the payload's values but not its cancellation, ends after the handler
// timeout, and is cancelled when Shutdown gives up waiting.
func (r *Router) background(ctx context.Context, what string, fn func(context.Context) error) error {
	if err := r.reserve(ctx, what); err != nil {
		return err
	}

	r.launch(ctx, what, fn)

	return nil
}

// reserve takes a handler slot and registers the handler with Shutdown. Every
// successful reserve is followed by launch or release.
func (r *Router) reserve(ctx context.Context, what string) error {
	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("events: %s: waiting for a handler slot: %w", what, ctx.Err())
	}

	r.bgMu.Lock()
	if r.closing {
		r.bgMu.Unlock()
		<-r.sem

		return ErrShuttingDown
	}

	r.wg.Add(1)
	r.bgMu.Unlock()

	return nil
}

func (r *Router) release() {
	<-r.sem
	r.wg.Done()
}

func (r *Router) launch(ctx context.Context, what string, fn func(context.Context) error) {
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.timeout)
	stop := context.AfterFunc(r.stopCtx, cancel)

	go func() {
		defer r.release()
		defer cancel()
		defer stop()

		if err := runRecovered(hctx, fn); err != nil {
			// The handler's context may have timed out or been cancelled; the report still runs.
			r.reportError(context.WithoutCancel(hctx), fmt.Errorf("%s: %w", what, err))
		}
	}()
}

func runRecovered(ctx context.Context, fn func(context.Context) error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("handler panicked: %v\n%s", p, debug.Stack()) //nolint:err113 // carries the panic value
		}
	}()

	return fn(ctx)
}

func (r *Router) reportError(ctx context.Context, err error) {
	r.log.ErrorContext(ctx, "slack handler failed", slog.Any("error", err))

	if r.onError == nil {
		return
	}

	defer func() {
		if p := recover(); p != nil {
			r.log.ErrorContext(ctx, "slack OnError hook panicked", slog.Any("panic", p))
		}
	}()

	r.onError(ctx, err)
}

// Shutdown stops accepting payloads and waits for background handlers to
// finish. If ctx ends first, it cancels their contexts and returns ctx's error
// without waiting further.
func (r *Router) Shutdown(ctx context.Context) error {
	r.bgMu.Lock()
	r.closing = true
	r.bgMu.Unlock()

	done := make(chan struct{})

	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		r.stopAll()

		return fmt.Errorf("events: shutdown: %w", ctx.Err())
	}
}
