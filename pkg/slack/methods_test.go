package slack_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tx0tx/slacker/pkg/blockkit"
	"github.com/tx0tx/slacker/pkg/slack"
)

func TestTypedMethodsSendDocumentedFields(t *testing.T) {
	t.Parallel()
	view := blockkit.NewModal("Title").WithBlocks(blockkit.NewSection(blockkit.NewPlainText("hi")))
	tests := []struct {
		name   string
		call   func(context.Context, *slack.Client) error
		method string
		want   map[string]string
	}{
		{"update message", func(ctx context.Context, c *slack.Client) error {
			_, err := c.UpdateMessage(ctx, "1.2", &slack.Message{Channel: "C1", Text: "new"})
			return err
		}, "chat.update", map[string]string{"channel": "C1", "ts": "1.2", "text": "new"}},
		{"delete message", func(ctx context.Context, c *slack.Client) error {
			return c.DeleteMessage(ctx, "C1", "1.2")
		}, "chat.delete", map[string]string{"channel": "C1", "ts": "1.2"}},
		{"post ephemeral", func(ctx context.Context, c *slack.Client) error {
			_, err := c.PostEphemeral(ctx, "U1", &slack.Message{Channel: "C1", Text: "psst"})
			return err
		}, "chat.postEphemeral", map[string]string{"channel": "C1", "user": "U1", "text": "psst"}},
		{"update view with hash", func(ctx context.Context, c *slack.Client) error {
			_, err := c.UpdateView(ctx, "V1", "h1", view)
			return err
		}, "views.update", map[string]string{"view_id": "V1", "hash": "h1"}},
		{"push view", func(ctx context.Context, c *slack.Client) error {
			_, err := c.PushView(ctx, "trig", view)
			return err
		}, "views.push", map[string]string{"trigger_id": "trig"}},
		{"add reaction", func(ctx context.Context, c *slack.Client) error {
			return c.AddReaction(ctx, "C1", "1.2", "rocket")
		}, "reactions.add", map[string]string{"channel": "C1", "timestamp": "1.2", "name": "rocket"}},
		{"assistant status", func(ctx context.Context, c *slack.Client) error {
			return c.SetAssistantStatus(ctx, "D1", "1.2", "is thinking…")
		}, "assistant.threads.setStatus", map[string]string{"channel_id": "D1", "thread_ts": "1.2", "status": "is thinking…"}},
		{"assistant title", func(ctx context.Context, c *slack.Client) error {
			return c.SetAssistantTitle(ctx, "D1", "1.2", "Deploys")
		}, "assistant.threads.setTitle", map[string]string{"channel_id": "D1", "thread_ts": "1.2", "title": "Deploys"}},
		{"suggested prompts", func(ctx context.Context, c *slack.Client) error {
			return c.SetSuggestedPrompts(ctx, "D1", "1.2", "Try", slack.SuggestedPrompt{Title: "Status", Message: "What is deployed?"})
		}, "assistant.threads.setSuggestedPrompts", map[string]string{
			"channel_id": "D1", "thread_ts": "1.2", "title": "Try",
			"prompts": `[{"title":"Status","message":"What is deployed?"}]`,
		}},
		{"complete function with no outputs", func(ctx context.Context, c *slack.Client) error {
			return c.CompleteFunction(ctx, "Fx1", nil)
		}, "functions.completeSuccess", map[string]string{"function_execution_id": "Fx1", "outputs": "{}"}},
		{"fail function", func(ctx context.Context, c *slack.Client) error {
			return c.FailFunction(ctx, "Fx1", "no ticket")
		}, "functions.completeError", map[string]string{"function_execution_id": "Fx1", "error": "no ticket"}},
		{"remove reaction", func(ctx context.Context, c *slack.Client) error {
			return c.RemoveReaction(ctx, "C1", "1.2", "rocket")
		}, "reactions.remove", map[string]string{"channel": "C1", "timestamp": "1.2", "name": "rocket"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, calls := server(t, [3]string{"200", `{"ok":true}`, ""})
			c := slack.New(fakeToken, slack.WithBaseURL(srv.URL))
			if err := tt.call(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			got := (*calls)[0]
			if got.path != "/"+tt.method {
				t.Fatalf("path = %s", got.path)
			}
			for k, v := range tt.want {
				if got.form.Get(k) != v {
					t.Errorf("%s = %q, want %q (form %v)", k, got.form.Get(k), v, got.form)
				}
			}
		})
	}
}

func TestItemsFollowsCursor(t *testing.T) {
	t.Parallel()
	srv, calls := server(t,
		[3]string{"200", `{"ok":true,"channels":[{"id":"C1"},{"id":"C2"}],"response_metadata":{"next_cursor":"p2"}}`, ""},
		[3]string{"200", `{"ok":true,"channels":[{"id":"C3"}],"response_metadata":{"next_cursor":""}}`, ""},
	)
	c := slack.New(fakeToken, slack.WithBaseURL(srv.URL))
	args := url.Values{"limit": {"2"}}
	type channel struct {
		ID string `json:"id"`
	}
	var ids []string
	for ch, err := range slack.Items[channel](t.Context(), c, "conversations.list", args, "channels") {
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, ch.ID)
	}
	if !slices.Equal(ids, []string{"C1", "C2", "C3"}) {
		t.Fatalf("ids = %v", ids)
	}
	if len(*calls) != 2 || (*calls)[0].form.Has("cursor") || (*calls)[1].form.Get("cursor") != "p2" || (*calls)[1].form.Get("limit") != "2" {
		t.Fatalf("calls = %+v", *calls)
	}
	if args.Has("cursor") {
		t.Fatal("cursor leaked into the caller's args")
	}
}

