package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tx0tx/slacker/pkg/blockkit"

	"github.com/tx0tx/retry/pkg/retry"
)

// ErrWebhookURL is returned for a webhook URL that is not an absolute https URL.
var ErrWebhookURL = errors.New("webhook URL must be an absolute https URL")

// WebhookMessage is the body an incoming webhook accepts.
type WebhookMessage struct {
	Text            string          `json:"text,omitempty"`
	Blocks          blockkit.Blocks `json:"blocks,omitempty"`
	ThreadTS        string          `json:"thread_ts,omitempty"`
	ResponseType    string          `json:"response_type,omitempty"`
	ReplaceOriginal bool            `json:"replace_original,omitempty"`
	DeleteOriginal  bool            `json:"delete_original,omitempty"`
}

// Webhook sends messages to one incoming webhook (or an interaction's response_url).
type Webhook struct {
	url        string
	hc         *http.Client
	policy     *retry.Policy
	maxRetries int
}

// WebhookOption configures a Webhook.
type WebhookOption func(*Webhook)

// WithWebhookHTTPClient sets the HTTP client. The default has a 30 second timeout.
func WithWebhookHTTPClient(hc *http.Client) WebhookOption { return func(w *Webhook) { w.hc = hc } }

// WithWebhookMaxRetries sets how many times an HTTP 429 is retried; default 3. It has no
// effect with WithWebhookRetryPolicy.
func WithWebhookMaxRetries(n int) WebhookOption {
	return func(w *Webhook) { w.maxRetries = n }
}

// WithWebhookRetryPolicy replaces the default policy (retry HTTP 429 after Retry-After). The
// policy sees a *RateLimitedError, a *WebhookError or a transport error.
func WithWebhookRetryPolicy(p *retry.Policy) WebhookOption {
	return func(w *Webhook) { w.policy = p }
}

// NewWebhook returns a sender for rawURL, which must be an absolute https URL. The URL is a
// secret: anyone holding it can post to the channel.
func NewWebhook(rawURL string, opts ...WebhookOption) (*Webhook, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, ErrWebhookURL
	}
	w := &Webhook{url: rawURL, hc: &http.Client{Timeout: 30 * time.Second}, maxRetries: defaultMaxRetries}
	for _, o := range opts {
		o(w)
	}
	if w.policy == nil {
		w.policy = newRetryPolicy(w.maxRetries, slog.New(slog.DiscardHandler))
	}
	return w, nil
}

// WebhookError is a refusal from the webhook endpoint, e.g. "invalid_payload" or "no_text".
type WebhookError struct {
	StatusCode int
	Code       string
}

func (e *WebhookError) Error() string {
	return fmt.Sprintf("slack: webhook: HTTP %d: %s", e.StatusCode, e.Code)
}

// Send validates the blocks and posts msg. Slack answers "ok" on success and an error code
// with a 4xx status otherwise; 429 is retried after Retry-After.
func (w *Webhook) Send(ctx context.Context, msg *WebhookMessage) error {
	if len(msg.Blocks) > 0 {
		if err := blockkit.ValidateBlocks(blockkit.SurfaceMessage, msg.Blocks); err != nil {
			return fmt.Errorf("slack: webhook: %w", err)
		}
	}
	body, encErr := json.Marshal(msg)
	if encErr != nil {
		return fmt.Errorf("slack: webhook: encode: %w", encErr)
	}
	_, err := do(ctx, w.policy, func(ctx context.Context) (struct{}, error) {
		status, wait, text, err := w.post(ctx, body)
		switch {
		case err != nil:
			return struct{}{}, err
		case status == http.StatusTooManyRequests:
			return struct{}{}, rateLimited("webhook", wait)
		case status != http.StatusOK:
			return struct{}{}, &WebhookError{StatusCode: status, Code: text}
		default:
			return struct{}{}, nil
		}
	})
	return err
}

// post sends one request and returns its status, Retry-After and trimmed body.
func (w *Webhook) post(ctx context.Context, body []byte) (int, time.Duration, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
	if err != nil {
		return 0, 0, "", fmt.Errorf("slack: webhook: %w", redactURL(err))
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := w.hc.Do(req)
	if err != nil {
		return 0, 0, "", fmt.Errorf("slack: webhook: %w", redactURL(err))
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return 0, 0, "", fmt.Errorf("slack: webhook: read response: %w", err)
	}
	return resp.StatusCode, retryAfter(resp.Header), strings.TrimSpace(string(text)), nil
}

// redactURL drops the URL (which carries the webhook secret) from transport errors.
func redactURL(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}
