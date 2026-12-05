package slack_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tx0tx/slacker/pkg/blockkit"
	"github.com/tx0tx/slacker/pkg/slack"
)

const fakeToken = "xoxb-test"

type recorded struct {
	path, auth, contentType string
	form                    url.Values
}

// server answers each request with the next of replies (status, body, Retry-After).
func server(t *testing.T, replies ...[3]string) (*httptest.Server, *[]recorded) {
	t.Helper()
	var (
		calls []recorded
		n     atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(b))
		calls = append(calls, recorded{r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), form})
		i := min(int(n.Add(1))-1, len(replies)-1)
		rep := replies[i]
		if rep[2] != "" {
			w.Header().Set("Retry-After", rep[2])
		}
		var code int
		_, _ = fmt.Sscan(rep[0], &code)
		w.WriteHeader(code)
		_, _ = io.WriteString(w, rep[1])
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestCallSendsFormAndDecodes(t *testing.T) {
	t.Parallel()
	srv, calls := server(t, [3]string{"200", `{"ok":true,"channel":"C1","ts":"1.2"}`, ""})
	c := slack.New(fakeToken, slack.WithBaseURL(srv.URL))
	resp, err := c.PostMessage(context.Background(), &slack.Message{
		Channel: "C1", Text: "hi",
		Blocks: blockkit.Blocks{blockkit.NewSection(blockkit.NewMrkdwn("*hi*"))},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.TS != "1.2" || resp.Channel != "C1" {
		t.Fatalf("resp = %+v", resp)
	}
	got := (*calls)[0]
	if got.path != "/chat.postMessage" || got.auth != "Bearer "+fakeToken || got.contentType != "application/x-www-form-urlencoded" {
		t.Fatalf("request = %+v", got)
	}
	var blocks []map[string]any
	if err = json.Unmarshal([]byte(got.form.Get("blocks")), &blocks); err != nil || blocks[0]["type"] != "section" {
		t.Fatalf("blocks field = %q (%v)", got.form.Get("blocks"), err)
	}
	if got.form.Get("channel") != "C1" || got.form.Get("text") != "hi" {
		t.Fatalf("form = %v", got.form)
	}
}

func TestCallAPIErrorStillDecodes(t *testing.T) {
	t.Parallel()
	srv, _ := server(t, [3]string{"200", `{"ok":false,"error":"missing_scope","needed":"chat:write","provided":"","response_metadata":{"messages":["m"]}}`, ""})
	c := slack.New(fakeToken, slack.WithBaseURL(srv.URL))
	var out slack.Response
	err := c.Call(context.Background(), "chat.postMessage", map[string]string{"channel": "C1"}, &out)
	var apiErr *slack.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "missing_scope" || apiErr.Needed != "chat:write" {
		t.Fatalf("err = %v", err)
	}
	if out.Error != "missing_scope" || !slices.Equal(out.ResponseMetadata.Messages, []string{"m"}) {
		t.Fatalf("out = %+v", out)
	}
}

func TestRetriesOn429(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		replies    [][3]string
		maxRetries int
		wantWait   time.Duration
		wantCalls  int
		wantErr    error
	}{
		{
			"retry then ok",
			[][3]string{{"429", "", "2"}, {"429", "", ""}, {"200", `{"ok":true}`, ""}},
			3,
			3 * time.Second, // Retry-After 2, then the 1 second default for a missing header
			3,
			nil,
		},
		{"retries exhausted", [][3]string{{"429", "", "7"}}, 1, 7 * time.Second, 2, slack.ErrRateLimited},
		{"no retries", [][3]string{{"429", "", "7"}}, 0, 0, 1, slack.ErrRateLimited},
		{"server error not retried", [][3]string{{"500", "", ""}}, 3, 0, 1, nil},
		// A Retry-After too large for a time.Duration must still read as "too long", not wrap.
		{"overflowing Retry-After ends retries", [][3]string{{"429", "", "9223372037"}, {"200", `{"ok":true}`, ""}}, 3, 0, 1, slack.ErrRateLimited},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, calls := server(t, tt.replies...)
			synctest.Test(t, func(t *testing.T) {
				c := slack.New(fakeToken, slack.WithBaseURL(srv.URL), slack.WithHTTPClient(inProcess(srv)),
					slack.WithMaxRetries(tt.maxRetries))
				start := time.Now()
				err := c.Call(context.Background(), "auth.test", nil, nil)
				if err == nil && tt.wantCalls == 1 && tt.wantErr == nil {
					t.Fatal("want an error")
				}
				if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				if waited := time.Since(start); waited != tt.wantWait {
					t.Fatalf("waited %v, want %v", waited, tt.wantWait)
				}
			})
			if len(*calls) != tt.wantCalls {
				t.Fatalf("calls = %d, want %d", len(*calls), tt.wantCalls)
			}
		})
	}
}

