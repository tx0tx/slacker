package slack_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tx0tx/slacker/pkg/slack"
)

func TestNewWebhookRejectsNonHTTPS(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"http://hooks.example.com/x", "hooks.example.com/x", "://", ""} {
		if _, err := slack.NewWebhook(u); !errors.Is(err, slack.ErrWebhookURL) {
			t.Errorf("NewWebhook(%q) err = %v", u, err)
		}
	}
}

func TestWebhookSend(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		statuses   []int
		body       string
		wantErr    bool
		wantCode   string
		wantSleeps int
	}{
		{"ok", []int{200}, "ok", false, "", 0},
		{"refused", []int{400}, "invalid_payload", true, "invalid_payload", 0},
		{"rate limited then ok", []int{429, 200}, "ok", false, "", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var (
				n    int
				seen string
			)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				seen = string(b)
				w.Header().Set("Retry-After", "3")
				w.WriteHeader(tt.statuses[min(n, len(tt.statuses)-1)])
				n++
				_, _ = io.WriteString(w, tt.body)
			}))
			defer srv.Close()
			w, err := slack.NewWebhook(srv.URL+"/services/T/B/secret", slack.WithWebhookHTTPClient(inProcess(srv)))
			if err != nil {
				t.Fatal(err)
			}
			var waited time.Duration
			synctest.Test(t, func(*testing.T) {
				start := time.Now()
				err = w.Send(context.Background(), &slack.WebhookMessage{Text: "hello"})
				waited = time.Since(start)
			})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v", err)
			}
			var we *slack.WebhookError
			if tt.wantCode != "" && (!errors.As(err, &we) || we.Code != tt.wantCode) {
				t.Fatalf("err = %v, want code %s", err, tt.wantCode)
			}
			if waited != time.Duration(tt.wantSleeps)*3*time.Second || seen != `{"text":"hello"}` {
				t.Fatalf("waited %v body %s", waited, seen)
			}
		})
	}
}

func TestWebhookTransportErrorHidesURL(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	u := srv.URL + "/services/T/B/very-secret"
	srv.Close()
	w, err := slack.NewWebhook(u)
	if err != nil {
		t.Fatal(err)
	}
	err = w.Send(context.Background(), &slack.WebhookMessage{Text: "x"})
	if err == nil || strings.Contains(err.Error(), "very-secret") {
		t.Fatalf("err = %v", err)
	}
}
