package oauth_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tx0tx/slacker/pkg/oauth"
	"github.com/tx0tx/slacker/pkg/slack"
)

const installReply = `{"ok":true,"access_token":"xoxb-1","token_type":"bot","scope":"chat:write,commands",
"bot_user_id":"UBOT","app_id":"A1","team":{"id":"T1","name":"Team"},"enterprise":null,
"is_enterprise_install":false,"refresh_token":"xoxe-1","expires_in":43200,
"authed_user":{"id":"U1","scope":"search:read","access_token":"xoxp-1","token_type":"user"},
"incoming_webhook":{"channel":"#general","channel_id":"C1","configuration_url":"https://c","url":"https://hooks.slack.com/x"}}`

// fakeSlack answers oauth.v2.access with reply (or the function's result) and records forms.
type fakeSlack struct {
	mu    sync.Mutex
	forms []url.Values
	reply func(form url.Values) string
}

func (f *fakeSlack) client() *slack.Client {
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(b))
		f.mu.Lock()
		f.forms = append(f.forms, form)
		f.mu.Unlock()
		rec := httptest.NewRecorder()
		_, _ = rec.WriteString(f.reply(form))
		return rec.Result(), nil
	})}

	return slack.New("", slack.WithBaseURL("https://slack.test/api"), slack.WithHTTPClient(hc))
}

func (f *fakeSlack) calls() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.forms)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var cfg = oauth.Config{
	ClientID: "cid", ClientSecret: "secret", RedirectURL: "https://app.test/slack/oauth",
	BotScopes: []string{"chat:write", "commands"}, UserScopes: []string{"search:read"},
}

func TestInstallRedirectsWithStateCookie(t *testing.T) {
	inst := oauth.New(cfg, nil)
	rec := httptest.NewRecorder()
	inst.InstallHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/slack/install", http.NoBody))

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d", rec.Code)
	}

	loc, _ := url.Parse(rec.Header().Get("Location"))
	q := loc.Query()

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].Value != q.Get("state") || len(q.Get("state")) < 20 {
		t.Fatalf("cookies %+v state %q", cookies, q.Get("state"))
	}

	if loc.Host != "slack.com" || q.Get("client_id") != "cid" || q.Get("scope") != "chat:write,commands" ||
		q.Get("user_scope") != "search:read" || q.Get("redirect_uri") != cfg.RedirectURL {
		t.Fatalf("location = %s", loc)
	}
}

func callback(t *testing.T, inst *oauth.Installer, cookieState, query string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/slack/oauth?"+query, http.NoBody)
	if cookieState != "" {
		req.AddCookie(&http.Cookie{Name: "slack_oauth_state", Value: cookieState})
	}

	rec := httptest.NewRecorder()
	inst.CallbackHandler().ServeHTTP(rec, req)

	return rec
}

func TestCallbackStoresInstallation(t *testing.T) {
	f := &fakeSlack{reply: func(url.Values) string { return installReply }}

	var got *oauth.Installation

	synctest.Test(t, func(t *testing.T) {
		inst := oauth.New(cfg, func(_ context.Context, in *oauth.Installation) error { got = in; return nil },
			oauth.WithSlackClient(f.client()))

		if rec := callback(t, inst, "s1", "state=s1&code=c1"); rec.Code != http.StatusOK {
			t.Fatalf("status = %d %s", rec.Code, rec.Body)
		}

		if got == nil || got.TeamID != "T1" || got.AppID != "A1" || got.IncomingWebhook.ChannelID != "C1" {
			t.Fatalf("installation %+v", got)
		}

		if b := got.Bot; b.AccessToken != "xoxb-1" || b.UserID != "UBOT" || b.RefreshToken != "xoxe-1" ||
			!slices.Equal(b.Scopes, []string{"chat:write", "commands"}) || !b.ExpiresAt.Equal(time.Now().Add(12*time.Hour)) {
			t.Fatalf("bot %+v", b)
		}

		if u := got.User; u.AccessToken != "xoxp-1" || u.UserID != "U1" || !u.ExpiresAt.IsZero() {
			t.Fatalf("user %+v", u)
		}
	})

	form := f.calls()[0]
	if form.Get("code") != "c1" || form.Get("client_secret") != "secret" || form.Get("redirect_uri") != cfg.RedirectURL {
		t.Fatalf("exchange form %v", form)
	}
}