func TestItemsStopsAtBreakAndOnError(t *testing.T) {
	t.Parallel()
	srv, calls := server(t,
		[3]string{"200", `{"ok":true,"members":[1,2],"response_metadata":{"next_cursor":"p2"}}`, ""},
		[3]string{"200", `{"ok":false,"error":"invalid_cursor"}`, ""},
	)
	c := slack.New(fakeToken, slack.WithBaseURL(srv.URL))
	for range slack.Items[int](t.Context(), c, "users.list", nil, "members") {
		break
	}
	if len(*calls) != 1 {
		t.Fatalf("break fetched %d pages", len(*calls))
	}
	var lastErr error
	for _, err := range slack.Items[int](t.Context(), c, "users.list", nil, "members") {
		lastErr = err
	}
	if lastErr == nil || !strings.Contains(lastErr.Error(), "invalid_cursor") {
		t.Fatalf("err = %v", lastErr)
	}
}

func TestUploadFileThreeSteps(t *testing.T) {
	t.Parallel()
	var (
		forms    = map[string]url.Values{}
		uploaded string
	)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/files.getUploadURLExternal":
			forms[r.URL.Path], _ = url.ParseQuery(string(b))
			_, _ = io.WriteString(w, `{"ok":true,"upload_url":"`+srv.URL+`/upload/abc","file_id":"F1"}`)
		case "/upload/abc":
			uploaded = string(b)
			_, _ = io.WriteString(w, "OK - 5")
		case "/files.completeUploadExternal":
			forms[r.URL.Path], _ = url.ParseQuery(string(b))
			_, _ = io.WriteString(w, `{"ok":true,"files":[{"id":"F1","title":"report"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := slack.New(fakeToken, slack.WithBaseURL(srv.URL))
	f, err := c.UploadFile(t.Context(), &slack.FileUpload{
		Filename: "r.txt", Content: strings.NewReader("hello"), Length: 5,
		Title: "report", Channel: "C1", ThreadTS: "1.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.ID != "F1" || uploaded != "hello" {
		t.Fatalf("file %+v uploaded %q", f, uploaded)
	}
	get := forms["/files.getUploadURLExternal"]
	if get.Get("filename") != "r.txt" || get.Get("length") != "5" {
		t.Fatalf("get form %v", get)
	}
	done := forms["/files.completeUploadExternal"]
	var files []map[string]string
	_ = json.Unmarshal([]byte(done.Get("files")), &files)
	if len(files) != 1 || !maps.Equal(files[0], map[string]string{"id": "F1", "title": "report"}) ||
		done.Get("channel_id") != "C1" || done.Get("thread_ts") != "1.2" || done.Has("initial_comment") {
		t.Fatalf("complete form %v", done)
	}
}

func TestUploadFileNeedsLength(t *testing.T) {
	t.Parallel()
	c := slack.New(fakeToken)
	if _, err := c.UploadFile(t.Context(), &slack.FileUpload{Filename: "x", Content: strings.NewReader("x")}); !errors.Is(err, slack.ErrUploadLength) {
		t.Fatalf("err = %v", err)
	}
}

// A large file can take longer than the client's overall Timeout to send; only ctx bounds it.
func TestUploadOutlastsClientTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Path {
			case "/files.getUploadURLExternal":
				_, _ = rec.WriteString(`{"ok":true,"upload_url":"https://files.example/upload/abc","file_id":"F1"}`)
			case "/upload/abc":
				select {
				case <-time.After(45 * time.Second): // a slow transfer
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				_, _ = rec.WriteString("OK")
			default:
				_, _ = rec.WriteString(`{"ok":true,"files":[{"id":"F1"}]}`)
			}
			return rec.Result(), nil
		})
		c := slack.New(fakeToken, slack.WithBaseURL("https://slack.example/"), slack.WithoutPacing(),
			slack.WithHTTPClient(&http.Client{Timeout: 30 * time.Second, Transport: rt}))
		if _, err := c.UploadFile(t.Context(), &slack.FileUpload{
			Filename: "big.bin", Content: strings.NewReader("x"), Length: 1,
		}); err != nil {
			t.Fatalf("upload: %v", err)
		}
	})
}
