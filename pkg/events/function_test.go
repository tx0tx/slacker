package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tx0tx/slacker/pkg/events"
	"github.com/tx0tx/slacker/pkg/slack"
)

const functionEvent = `{"type":"event_callback","event_id":"Ev9","event":{"type":"function_executed",
"function":{"callback_id":"triage","title":"Triage"},"inputs":{"ticket":"T-1"},
"function_execution_id":"Fx1","bot_access_token":"xwfp-1"}}`

// completions records functions.* calls made by the router.
type completions struct {
	mu    sync.Mutex
	calls []string
	forms []url.Values
	auth  []string
}

func (c *completions) client(token string) *slack.Client {
	srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(b))
		c.mu.Lock()
		c.calls = append(c.calls, r.URL.Path)
		c.forms = append(c.forms, form)
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		c.mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, r)

		return rec.Result(), nil
	})}

	return slack.New(token, slack.WithBaseURL("https://slack.test/api"), slack.WithHTTPClient(hc))
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFunctionCompletedWithOutputs(t *testing.T) {
	var c completions

	r := events.NewRouter(events.WithFunctionClient(c.client))
	r.OnFunction("triage", func(_ context.Context, fe *events.FunctionExecuted) (map[string]any, error) {
		var ticket string
		_ = json.Unmarshal(fe.Inputs["ticket"], &ticket)

		return map[string]any{"priority": "high", "ticket": ticket}, nil
	})

	if _, err := r.HandleEventsAPI(t.Context(), []byte(functionEvent)); err != nil {
		t.Fatal(err)
	}

	drain(t, r)

	if !slices.Equal(c.calls, []string{"/api/functions.completeSuccess"}) || c.auth[0] != "Bearer xwfp-1" {
		t.Fatalf("calls %v auth %v", c.calls, c.auth)
	}

	if f := c.forms[0]; f.Get("function_execution_id") != "Fx1" || f.Get("outputs") != `{"priority":"high","ticket":"T-1"}` {
		t.Fatalf("form %v", f)
	}
}

func TestFunctionErrorCompletesWithError(t *testing.T) {
	var (
		c        completions
		reported error
	)

	r := events.NewRouter(events.WithFunctionClient(c.client),
		events.WithOnError(func(_ context.Context, err error) { reported = err }))
	r.OnFunction("triage", func(context.Context, *events.FunctionExecuted) (map[string]any, error) {
		return nil, errBoom
	})

	if _, err := r.HandleEventsAPI(t.Context(), []byte(functionEvent)); err != nil {
		t.Fatal(err)
	}

	drain(t, r)

	if !slices.Equal(c.calls, []string{"/api/functions.completeError"}) || c.forms[0].Get("error") != errBoom.Error() {
		t.Fatalf("calls %v forms %v", c.calls, c.forms)
	}

	if !errors.Is(reported, errBoom) {
		t.Fatalf("reported %v", reported)
	}
}

func TestUnknownFunctionIsNoHandler(t *testing.T) {
	r := events.NewRouter()
	r.OnFunction("other", func(context.Context, *events.FunctionExecuted) (map[string]any, error) { return nil, nil })

	if _, err := r.HandleEventsAPI(t.Context(), []byte(functionEvent)); !errors.Is(err, events.ErrNoHandler) {
		t.Fatalf("err = %v", err)
	}

	if got := r.EventTypes(); !slices.Equal(got, []string{"function_executed"}) {
		t.Fatalf("event types %v", got)
	}
}

func TestDecodeAssistantThread(t *testing.T) {
	r := events.NewRouter()
	got := make(chan events.AssistantThreadEvent, 1)

	r.OnEvent("assistant_thread_started", func(_ context.Context, _ *events.EventCallback, ev *events.Event) error {
		var at events.AssistantThreadEvent
		if err := ev.Decode(&at); err != nil {
			return err
		}

		got <- at

		return nil
	})

	body := `{"type":"event_callback","event":{"type":"assistant_thread_started","assistant_thread":
	{"user_id":"U1","channel_id":"D1","thread_ts":"1.2","context":{"channel_id":"C9","team_id":"T1"}}}}`
	if _, err := r.HandleEventsAPI(t.Context(), []byte(body)); err != nil {
		t.Fatal(err)
	}

	drain(t, r)

	at := (<-got).AssistantThread
	if at.UserID != "U1" || at.ChannelID != "D1" || at.ThreadTS != "1.2" || at.Context.ChannelID != "C9" {
		t.Fatalf("thread %+v", at)
	}
}

func TestFunctionPanicFailsTheStep(t *testing.T) {
	var c completions

	reported := make(chan error, 1)
	r := events.NewRouter(events.WithFunctionClient(c.client),
		events.WithOnError(func(_ context.Context, err error) { reported <- err }))
	r.OnFunction("triage", func(context.Context, *events.FunctionExecuted) (map[string]any, error) {
		panic("nil map")
	})

	if _, err := r.HandleEventsAPI(t.Context(), []byte(functionEvent)); err != nil {
		t.Fatal(err)
	}

	drain(t, r)

	if !slices.Equal(c.calls, []string{"/api/functions.completeError"}) || c.forms[0].Get("error") != "internal error" {
		t.Fatalf("calls %v forms %v", c.calls, c.forms)
	}

	if err := <-reported; err == nil || !strings.Contains(err.Error(), "nil map") {
		t.Fatalf("reported %v", err)
	}
}
