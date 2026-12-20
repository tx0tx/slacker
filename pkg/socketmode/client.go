// Package socketmode runs a Slack app over Socket Mode: it opens a websocket
// with an app-level token, hands each envelope to a Dispatcher and acknowledges
// it, reconnecting whenever the connection ends.
package socketmode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/tx0tx/retry/pkg/retry"

	"github.com/tx0tx/slacker/pkg/events"
)

const (
	defaultAPIURL      = "https://slack.com/api/"
	defaultHTTPTimeout = 10 * time.Second
	defaultMinBackoff  = time.Second
	defaultMaxBackoff  = 30 * time.Second
	stableAfter        = time.Minute
	defaultConcurrency = 10
	defaultIdleTimeout = 2 * time.Minute
	dialTimeout        = 10 * time.Second
	writeTimeout       = 10 * time.Second
	readLimit          = 4 << 20
)

// Dispatcher handles the payloads carried by Socket Mode envelopes. A returned
// body is sent back as the acknowledgement payload when Slack accepts one.
// *events.Router satisfies it.
type Dispatcher interface {
	HandleEventsAPI(ctx context.Context, payload []byte) ([]byte, error)
	HandleInteraction(ctx context.Context, payload []byte) ([]byte, error)
	HandleSlashCommand(ctx context.Context, cmd *events.SlashCommand) ([]byte, error)
}

// Client is a Socket Mode connection manager.
type Client struct {
	appToken    string
	d           Dispatcher
	apiURL      string
	httpc       *http.Client
	minBackoff  time.Duration
	maxBackoff  time.Duration
	log         *slog.Logger
	maxConc     int
	debug       bool
	idleTimeout time.Duration

	sem chan struct{}
	wg  sync.WaitGroup
}

// Option configures a Client.
type Option func(*Client)

// WithAPIURL sets the Web API base URL (default https://slack.com/api/).
func WithAPIURL(u string) Option { return func(c *Client) { c.apiURL = u } }

// WithHTTPClient sets the client used for apps.connections.open.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.httpc = h } }

// WithBackoff sets the reconnect delay bounds (exponential, full jitter). A
// minimum of zero or less reconnects without waiting.
func WithBackoff(minDelay, maxDelay time.Duration) Option {
	return func(c *Client) { c.minBackoff, c.maxBackoff = minDelay, maxDelay }
}

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option { return func(c *Client) { c.log = l } }

// WithMaxConcurrency bounds how many envelopes are handled at once.
func WithMaxConcurrency(n int) Option { return func(c *Client) { c.maxConc = n } }

// WithDebugReconnects asks Slack to cycle the connection often, to exercise reconnect logic.
func WithDebugReconnects(on bool) Option { return func(c *Client) { c.debug = on } }

// New returns a Client for an app-level token (xapp-...).
func New(appToken string, d Dispatcher, opts ...Option) *Client {
	c := &Client{
		appToken:    appToken,
		d:           d,
		apiURL:      defaultAPIURL,
		httpc:       &http.Client{Timeout: defaultHTTPTimeout},
		minBackoff:  defaultMinBackoff,
		maxBackoff:  defaultMaxBackoff,
		log:         slog.New(slog.DiscardHandler),
		maxConc:     defaultConcurrency,
		idleTimeout: defaultIdleTimeout,
	}
	for _, o := range opts {
		o(c)
	}

	if c.maxConc < 1 {
		c.maxConc = 1
	}

	c.sem = make(chan struct{}, c.maxConc)

	return c
}

// envelope is a Socket Mode message from Slack.
type envelope struct {
	EnvelopeID             string          `json:"envelope_id"`
	Type                   string          `json:"type"`
	Payload                json.RawMessage `json:"payload"`
	AcceptsResponsePayload bool            `json:"accepts_response_payload"`
	RetryAttempt           int             `json:"retry_attempt"`
	RetryReason            string          `json:"retry_reason"`
	Reason                 string          `json:"reason"`
	NumConnections         int             `json:"num_connections"`
}

type ack struct {
	EnvelopeID string          `json:"envelope_id"`
	Payload    json.RawMessage `json:"payload,omitempty"`
}

// Run keeps a Socket Mode connection alive until ctx is done, then waits for
// in-flight handlers and returns ctx.Err(). It returns early only with an
// *APIError for a credential problem that retrying cannot fix.
//
// Reconnects wait with exponential backoff and full jitter (see WithBackoff),
// at least as long as Slack's Retry-After, using github.com/tx0tx/retry. A
// connection that stayed up for stableAfter resets the backoff.
func (c *Client) Run(ctx context.Context) error {
	defer c.wg.Wait()

	err := retry.Forever(ctx, c.connect, c.backoff(), retry.StableAfter(stableAfter))
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		return apiErr
	}

	return err //nolint:wrapcheck // callers compare against the context's own error
}

// backoff is the reconnect wait: none when the minimum is not positive.
func (c *Client) backoff() retry.Option {
	if c.minBackoff <= 0 {
		return retry.NoBackoff()
	}

	return retry.Backoff(c.minBackoff, max(c.maxBackoff, c.minBackoff))
}

// connect opens a connection and serves it, reconnecting at once while Slack
// asks for that. It returns the error that ended the last attempt, marked with
// Slack's Retry-After, or marked permanent for a credential problem.
func (c *Client) connect(ctx context.Context) error {
	for {
		wsURL, retryAfter, err := c.openConnection(ctx)
		if err != nil {
			if apiErr, ok := errors.AsType[*APIError](err); ok && apiErr.Fatal() {
				return retry.Permanent(err) //nolint:wrapcheck // a mark on our own error
			}

			c.log.WarnContext(ctx, "socket mode: open connection failed", slog.Any("error", err))

			return retry.After(err, retryAfter) //nolint:wrapcheck // a hint wrapper around our own error
		}

		if !c.session(ctx, wsURL) {
			return errConnectionEnded
		}
	}
}