func TestCallbackFailures(t *testing.T) {
	errStore := errors.New("db down")
	tests := []struct {
		name         string
		cookie       string
		query        string
		reply        string
		storeErr     error
		wantErr      error
		wantStatus   int
		wantExchange bool
	}{
		{"no cookie", "", "state=s1&code=c1", installReply, nil, oauth.ErrState, http.StatusBadRequest, false},
		{"state mismatch", "s2", "state=s1&code=c1", installReply, nil, oauth.ErrState, http.StatusBadRequest, false},
		{"user cancelled", "s1", "state=s1&error=access_denied", installReply, nil, oauth.ErrDenied, http.StatusOK, false},
		{"no code", "s1", "state=s1", installReply, nil, oauth.ErrNoCode, http.StatusBadRequest, false},
		{"exchange refused", "s1", "state=s1&code=c1", `{"ok":false,"error":"invalid_code"}`, nil, nil, http.StatusBadGateway, true},
		{"store failed", "s1", "state=s1&code=c1", installReply, errStore, errStore, http.StatusBadGateway, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeSlack{reply: func(url.Values) string { return tt.reply }}

			var gotErr error

			inst := oauth.New(cfg, func(context.Context, *oauth.Installation) error { return tt.storeErr },
				oauth.WithSlackClient(f.client()),
				oauth.WithFailure(func(w http.ResponseWriter, _ *http.Request, err error) {
					gotErr = err
					w.WriteHeader(http.StatusTeapot)
				}))

			callback(t, inst, tt.cookie, tt.query)

			if gotErr == nil || (tt.wantErr != nil && !errors.Is(gotErr, tt.wantErr)) {
				t.Fatalf("err = %v, want %v", gotErr, tt.wantErr)
			}

			if exchanged := len(f.calls()) > 0; exchanged != tt.wantExchange {
				t.Fatalf("exchanged = %v", exchanged)
			}

			rec := callback(t, oauth.New(cfg, func(context.Context, *oauth.Installation) error { return tt.storeErr },
				oauth.WithSlackClient(f.client())), tt.cookie, tt.query)
			if rec.Code != tt.wantStatus {
				t.Fatalf("default page status = %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}

func refreshReply(n *atomic.Int32) func(url.Values) string {
	return func(form url.Values) string {
		if form.Get("grant_type") != "refresh_token" {
			return `{"ok":false,"error":"bad_grant"}`
		}

		i := int(n.Add(1))
		if form.Get("refresh_token") != "xoxe-"+strconv.Itoa(i) {
			return `{"ok":false,"error":"invalid_refresh_token"}`
		}

		next := strconv.Itoa(i + 1)

		return `{"ok":true,"access_token":"xoxb-` + next + `","token_type":"bot","refresh_token":"xoxe-` + next + `","expires_in":43200}`
	}
}

func TestRotatingTokenRefreshesBeforeExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32

		f := &fakeSlack{reply: refreshReply(&n)}
		inst := oauth.New(cfg, nil, oauth.WithSlackClient(f.client()))

		var stored []oauth.Token

		rt := inst.RotatingToken(&oauth.Token{
			AccessToken: "xoxb-1", RefreshToken: "xoxe-1", Scopes: []string{"chat:write"},
			ExpiresAt: time.Now().Add(12 * time.Hour),
		}, func(_ context.Context, tok oauth.Token) error { stored = append(stored, tok); return nil })

		steps := []struct {
			advance time.Duration
			want    string
		}{
			{0, "xoxb-1"},
			{11*time.Hour + 50*time.Minute, "xoxb-1"}, // 10 minutes left
			{6 * time.Minute, "xoxb-2"},               // 4 minutes left: refresh
			{time.Hour, "xoxb-2"},
		}
		for i, s := range steps {
			time.Sleep(s.advance)

			got, err := rt.Token(t.Context())
			if err != nil || got != s.want {
				t.Fatalf("step %d: token = %q, %v; want %q", i, got, err, s.want)
			}
		}

		if len(stored) != 1 || stored[0].RefreshToken != "xoxe-2" || !slices.Equal(stored[0].Scopes, []string{"chat:write"}) {
			t.Fatalf("stored %+v", stored)
		}
	})
}

func TestRotatingTokenRefreshFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSlack{reply: func(url.Values) string { return `{"ok":false,"error":"invalid_refresh_token"}` }}
		inst := oauth.New(cfg, nil, oauth.WithSlackClient(f.client()))
		rt := inst.RotatingToken(&oauth.Token{
			AccessToken: "xoxb-1", RefreshToken: "xoxe-1",
			ExpiresAt: time.Now().Add(2 * time.Minute),
		}, nil)

		if got, err := rt.Token(t.Context()); err != nil || got != "xoxb-1" {
			t.Fatalf("still valid: %q %v", got, err)
		}

		time.Sleep(3 * time.Minute)

		if _, err := rt.Token(t.Context()); err == nil || !strings.Contains(err.Error(), "invalid_refresh_token") {
			t.Fatalf("expired: err = %v", err)
		}
	})
}

func TestRotatingTokenRefreshesOnceForConcurrentCallers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32

		f := &fakeSlack{reply: refreshReply(&n)}
		inst := oauth.New(cfg, nil, oauth.WithSlackClient(f.client()))
		rt := inst.RotatingToken(&oauth.Token{
			AccessToken: "xoxb-1", RefreshToken: "xoxe-1",
			ExpiresAt: time.Now().Add(time.Minute),
		}, nil)

		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if got, err := rt.Token(t.Context()); err != nil || got != "xoxb-2" {
					t.Errorf("token = %q, %v", got, err)
				}
			})
		}

		wg.Wait()

		if len(f.calls()) != 1 {
			t.Fatalf("refreshed %d times", len(f.calls()))
		}
	})
}

func TestClientUsesRotatingToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32

		f := &fakeSlack{reply: refreshReply(&n)}
		inst := oauth.New(cfg, nil, oauth.WithSlackClient(f.client()))
		rt := inst.RotatingToken(&oauth.Token{
			AccessToken: "xoxb-1", RefreshToken: "xoxe-1",
			ExpiresAt: time.Now().Add(time.Minute),
		}, nil)

		var auth string

		api := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			auth = r.Header.Get("Authorization")
			rec := httptest.NewRecorder()
			_, _ = rec.WriteString(`{"ok":true}`)

			return rec.Result(), nil
		})}
		c := slack.New("", slack.WithBaseURL("https://slack.test/api"), slack.WithHTTPClient(api), slack.WithTokenSource(rt))

		if _, err := c.AuthTest(t.Context()); err != nil {
			t.Fatal(err)
		}

		if auth != "Bearer xoxb-2" {
			t.Fatalf("Authorization = %q", auth)
		}
	})
}

// The code is single-use: once exchanged, the install is stored even if the browser left.
func TestCallbackStoresAfterBrowserDisconnects(t *testing.T) {
	f := &fakeSlack{reply: func(url.Values) string { return installReply }}
	stored := make(chan error, 1)
	inst := oauth.New(cfg, func(ctx context.Context, _ *oauth.Installation) error { stored <- ctx.Err(); return nil },
		oauth.WithSlackClient(f.client()))

	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/slack/oauth?state=s1&code=c1", http.NoBody)
	req.AddCookie(&http.Cookie{Name: "slack_oauth_state", Value: "s1"})
	cancel()

	inst.CallbackHandler().ServeHTTP(httptest.NewRecorder(), req)

	select {
	case err := <-stored:
		if err != nil {
			t.Fatalf("onInstall ctx err = %v", err)
		}
	default:
		t.Fatal("installation not stored")
	}
}

func TestRotatingTokenRetriesFailedStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32

		f := &fakeSlack{reply: refreshReply(&n)}
		inst := oauth.New(cfg, nil, oauth.WithSlackClient(f.client()))

		var (
			attempts int
			stored   []string
		)

		rt := inst.RotatingToken(&oauth.Token{
			AccessToken: "xoxb-1", RefreshToken: "xoxe-1", ExpiresAt: time.Now().Add(time.Minute),
		}, func(_ context.Context, tok oauth.Token) error {
			attempts++
			if attempts == 1 {
				return errors.New("db down")
			}

			stored = append(stored, tok.RefreshToken)

			return nil
		})

		for i := range 2 {
			if got, err := rt.Token(t.Context()); err != nil || got != "xoxb-2" {
				t.Fatalf("call %d: token = %q, %v", i, got, err)
			}
		}

		if len(f.calls()) != 1 || !slices.Equal(stored, []string{"xoxe-2"}) {
			t.Fatalf("refreshes %d, stored %v", len(f.calls()), stored)
		}
	})
}

func TestRotatingTokenWaitHonoursContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32

		unblock := make(chan struct{})
		reply := refreshReply(&n)
		f := &fakeSlack{reply: func(form url.Values) string { <-unblock; return reply(form) }}
		inst := oauth.New(cfg, nil, oauth.WithSlackClient(f.client()))
		rt := inst.RotatingToken(&oauth.Token{
			AccessToken: "xoxb-1", RefreshToken: "xoxe-1", ExpiresAt: time.Now().Add(time.Minute),
		}, nil)

		go func() { _, _ = rt.Token(t.Context()) }()
		synctest.Wait()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		if _, err := rt.Token(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}

		close(unblock)
	})
}

func TestRotatingTokenBacksOffAfterFailedRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSlack{reply: func(url.Values) string { return `{"ok":false,"error":"internal_error"}` }}
		inst := oauth.New(cfg, nil, oauth.WithSlackClient(f.client()))
		rt := inst.RotatingToken(&oauth.Token{
			AccessToken: "xoxb-1", RefreshToken: "xoxe-1", ExpiresAt: time.Now().Add(4 * time.Minute),
		}, nil)

		for range 3 {
			if got, err := rt.Token(t.Context()); err != nil || got != "xoxb-1" {
				t.Fatalf("token = %q, %v", got, err)
			}
		}

		if len(f.calls()) != 1 {
			t.Fatalf("refreshed %d times in a row, want 1", len(f.calls()))
		}

		time.Sleep(31 * time.Second)

		if _, err := rt.Token(t.Context()); err != nil || len(f.calls()) != 2 {
			t.Fatalf("after backoff: refreshes %d, err %v", len(f.calls()), err)
		}
	})
}
