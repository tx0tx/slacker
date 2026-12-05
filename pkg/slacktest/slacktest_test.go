package slacktest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/tx0tx/slacker/pkg/events"
	"github.com/tx0tx/slacker/pkg/slack"
	"github.com/tx0tx/slacker/pkg/slacktest"
)

const secret = "s3cret"

func TestServerRecordsCallsAndReplies(t *testing.T) {
	srv := slacktest.NewServer(t)
	srv.Reply("auth.test", `{"ok":true,"user_id":"UBOT","team_id":"T1"}`)
	srv.ReplyError("chat.delete", "message_not_found")

	c := srv.Client()

	who, err := c.AuthTest(t.Context())
	if err != nil || who.UserID != "UBOT" {
		t.Fatalf("auth.test = %+v, %v", who, err)
	}

	if _, err = c.PostMessage(t.Context(), &slack.Message{Channel: "C1", Text: "hi"}); err != nil {
		t.Fatal(err)
	}

	var apiErr *slack.APIError
	if err = c.DeleteMessage(t.Context(), "C1", "1.2"); !errors.As(err, &apiErr) || apiErr.Code != "message_not_found" {
		t.Fatalf("delete err = %v", err)
	}

	if calls := srv.Calls("chat.postMessage"); len(calls) != 1 || calls[0].Get("text") != "hi" {
		t.Fatalf("calls %v", calls)
	}

	if all := srv.AllCalls(); len(all) != 3 || all[0].Token != "xoxb-test" {
		t.Fatalf("all calls %+v", all)
	}
}

func TestServerSupportsUploadFile(t *testing.T) {
	srv := slacktest.NewServer(t)

	f, err := srv.Client().UploadFile(t.Context(), &slack.FileUpload{
		Filename: "a.txt", Content: strings.NewReader("data"), Length: 4, Channel: "C1",
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := string(srv.Upload(f.ID)); got != "data" {
		t.Fatalf("uploaded %q to %s", got, f.ID)
	}
}

func TestSignedRequestsPassVerification(t *testing.T) {
	r := events.NewRouter()
	got := make(chan string, 3)

	r.OnEvent("app_mention", func(_ context.Context, _ *events.EventCallback, ev *events.Event) error {
		got <- "event:" + ev.Text

		return nil
	})
	r.OnBlockAction("approve", func(_ context.Context, _ *events.Interaction, a events.BlockAction) error {
		got <- "action:" + a.Value

		return nil
	})
	r.OnSlashCommand("/deploy", func(_ context.Context, cmd *events.SlashCommand) (*events.Response, error) {
		got <- "command:" + cmd.Text + ":" + cmd.UserID

		return nil, nil
	})

	h := r.HTTPHandler(events.NewVerifier(secret))
	reqs := []*http.Request{
		slacktest.EventRequest(secret, map[string]any{"type": "app_mention", "text": "hello"}),
		slacktest.InteractionRequest(secret, map[string]any{
			"type": "block_actions", "actions": []map[string]any{{"action_id": "approve", "value": "yes"}},
		}),
		slacktest.CommandRequest(secret, "/deploy", "api", url.Values{"user_id": {"U1"}}),
	}

	for _, req := range reqs {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status %d for %s", rec.Code, req.Header.Get("Content-Type"))
		}
	}

	if err := r.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	close(got)

	var seen []string
	for s := range got {
		seen = append(seen, s)
	}

	want := map[string]bool{"event:hello": true, "action:yes": true, "command:api:U1": true}
	for _, s := range seen {
		delete(want, s)
	}

	if len(want) != 0 {
		t.Fatalf("missing %v (saw %v)", want, seen)
	}

	bad := slacktest.SignedRequest("wrong", "/slack", []byte(`{"type":"url_verification","challenge":"c"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, bad)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret status %d", rec.Code)
	}
}

// Time stands still in a synctest bubble; each event must still get its own event_id, or the
// router's dedup drops all but the first.
func TestEventRequestsHaveDistinctIDsUnderSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := events.NewRouter()
		var n atomic.Int32
		r.OnEvent("app_mention", func(context.Context, *events.EventCallback, *events.Event) error {
			n.Add(1)

			return nil
		})

		h := r.HTTPHandler(events.NewVerifier(secret))
		for range 3 {
			h.ServeHTTP(httptest.NewRecorder(), slacktest.EventRequest(secret, map[string]any{"type": "app_mention"}))
		}

		if err := r.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}

		if got := n.Load(); got != 3 {
			t.Fatalf("handled %d of 3 events", got)
		}
	})
}
