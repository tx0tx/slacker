package events_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/tx0tx/slacker/pkg/events"
)

func newHTTPRouter() *events.Router {
	r := events.NewRouter()
	r.OnEvent("app_mention", func(context.Context, *events.EventCallback, *events.Event) error { return nil })
	r.OnEvent("fails", func(context.Context, *events.EventCallback, *events.Event) error { return errBoom })
	r.OnSlashCommand("/biscotti", func(_ context.Context, c *events.SlashCommand) (*events.Response, error) {
		return &events.Response{ResponseType: "in_channel", Text: c.UserID + ":" + c.Text}, nil
	})
	r.OnViewSubmission("form", func(context.Context, *events.Interaction) (*events.ViewResponse, error) {
		return &events.ViewResponse{ResponseAction: "clear"}, nil
	})

	return r
}

func TestHTTPHandler(t *testing.T) {
	form := func(kv ...string) string {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}

		return v.Encode()
	}

	tests := []struct {
		name       string
		method     string
		contentTyp string
		body       string
		badSig     bool
		wantStatus int
		wantBody   string
	}{
		{"url verification", "POST", "application/json", `{"type":"url_verification","challenge":"c1"}`, false, 200, `{"challenge":"c1"}`},
		{"event handled", "POST", "application/json", `{"type":"event_callback","event":{"type":"app_mention"}}`, false, 200, ""},
		{"event unregistered", "POST", "application/json", `{"type":"event_callback","event":{"type":"other"}}`, false, 200, ""},
		{"event handler error is acked", "POST", "application/json", `{"type":"event_callback","event":{"type":"fails"}}`, false, 200, ""},
		{"ssl check without signature", "POST", "application/x-www-form-urlencoded", form("ssl_check", "1", "token", "t"), true, 200, ""},
		{"bad signature", "POST", "application/json", `{"type":"url_verification","challenge":"c1"}`, true, 401, ""},
		{"malformed json", "POST", "application/json", `{`, false, 400, ""},
		{"wrong method", "GET", "application/json", ``, false, 405, ""},
		{"slash command", "POST", "application/x-www-form-urlencoded", form("command", "/biscotti", "text", "hi", "user_id", "U1"), false, 200, `{"response_type":"in_channel","text":"U1:hi"}`},
		{"slash command unregistered", "POST", "application/x-www-form-urlencoded", form("command", "/nope"), false, 200, ""},
		{"interaction", "POST", "application/x-www-form-urlencoded", form("payload", `{"type":"view_submission","view":{"callback_id":"form"}}`), false, 200, `{"response_action":"clear"}`},
		{"form without payload or command", "POST", "application/x-www-form-urlencoded", form("x", "y"), false, 400, ""},
		{"body over 1 MiB", "POST", "application/json", strings.Repeat("a", 1<<20+1), false, 413, ""},
	}

	h := newHTTPRouter().HTTPHandler(events.NewVerifier(testSecret, events.WithClock(fixedClock)))

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), tc.method, "/slack", strings.NewReader(tc.body))
			req.Header = signedHeader(fixedNow.Unix(), []byte(tc.body))
			req.Header.Set("Content-Type", tc.contentTyp)

			if tc.badSig {
				req.Header.Set("X-Slack-Signature", "v0=00")
			}

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.wantStatus, rec.Body)
			}

			if tc.wantBody != "" && rec.Body.String() != tc.wantBody {
				t.Fatalf("body = %q, want %q", rec.Body, tc.wantBody)
			}

			if tc.wantStatus == http.StatusOK && tc.wantBody == "" && rec.Body.Len() != 0 {
				t.Fatalf("expected empty body, got %q", rec.Body)
			}

			if tc.wantBody != "" && rec.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("content type = %q", rec.Header().Get("Content-Type"))
			}
		})
	}
}
