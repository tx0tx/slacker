// Package slack is a Slack Web API client. Every method in the generated registry (package
// spec) can be called by name; requests are form-encoded, which every method accepts, with
// nested values sent as JSON strings as Slack documents. HTTP 429 responses are retried after
// Retry-After (github.com/tx0tx/retry), and failures come back as
// typed errors.
package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tx0tx/retry/pkg/retry"

	"github.com/tx0tx/slacker/pkg/spec"
)

const (
	defaultBaseURL = "https://slack.com/api/"
	maxBody        = 16 << 20
)

// Client calls Slack Web API methods with one token.
type Client struct {
	token      string
	tokens     TokenSource
	baseURL    string
	hc         *http.Client
	policy     *retry.Policy
	maxRetries int
	pace       *pacer
	strict     bool
	log        *slog.Logger
	userAgent  string
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL points the client at another API root (tests use an httptest server).
func WithBaseURL(u string) Option {
	return func(c *Client) { c.baseURL = strings.TrimSuffix(u, "/") + "/" }
}

// WithHTTPClient sets the HTTP client. The default has a 30 second timeout.
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.hc = hc } }

// WithMaxRetries sets how many times a rate-limited (HTTP 429) call is retried; default 3.
// It has no effect with WithRetryPolicy.
func WithMaxRetries(n int) Option { return func(c *Client) { c.maxRetries = n } }

// WithRetryPolicy replaces the default policy (retry HTTP 429 after Retry-After). The policy
// sees one attempt's error: a *RateLimitedError (with Retry-After as the delay hint), an
// *HTTPError, or a transport error. Slack's ok=false answers (*APIError) are never retried.
func WithRetryPolicy(p *retry.Policy) Option { return func(c *Client) { c.policy = p } }

// WithStrictMethods (on by default) refuses methods missing from the generated registry and
// calls that leave out a documented required argument, before any request is made.
func WithStrictMethods(strict bool) Option { return func(c *Client) { c.strict = strict } }

// WithLogger sets the logger used for retries.
func WithLogger(l *slog.Logger) Option { return func(c *Client) { c.log = l } }

// TokenSource supplies the token for each request, for tokens that change, such as rotating
// tokens (see package oauth). It must be safe for concurrent use.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// WithTokenSource takes each request's token from ts instead of the token given to New.
func WithTokenSource(ts TokenSource) Option { return func(c *Client) { c.tokens = ts } }

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option { return func(c *Client) { c.userAgent = ua } }

// New returns a client that authenticates with token (a bot, user or app-level token).
func New(token string, opts ...Option) *Client {
	c := &Client{
		token:      token,
		baseURL:    defaultBaseURL,
		hc:         &http.Client{Timeout: 30 * time.Second},
		maxRetries: defaultMaxRetries,
		pace:       newPacer(),
		strict:     true,
		log:        slog.New(slog.DiscardHandler),
		userAgent:  "slacker",
	}
	for _, o := range opts {
		o(c)
	}
	if c.policy == nil {
		c.policy = newRetryPolicy(c.maxRetries, c.log)
	}
	return c
}

// Response is the envelope every Web API response shares.
type Response struct {
	OK               bool   `json:"ok"`
	Error            string `json:"error,omitempty"`
	Warning          string `json:"warning,omitempty"`
	Needed           string `json:"needed,omitempty"`
	Provided         string `json:"provided,omitempty"`
	ResponseMetadata struct {
		NextCursor string   `json:"next_cursor,omitempty"`
		Messages   []string `json:"messages,omitempty"`
		Warnings   []string `json:"warnings,omitempty"`
	} `json:"response_metadata"`
}

// Call invokes method with args and decodes the JSON response into out (which may be nil).
// args may be url.Values, a map, or a struct; it is converted to form fields, with nested
// values JSON-encoded. The response is decoded into out even when Slack answers ok=false,
// and an *APIError is returned then.
func (c *Client) Call(ctx context.Context, method string, args, out any) error {
	form, formErr := toForm(args)
	if formErr != nil {
		return fmt.Errorf("slack: %s: %w", method, formErr)
	}
	if c.strict {
		if err := checkMethod(method, form); err != nil {
			return err
		}
	}
	body, err := c.do(ctx, method, form)
	if err != nil {
		return err
	}
	var env Response
	if err = json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("slack: %s: decode response: %w", method, err)
	}
	if out != nil {
		if err = json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("slack: %s: decode response: %w", method, err)
		}
	}
	if !env.OK {
		return &APIError{
			Method: method, Code: env.Error, Needed: env.Needed, Provided: env.Provided,
			Messages: env.ResponseMetadata.Messages, Warnings: env.ResponseMetadata.Warnings,
		}
	}
	return nil
}