// session runs one websocket connection until it ends. It reports whether
// Slack asked for a reconnect, which should follow without a wait.
func (c *Client) session(ctx context.Context, wsURL string) bool {
	if c.debug {
		wsURL += "&debug_reconnects=true"
	}

	dialCtx, cancelDial := context.WithTimeout(ctx, dialTimeout)
	conn, resp, err := websocket.Dial(dialCtx, wsURL, nil)

	cancelDial()

	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	if err != nil {
		c.log.WarnContext(ctx, "socket mode: dial failed", slog.Any("error", err))

		return false
	}

	conn.SetReadLimit(readLimit)

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer conn.CloseNow() //nolint:errcheck // best effort on teardown

	var activity atomic.Int64

	activity.Store(time.Now().UnixNano())

	go c.watchdog(sctx, cancel, conn, &activity)

	w := &writer{conn: conn}

	for {
		_, data, rerr := conn.Read(sctx)
		if rerr != nil {
			if ctx.Err() == nil {
				c.log.WarnContext(ctx, "socket mode: read failed", slog.Any("error", rerr))
			}

			return false
		}

		activity.Store(time.Now().UnixNano())

		var env envelope
		if uerr := json.Unmarshal(data, &env); uerr != nil {
			c.log.WarnContext(ctx, "socket mode: undecodable message", slog.Any("error", uerr))

			continue
		}

		switch env.Type {
		case "hello": // the link works; nothing to answer
			c.log.InfoContext(ctx, "socket mode: connected", slog.Int("num_connections", env.NumConnections))
		case "disconnect":
			c.log.InfoContext(ctx, "socket mode: disconnect requested", slog.String("reason", env.Reason))

			return true
		default:
			c.spawn(ctx, w, &env)
		}
	}
}

// watchdog pings the peer and cancels the session when nothing has been heard
// for the idle timeout. Pongs count as activity.
func (c *Client) watchdog(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, activity *atomic.Int64) {
	tick := time.NewTicker(max(c.idleTimeout/4, time.Millisecond))
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}

		pctx, pcancel := context.WithTimeout(ctx, max(c.idleTimeout/2, time.Millisecond))
		if err := conn.Ping(pctx); err == nil {
			activity.Store(time.Now().UnixNano())
		}

		pcancel()

		if time.Since(time.Unix(0, activity.Load())) > c.idleTimeout {
			c.log.WarnContext(ctx, "socket mode: connection idle, reconnecting")
			cancel()

			return
		}
	}
}

// writer serialises writes to one connection.
type writer struct {
	mu   sync.Mutex
	conn *websocket.Conn
}

func (w *writer) send(ctx context.Context, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("socketmode: encode ack: %w", err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()

	if werr := w.conn.Write(wctx, websocket.MessageText, data); werr != nil {
		return fmt.Errorf("socketmode: write ack: %w", werr)
	}

	return nil
}

// spawn handles one envelope on its own goroutine, bounded by the semaphore.
func (c *Client) spawn(ctx context.Context, w *writer, env *envelope) {
	c.wg.Go(func() {
		select {
		case c.sem <- struct{}{}:
			defer func() { <-c.sem }()
		case <-ctx.Done():
			return
		}

		c.handle(ctx, w, env)
	})
}

func (c *Client) handle(ctx context.Context, w *writer, env *envelope) {
	var (
		body []byte
		err  error
	)

	func() {
		defer func() {
			if p := recover(); p != nil {
				c.log.ErrorContext(ctx, "socket mode: handler panicked", slog.Any("panic", p))
			}
		}()

		body, err = c.dispatch(ctx, env)
	}()

	switch {
	case err == nil:
	case errors.Is(err, events.ErrNoHandler):
		c.log.DebugContext(ctx, "socket mode: no handler", slog.String("type", env.Type))
	default:
		c.log.ErrorContext(ctx, "socket mode: handler failed", slog.String("type", env.Type), slog.Any("error", err))
	}

	if env.EnvelopeID == "" {
		return
	}

	a := ack{EnvelopeID: env.EnvelopeID}
	if env.AcceptsResponsePayload && len(body) > 0 && err == nil {
		a.Payload = body
	}

	if werr := w.send(ctx, a); werr != nil {
		c.log.WarnContext(ctx, "socket mode: ack failed", slog.String("envelope_id", env.EnvelopeID), slog.Any("error", werr))
	}
}

func (c *Client) dispatch(ctx context.Context, env *envelope) ([]byte, error) {
	ctx = events.ContextWithRetry(ctx, events.Retry{Num: env.RetryAttempt, Reason: env.RetryReason})

	switch env.Type {
	case "events_api":
		return c.d.HandleEventsAPI(ctx, env.Payload) //nolint:wrapcheck // passed through unchanged
	case "interactive":
		return c.d.HandleInteraction(ctx, env.Payload) //nolint:wrapcheck // passed through unchanged
	case "slash_commands":
		var cmd events.SlashCommand
		if err := json.Unmarshal(env.Payload, &cmd); err != nil {
			return nil, fmt.Errorf("%w: slash command: %w", events.ErrMalformed, err)
		}

		return c.d.HandleSlashCommand(ctx, &cmd) //nolint:wrapcheck // passed through unchanged
	default:
		return nil, fmt.Errorf("%w: envelope type %q", events.ErrNoHandler, env.Type)
	}
}
