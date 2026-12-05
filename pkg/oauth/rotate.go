package oauth

import (
	"context"
	"fmt"
	"time"
)

// refreshEarly is how long before expiry a rotating token is refreshed; refreshBackoff is how
// long to wait after a failed refresh before trying again while the token is still valid.
const (
	refreshEarly   = 5 * time.Minute
	refreshBackoff = 30 * time.Second
)

// RotatingToken is a slack.TokenSource for an app with token rotation on: access tokens
// expire after twelve hours and are refreshed with the refresh token. It refreshes five
// minutes before expiry, once for all concurrent callers.
type RotatingToken struct {
	inst      *Installer
	onRefresh func(context.Context, Token) error

	// lock is a mutex that a waiting caller can give up on when its context ends.
	lock    chan struct{}
	tok     Token
	unsaved bool      // tok came from a refresh that onRefresh has not stored yet
	retryAt time.Time // after a failed refresh, the next attempt while tok is still valid
}

// RotatingToken returns a token source starting from t (Installation.Bot or .User).
// onRefresh is called with each new token, to store it; the refresh token changes on every
// refresh, so a stored one goes stale. If onRefresh fails, Token still returns the new
// token and calls onRefresh again on each later call until it succeeds, so report the error
// from onRefresh itself. onRefresh may be nil.
func (i *Installer) RotatingToken(t *Token, onRefresh func(context.Context, Token) error) *RotatingToken {
	return &RotatingToken{inst: i, onRefresh: onRefresh, lock: make(chan struct{}, 1), tok: *t}
}

// Token returns a valid access token, refreshing it first if it expires within five
// minutes. If a refresh fails while the current token is still valid, the current token is
// returned and the refresh is tried again thirty seconds later.
func (r *RotatingToken) Token(ctx context.Context) (string, error) {
	select {
	case r.lock <- struct{}{}:
	case <-ctx.Done():
		return "", fmt.Errorf("oauth: wait for token: %w", ctx.Err())
	}
	defer func() { <-r.lock }()

	if now := r.inst.now(); r.needsRefresh(now) {
		if err := r.refreshLocked(ctx, now); err != nil {
			return "", err
		}
	}

	if r.unsaved && r.onRefresh(ctx, r.tok) == nil {
		r.unsaved = false
	}

	return r.tok.AccessToken, nil
}

func (r *RotatingToken) needsRefresh(now time.Time) bool {
	t := &r.tok
	if t.ExpiresAt.IsZero() || t.RefreshToken == "" || now.Before(t.ExpiresAt.Add(-refreshEarly)) {
		return false
	}

	return !now.Before(r.retryAt) || !now.Before(t.ExpiresAt)
}

func (r *RotatingToken) refreshLocked(ctx context.Context, now time.Time) error {
	next, err := r.inst.refresh(ctx, r.tok)
	if err != nil {
		if now.Before(r.tok.ExpiresAt) {
			r.retryAt = now.Add(refreshBackoff)

			return nil
		}

		return err
	}

	r.tok, r.unsaved, r.retryAt = next, r.onRefresh != nil, time.Time{}

	return nil
}

// Current returns the token as last refreshed.
func (r *RotatingToken) Current() Token {
	r.lock <- struct{}{}
	defer func() { <-r.lock }()

	return r.tok
}

func (i *Installer) refresh(ctx context.Context, t Token) (Token, error) { //nolint:gocritic // hugeParam: a copy keeps the caller's token unchanged
	var out accessResponse

	err := i.client.Call(ctx, "oauth.v2.access", map[string]string{
		"client_id": i.cfg.ClientID, "client_secret": i.cfg.ClientSecret,
		"grant_type": "refresh_token", "refresh_token": t.RefreshToken,
	}, &out)
	if err != nil {
		return Token{}, fmt.Errorf("oauth: refresh token: %w", err)
	}

	next := newToken(t.UserID, out.AccessToken, out.Scope, out.TokenType, out.RefreshToken, out.ExpiresIn, i.now())
	if len(next.Scopes) == 0 {
		next.Scopes = t.Scopes
	}

	if next.RefreshToken == "" {
		next.RefreshToken = t.RefreshToken
	}

	return *next, nil
}