// inProcess returns a client that serves requests with srv's handler without a network
// round trip, so it can run inside a synctest bubble.
func inProcess(srv *httptest.Server) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(rec, r)
		return rec.Result(), nil
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStrictMethodChecks(t *testing.T) {
	t.Parallel()
	srv, calls := server(t, [3]string{"200", `{"ok":true}`, ""})
	c := slack.New(fakeToken, slack.WithBaseURL(srv.URL))
	ctx := context.Background()
	if err := c.Call(ctx, "chat.noSuchMethod", nil, nil); !errors.Is(err, slack.ErrUnknownMethod) {
		t.Fatalf("unknown method: %v", err)
	}
	err := c.Call(ctx, "chat.postMessage", map[string]string{"text": "x"}, nil)
	if !errors.Is(err, slack.ErrMissingArgument) || !strings.Contains(err.Error(), "channel") {
		t.Fatalf("missing channel: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatal("a refused call reached the server")
	}
	loose := slack.New(fakeToken, slack.WithBaseURL(srv.URL), slack.WithStrictMethods(false))
	if err = loose.Call(ctx, "chat.noSuchMethod", nil, nil); err != nil {
		t.Fatalf("non-strict: %v", err)
	}
}

func TestHTTPError(t *testing.T) {
	t.Parallel()
	srv, _ := server(t, [3]string{"502", "bad gateway", ""})
	c := slack.New(fakeToken, slack.WithBaseURL(srv.URL))
	var he *slack.HTTPError
	if err := c.Call(context.Background(), "auth.test", nil, nil); !errors.As(err, &he) || he.StatusCode != http.StatusBadGateway {
		t.Fatalf("err = %v", err)
	}
}

func TestBlocksValidateThroughClient(t *testing.T) {
	t.Parallel()
	srv, calls := server(t, [3]string{"200", `{"ok":false,"error":"invalid_blocks","errors":[{"pointer":"/0/text","code":"failed_constraint","message":"too long"}]}`, ""})
	c := slack.New(fakeToken, slack.WithBaseURL(srv.URL))
	err := blockkit.Validate(context.Background(), c, []blockkit.Block{blockkit.NewSection(blockkit.NewPlainText("x"))})
	if !errors.Is(err, blockkit.ErrInvalid) || !strings.Contains(err.Error(), "blocks[0].text") {
		t.Fatalf("err = %v", err)
	}
	if (*calls)[0].path != "/blocks.validate" {
		t.Fatalf("path = %s", (*calls)[0].path)
	}
}

func TestPostMessageRefusesInvalidBlocks(t *testing.T) {
	t.Parallel()
	c := slack.New(fakeToken, slack.WithBaseURL("http://127.0.0.1:1"))
	blocks := make(blockkit.Blocks, 51)
	for i := range blocks {
		blocks[i] = blockkit.NewDivider()
	}
	if _, err := c.PostMessage(context.Background(), &slack.Message{Channel: "C", Blocks: blocks}); !errors.Is(err, blockkit.ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}
