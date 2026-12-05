// Package oauth installs a Slack app into a workspace with OAuth v2 and keeps rotating
// tokens fresh.
//
//	bot, user, _ := a.Scopes()
//	inst := oauth.New(oauth.Config{
//		ClientID: id, ClientSecret: secret, RedirectURL: "https://example.com/slack/oauth",
//		BotScopes: bot, UserScopes: user,
//	}, func(ctx context.Context, in *oauth.Installation) error { return save(ctx, in) })
//	http.Handle("/slack/install", inst.InstallHandler())
//	http.Handle("/slack/oauth", inst.CallbackHandler())
//
// With token rotation on (app.TokenRotation), give the client a rotating token:
//
//	c := slack.New("", slack.WithTokenSource(inst.RotatingToken(in.Bot, saveToken)))
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tx0tx/slacker/pkg/slack"
)

const (
	defaultAuthorizeURL = "https://slack.com/oauth/v2/authorize"
	stateCookie         = "slack_oauth_state"
	stateTTL            = 10 * time.Minute
	// installTimeout bounds the code exchange and onInstall, which outlive the browser request:
	// the code is single-use, so a closed tab must not lose the tokens.
	installTimeout = time.Minute
)

var (
	// ErrState means the callback's state did not match the installing browser's cookie:
	// the flow was not started here, took longer than ten minutes, or was forged.
	ErrState = errors.New("oauth: state mismatch")
	// ErrDenied means the user cancelled the install; Slack sends error=access_denied.
	ErrDenied = errors.New("oauth: install denied")
	// ErrNoCode means the callback carried neither a code nor an error.
	ErrNoCode = errors.New("oauth: callback without code")
)

// Config is the app's OAuth configuration from its settings page.
type Config struct {
	ClientID     string
	ClientSecret string
	// RedirectURL must be one of the app's redirect URLs (app.RedirectURLs).
	RedirectURL string
	// BotScopes and UserScopes are requested at install; app.App.Scopes returns both.
	BotScopes  []string
	UserScopes []string
}

// Token is one access token from an install or a refresh.
type Token struct {
	// UserID is the bot user (bot tokens) or the installing user (user tokens).
	UserID      string   `json:"user_id"`
	AccessToken string   `json:"access_token"`
	Scopes      []string `json:"scopes"`
	TokenType   string   `json:"token_type"`
	// RefreshToken and ExpiresAt are set when token rotation is on.
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitzero"`
}

// Installation is the result of one install: who installed the app where, and its tokens.
type Installation struct {
	AppID               string `json:"app_id"`
	TeamID              string `json:"team_id,omitempty"`
	TeamName            string `json:"team_name,omitempty"`
	EnterpriseID        string `json:"enterprise_id,omitempty"`
	EnterpriseName      string `json:"enterprise_name,omitempty"`
	IsEnterpriseInstall bool   `json:"is_enterprise_install"`
	// Bot is set when bot scopes were granted; User when user scopes were.
	Bot  *Token `json:"bot,omitempty"`
	User *Token `json:"user,omitempty"`
	// IncomingWebhook is set when the app requested incoming-webhook.
	IncomingWebhook *IncomingWebhook `json:"incoming_webhook,omitempty"`
}

// IncomingWebhook is the webhook created by an install with the incoming-webhook scope.
type IncomingWebhook struct {
	Channel          string `json:"channel"`
	ChannelID        string `json:"channel_id"`
	ConfigurationURL string `json:"configuration_url"`
	URL              string `json:"url"`
}

// Installer runs the install flow.
type Installer struct {
	cfg          Config
	onInstall    func(context.Context, *Installation) error
	client       *slack.Client
	authorizeURL string
	success      func(http.ResponseWriter, *http.Request, *Installation)
	failure      func(http.ResponseWriter, *http.Request, error)
	now          func() time.Time
}

// Option configures an Installer.
type Option func(*Installer)

// WithSlackClient sets the unauthenticated client used for oauth.v2.access.
func WithSlackClient(c *slack.Client) Option { return func(i *Installer) { i.client = c } }

// WithAuthorizeURL replaces https://slack.com/oauth/v2/authorize (for tests, or GovSlack).
func WithAuthorizeURL(u string) Option { return func(i *Installer) { i.authorizeURL = u } }

// WithSuccess replaces the page shown after a successful install, for example to redirect
// to the app in Slack (slack://app?team=...&id=...).
func WithSuccess(fn func(http.ResponseWriter, *http.Request, *Installation)) Option {
	return func(i *Installer) { i.success = fn }
}

// WithFailure replaces the page shown when an install fails.
func WithFailure(fn func(http.ResponseWriter, *http.Request, error)) Option {
	return func(i *Installer) { i.failure = fn }
}

// New returns an Installer. onInstall is called with every completed install; store the
// installation there. An error from it fails the install.
func New(cfg Config, onInstall func(context.Context, *Installation) error, opts ...Option) *Installer { //nolint:gocritic // hugeParam: built once at startup
	i := &Installer{
		cfg:          cfg,
		onInstall:    onInstall,
		client:       slack.New(""),
		authorizeURL: defaultAuthorizeURL,
		success:      defaultSuccess,
		failure:      defaultFailure,
		now:          time.Now,
	}
	for _, o := range opts {
		o(i)
	}

	return i
}