func checkMethod(method string, form url.Values) error {
	m, ok := spec.LookupMethod(method)
	if !ok {
		return fmt.Errorf("slack: %q: %w", method, ErrUnknownMethod)
	}
	var missing []string
	for _, a := range m.RequiredArgs() {
		if !form.Has(a) {
			missing = append(missing, a)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("slack: %s: %w: %s", method, ErrMissingArgument, strings.Join(missing, ", "))
	}
	return nil
}

func (c *Client) do(ctx context.Context, method string, form url.Values) ([]byte, error) {
	return do(ctx, c.policy, func(ctx context.Context) ([]byte, error) { return c.attempt(ctx, method, form) })
}

// attempt waits for the method's rate-limit tier, then makes one request.
func (c *Client) attempt(ctx context.Context, method string, form url.Values) ([]byte, error) {
	if err := c.pace.wait(ctx, method); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+method, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("slack: %s: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", c.userAgent)
	token := c.token
	if c.tokens != nil {
		if token, err = c.tokens.Token(ctx); err != nil {
			return nil, fmt.Errorf("slack: %s: token: %w", method, retry.Permanent(err))
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("slack: %s: %w", method, err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, rateLimited(method, retryAfter(resp.Header))
	}
	if readErr != nil {
		return nil, fmt.Errorf("slack: %s: read response: %w", method, readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPError{Method: method, StatusCode: resp.StatusCode, Body: truncate(string(body), 512)}
	}
	return body, nil
}

// retryAfter reads Retry-After in seconds; missing or malformed means one second.
func retryAfter(h http.Header) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && s >= 0 {
		// Capped so a huge value cannot overflow; anything this long ends the retries anyway.
		return time.Duration(min(s, 3600)) * time.Second
	}
	return time.Second
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// toForm converts args into form fields: strings as they are, everything else as JSON.
func toForm(args any) (url.Values, error) {
	switch a := args.(type) {
	case nil:
		return url.Values{}, nil
	case url.Values:
		return a, nil
	case map[string]string:
		f := url.Values{}
		for k, v := range a {
			f.Set(k, v)
		}
		return f, nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("encode args: %w", err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("%w: args must encode to a JSON object", ErrBadArgs)
	}
	f := url.Values{}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := fields[k]
		if string(v) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) == nil {
			f.Set(k, s)
			continue
		}
		f.Set(k, string(v))
	}
	return f, nil
}

// Errors returned by Client.
var (
	// ErrUnknownMethod is returned in strict mode for a method not in the registry.
	ErrUnknownMethod = errors.New("unknown Web API method")
	// ErrMissingArgument is returned in strict mode when a required argument is absent.
	ErrMissingArgument = errors.New("missing required argument")
	// ErrBadArgs is returned when args cannot be turned into form fields.
	ErrBadArgs = errors.New("bad arguments")
	// ErrRateLimited is matched by *RateLimitedError.
	ErrRateLimited = errors.New("rate limited")
)

// APIError is a response with ok=false.
type APIError struct {
	Method string
	// Code is Slack's error string, e.g. "channel_not_found" or "missing_scope".
	Code string
	// Needed and Provided name scopes when Code is "missing_scope".
	Needed, Provided string
	Messages         []string
	Warnings         []string
}

func (e *APIError) Error() string {
	s := "slack: " + e.Method + ": " + e.Code
	if e.Needed != "" {
		s += " (needed " + e.Needed + ", provided " + e.Provided + ")"
	}
	if len(e.Messages) > 0 {
		s += ": " + strings.Join(e.Messages, "; ")
	}
	return s
}

// RateLimitedError is returned when retries for HTTP 429 run out.
type RateLimitedError struct {
	Method     string
	RetryAfter time.Duration
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("slack: %s: rate limited, retry after %s", e.Method, e.RetryAfter)
}

// Is reports whether target is ErrRateLimited.
func (e *RateLimitedError) Is(target error) bool { return target == ErrRateLimited }

// HTTPError is a non-200, non-429 HTTP response.
type HTTPError struct {
	Method     string
	StatusCode int
	Body       string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("slack: %s: HTTP %d: %s", e.Method, e.StatusCode, e.Body)
}
