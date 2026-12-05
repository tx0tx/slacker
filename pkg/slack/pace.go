package slack

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/tx0tx/slacker/pkg/spec"
)

// tierPerMinute is Slack's documented calls per minute per method for each tier. Tier 5
// marks methods with special limits (chat.postMessage, auth.test, ...), which are not paced.
var tierPerMinute = map[string]float64{"t1": 1, "t2": 20, "t3": 50, "t4": 100}

// pacer keeps one token bucket per method, sized to the method's tier: a full minute's
// quota may go at once, and later calls wait for the bucket to refill. Slack counts limits
// per app and workspace, so one pacer belongs to one token.
type pacer struct {
	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	perSec float64
	burst  float64
	tokens float64
	last   time.Time
}

// WithoutPacing turns off pacing by rate-limit tier. Pacing is on by default: each method
// may make its tier's per-minute quota of calls at once, then waits for the quota to refill,
// so a busy loop slows down instead of collecting HTTP 429s.
func WithoutPacing() Option { return func(c *Client) { c.pace = nil } }

func newPacer() *pacer { return &pacer{buckets: map[string]*bucket{}} }

// wait blocks until method may be called, or ctx ends.
func (p *pacer) wait(ctx context.Context, method string) error {
	if p == nil {
		return nil
	}

	delay, ok := p.reserve(method)
	if !ok || delay <= 0 {
		return nil
	}

	t := time.NewTimer(delay)
	defer t.Stop()

	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		p.refund(method)

		return fmt.Errorf("slack: %s: waiting for rate-limit tier: %w", method, ctx.Err())
	}
}

// reserve takes a token for method and returns how long to wait for it; ok is false for
// methods that are not paced.
func (p *pacer) reserve(method string) (time.Duration, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	b, ok := p.buckets[method]
	if !ok {
		m, known := spec.LookupMethod(method)
		perMin, paced := tierPerMinute[m.RateLimit]

		if !known || !paced {
			return 0, false
		}

		b = &bucket{perSec: perMin / 60, burst: perMin, tokens: perMin, last: time.Now()}
		p.buckets[method] = b
	}

	now := time.Now()
	b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.perSec)
	b.last = now
	b.tokens--

	if b.tokens >= 0 {
		return 0, true
	}

	return time.Duration(-b.tokens / b.perSec * float64(time.Second)), true
}

func (p *pacer) refund(method string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if b, ok := p.buckets[method]; ok {
		b.tokens = min(b.burst, b.tokens+1)
	}
}