// AuthorizeURL returns the Slack URL that starts an install with state.
func (i *Installer) AuthorizeURL(state string) string {
	q := url.Values{"client_id": {i.cfg.ClientID}, "state": {state}}
	if len(i.cfg.BotScopes) > 0 {
		q.Set("scope", strings.Join(i.cfg.BotScopes, ","))
	}

	if len(i.cfg.UserScopes) > 0 {
		q.Set("user_scope", strings.Join(i.cfg.UserScopes, ","))
	}

	if i.cfg.RedirectURL != "" {
		q.Set("redirect_uri", i.cfg.RedirectURL)
	}

	return i.authorizeURL + "?" + q.Encode()
}

// InstallHandler starts an install: it binds a random state to the browser with a
// short-lived cookie and redirects to Slack.
func (i *Installer) InstallHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := rand.Text()
		http.SetCookie(w, &http.Cookie{
			Name: stateCookie, Value: state, Path: "/", MaxAge: int(stateTTL / time.Second),
			HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
		})
		http.Redirect(w, r, i.AuthorizeURL(state), http.StatusFound)
	})
}

// CallbackHandler finishes an install at the redirect URL: it checks the state against the
// cookie, exchanges the code for tokens, and calls onInstall.
func (i *Installer) CallbackHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{
			Name: stateCookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
		})

		in, err := i.callback(r)
		if err != nil {
			i.failure(w, r, err)

			return
		}

		i.success(w, r, in)
	})
}

func (i *Installer) callback(r *http.Request) (*Installation, error) {
	q := r.URL.Query()

	c, err := r.Cookie(stateCookie)
	if err != nil || q.Get("state") == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(q.Get("state"))) != 1 {
		return nil, ErrState
	}

	if e := q.Get("error"); e != "" {
		return nil, fmt.Errorf("%w: %s", ErrDenied, e)
	}

	code := q.Get("code")
	if code == "" {
		return nil, ErrNoCode
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), installTimeout)
	defer cancel()

	in, err := i.Exchange(ctx, code)
	if err != nil {
		return nil, err
	}

	if err = i.onInstall(ctx, in); err != nil {
		return nil, fmt.Errorf("oauth: store installation: %w", err)
	}

	return in, nil
}

type accessResponse struct {
	slack.Response
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
	BotUserID    string `json:"bot_user_id"`
	AppID        string `json:"app_id"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Team         *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"team"`
	Enterprise *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"enterprise"`
	IsEnterpriseInstall bool `json:"is_enterprise_install"`
	AuthedUser          struct {
		ID           string `json:"id"`
		Scope        string `json:"scope"`
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	} `json:"authed_user"`
	IncomingWebhook *IncomingWebhook `json:"incoming_webhook"`
}

// Exchange trades an authorization code for an Installation (oauth.v2.access).
func (i *Installer) Exchange(ctx context.Context, code string) (*Installation, error) {
	args := map[string]string{"client_id": i.cfg.ClientID, "client_secret": i.cfg.ClientSecret, "code": code}
	if i.cfg.RedirectURL != "" {
		args["redirect_uri"] = i.cfg.RedirectURL
	}

	var out accessResponse
	if err := i.client.Call(ctx, "oauth.v2.access", args, &out); err != nil {
		return nil, fmt.Errorf("oauth: exchange code: %w", err)
	}

	now := i.now()
	in := &Installation{
		AppID:               out.AppID,
		IsEnterpriseInstall: out.IsEnterpriseInstall,
		IncomingWebhook:     out.IncomingWebhook,
	}

	if out.Team != nil {
		in.TeamID, in.TeamName = out.Team.ID, out.Team.Name
	}

	if out.Enterprise != nil {
		in.EnterpriseID, in.EnterpriseName = out.Enterprise.ID, out.Enterprise.Name
	}

	if out.AccessToken != "" {
		in.Bot = newToken(out.BotUserID, out.AccessToken, out.Scope, out.TokenType, out.RefreshToken, out.ExpiresIn, now)
	}

	if u := out.AuthedUser; u.AccessToken != "" {
		in.User = newToken(u.ID, u.AccessToken, u.Scope, u.TokenType, u.RefreshToken, u.ExpiresIn, now)
	}

	return in, nil
}

func newToken(userID, access, scope, typ, refresh string, expiresIn int64, now time.Time) *Token {
	t := &Token{UserID: userID, AccessToken: access, TokenType: typ, RefreshToken: refresh}
	if scope != "" {
		t.Scopes = strings.Split(scope, ",")
	}

	if expiresIn > 0 {
		t.ExpiresAt = now.Add(time.Duration(expiresIn) * time.Second)
	}

	return t
}

func defaultSuccess(w http.ResponseWriter, _ *http.Request, _ *Installation) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "Installed. You can close this window and return to Slack.\n") //nolint:errcheck // nothing to do if the browser went away
}

func defaultFailure(w http.ResponseWriter, _ *http.Request, err error) {
	switch {
	case errors.Is(err, ErrDenied):
		http.Error(w, "The install was cancelled.", http.StatusOK)
	case errors.Is(err, ErrState), errors.Is(err, ErrNoCode):
		http.Error(w, "This install link has expired. Start the install again.", http.StatusBadRequest)
	default:
		http.Error(w, "The install failed. Try again.", http.StatusBadGateway)
	}
}
