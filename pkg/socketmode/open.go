package socketmode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrHTTPStatus wraps a non-200 response from apps.connections.open.
	ErrHTTPStatus = errors.New("socketmode: unexpected HTTP status")
	// ErrRateLimited wraps an HTTP 429 from apps.connections.open.
	ErrRateLimited = errors.New("socketmode: rate limited")
	// ErrNoURL means Slack reported success without a websocket URL.
	ErrNoURL = errors.New("socketmode: no websocket URL in response")

	// errConnectionEnded is why a connection that Slack did not ask to cycle is
	// followed by a backoff.
	errConnectionEnded = errors.New("socketmode: connection ended")
)

// APIError is an error code returned by apps.connections.open.
type APIError struct {
	Code string
}

// Error implements error.
func (e *APIError) Error() string { return "socketmode: slack API error: " + e.Code }

// Fatal reports whether retrying cannot help: the token or app must change.
func (e *APIError) Fatal() bool {
	switch e.Code {
	case "invalid_auth", "not_allowed_token_type", "missing_scope", "not_authed", "account_inactive":
		return true
	default:
		return false
	}
}

type openResponse struct {
	OK    bool   `json:"ok"`
	URL   string `json:"url"`
	Error string `json:"error"`
}

// openConnection calls apps.connections.open. A positive retryAfter is Slack's
// requested wait after an HTTP 429.
func (c *Client) openConnection(ctx context.Context) (string, time.Duration, error) {
	endpoint := strings.TrimRight(c.apiURL, "/") + "/apps.connections.open"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, http.NoBody)
	if err != nil {
		return "", 0, fmt.Errorf("socketmode: build request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.appToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpc.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("socketmode: apps.connections.open: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusTooManyRequests {
		var wait time.Duration
		if secs, convErr := strconv.Atoi(resp.Header.Get("Retry-After")); convErr == nil && secs > 0 {
			wait = time.Duration(secs) * time.Second
		}

		return "", wait, ErrRateLimited
	}

	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("%w: %d", ErrHTTPStatus, resp.StatusCode)
	}

	var or openResponse
	if decErr := json.NewDecoder(resp.Body).Decode(&or); decErr != nil {
		return "", 0, fmt.Errorf("socketmode: decode apps.connections.open: %w", decErr)
	}

	if !or.OK {
		return "", 0, &APIError{Code: or.Error}
	}

	if or.URL == "" {
		return "", 0, ErrNoURL
	}

	return or.URL, 0, nil
}
