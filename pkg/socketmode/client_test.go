package socketmode_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/tx0tx/slacker/pkg/events"
	"github.com/tx0tx/slacker/pkg/socketmode"
)

const guard = 5 * time.Second

type fakeSlack struct {
	srv   *httptest.Server
	opens atomic.Int32
	conns atomic.Int32
	// openReply, when set, replaces the default apps.connections.open reply.
	openReply func(n int32, w http.ResponseWriter, wsURL string)
	// wsScript runs one websocket connection (1-based index).
	wsScript func(n int32, ctx context.Context, c *websocket.Conn)
	done     chan struct{}
}

func newFakeSlack(t *testing.T) *fakeSlack {
	t.Helper()

	f := &fakeSlack{done: make(chan struct{})}
	mux := http.NewServeMux()

	mux.HandleFunc("/api/apps.connections.open", func(w http.ResponseWriter, r *http.Request) {
		n := f.opens.Add(1)

		if r.Header.Get("Authorization") != "Bearer xapp-test" {
			http.Error(w, "bad token", http.StatusForbidden)

			return
		}

		wsURL := "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/ws"
		if f.openReply != nil {
			f.openReply(n, w, wsURL)

			return
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": wsURL})
	})

	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		n := f.conns.Add(1)

		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}

		defer c.CloseNow()

		f.wsScript(n, r.Context(), c)
	})

	f.srv = httptest.NewServer(mux)

	t.Cleanup(func() {
		close(f.done)
		f.srv.Close()
	})

	return f
}

func (f *fakeSlack) apiURL() string { return f.srv.URL + "/api/" }

func sendJSON(ctx context.Context, c *websocket.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}

	return c.Write(ctx, websocket.MessageText, b)
}

func readAck(ctx context.Context, c *websocket.Conn) (map[string]json.RawMessage, error) {
	_, b, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}

	var m map[string]json.RawMessage

	err = json.Unmarshal(b, &m)

	return m, err
}

type recorder struct {
	events chan string
}

func (r *recorder) HandleEventsAPI(_ context.Context, p []byte) ([]byte, error) {
	r.events <- "events:" + string(p)

	return []byte(`{"ignored":true}`), nil
}

func (r *recorder) HandleInteraction(_ context.Context, p []byte) ([]byte, error) {
	r.events <- "interactive:" + string(p)

	return []byte(`{"response_action":"clear"}`), nil
}

func (r *recorder) HandleSlashCommand(_ context.Context, cmd *events.SlashCommand) ([]byte, error) {
	r.events <- "slash:" + cmd.Command + ":" + cmd.Text + ":" + cmd.UserID

	return nil, errors.New("handler failed on purpose")
}

func newClient(f *fakeSlack, d socketmode.Dispatcher) *socketmode.Client {
	return socketmode.New("xapp-test", d,
		socketmode.WithAPIURL(f.apiURL()),
		socketmode.WithBackoff(time.Millisecond, 5*time.Millisecond),
	)
}

func runClient(ctx context.Context, c *socketmode.Client) <-chan error {
	errc := make(chan error, 1)

	go func() { errc <- c.Run(ctx) }()

	return errc
}

func waitErr(t *testing.T, errc <-chan error) error {
	t.Helper()

	select {
	case err := <-errc:
		return err
	case <-time.After(guard):
		t.Fatal("Run did not return")

		return nil
	}
}

func TestEnvelopesAckedAndReconnect(t *testing.T) {
	f := newFakeSlack(t)
	rec := &recorder{events: make(chan string, 8)}
	result := make(chan string, 8)
	finished := make(chan struct{})

	f.wsScript = func(n int32, ctx context.Context, c *websocket.Conn) {
		if err := sendJSON(ctx, c, map[string]any{"type": "hello"}); err != nil {
			return
		}

		if n > 1 {
			close(finished)
			<-f.done

			return
		}

		envs := []map[string]any{
			{"envelope_id": "e1", "type": "events_api", "payload": map[string]any{"type": "event_callback"}, "accepts_response_payload": false},
			{"envelope_id": "e2", "type": "interactive", "payload": map[string]any{"type": "view_submission"}, "accepts_response_payload": true},
			{"envelope_id": "e3", "type": "slash_commands", "payload": map[string]any{"command": "/biscotti", "text": "hi", "user_id": "U1"}, "accepts_response_payload": true},
		}

		for _, env := range envs {
			if err := sendJSON(ctx, c, env); err != nil {
				return
			}

			a, err := readAck(ctx, c)
			if err != nil {
				return
			}

			b, _ := json.Marshal(a)
			result <- string(b)
		}

		_ = sendJSON(ctx, c, map[string]any{"type": "disconnect", "reason": "refresh_requested"})
		<-f.done
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errc := runClient(ctx, newClient(f, rec))

	wantAcks := []string{
		`{"envelope_id":"e1"}`,
		`{"envelope_id":"e2","payload":{"response_action":"clear"}}`,
		`{"envelope_id":"e3"}`, // handler error: acked without payload
	}

	for _, want := range wantAcks {
		select {
		case got := <-result:
			if got != want {
				t.Fatalf("ack = %s, want %s", got, want)
			}
		case <-time.After(guard):
			t.Fatalf("no ack for %s", want)
		}
	}

	select {
	case <-finished:
	case <-time.After(guard):
		t.Fatal("no reconnect after disconnect")
	}

	if got := f.opens.Load(); got != 2 {
		t.Fatalf("apps.connections.open calls = %d, want 2", got)
	}

	if got := len(rec.events); got != 3 {
		t.Fatalf("dispatched %d envelopes, want 3", got)
	}

	if first := <-rec.events; !strings.HasPrefix(first, "events:") {
		t.Fatalf("first = %s", first)
	}

	cancel()

	if err := waitErr(t, errc); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
}

func TestBackoffAfterFailedDial(t *testing.T) {
	f := newFakeSlack(t)
	reached := make(chan struct{})

	// The first websocket attempt is refused by closing the first open reply's URL
	// with a non-websocket endpoint; the second works.
	f.openReply = func(n int32, w http.ResponseWriter, wsURL string) {
		url := wsURL
		if n == 1 {
			url = "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/nothing"
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": url})
	}
	f.wsScript = func(_ int32, ctx context.Context, c *websocket.Conn) {
		_ = sendJSON(ctx, c, map[string]any{"type": "hello"})

		close(reached)
		<-f.done
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errc := runClient(ctx, newClient(f, &recorder{events: make(chan string, 1)}))

	select {
	case <-reached:
	case <-time.After(guard):
		t.Fatal("never connected after failed dial")
	}

	if got := f.opens.Load(); got != 2 {
		t.Fatalf("opens = %d, want 2", got)
	}

	cancel()
	waitErr(t, errc)
}

func TestInvalidAuthNotRetried(t *testing.T) {
	f := newFakeSlack(t)
	f.openReply = func(_ int32, w http.ResponseWriter, _ string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
	}

	err := waitErr(t, runClient(context.Background(), newClient(f, &recorder{})))

	var apiErr *socketmode.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "invalid_auth" || !apiErr.Fatal() {
		t.Fatalf("Run = %v", err)
	}

	if got := f.opens.Load(); got != 1 {
		t.Fatalf("opens = %d, want 1", got)
	}
}

func TestRetryableAPIErrorAndRateLimit(t *testing.T) {
	f := newFakeSlack(t)
	reached := make(chan struct{})

	f.openReply = func(n int32, w http.ResponseWriter, wsURL string) {
		switch n {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "ratelimited"})
		case 2:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": wsURL})
		}
	}
	f.wsScript = func(_ int32, ctx context.Context, c *websocket.Conn) {
		_ = sendJSON(ctx, c, map[string]any{"type": "hello"})

		close(reached)
		<-f.done
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errc := runClient(ctx, newClient(f, &recorder{}))

	select {
	case <-reached:
	case <-time.After(guard):
		t.Fatal("never connected")
	}

	if got := f.opens.Load(); got != 3 {
		t.Fatalf("opens = %d, want 3", got)
	}

	cancel()
	waitErr(t, errc)
}

func TestCancelStopsRunPromptly(t *testing.T) {
	f := newFakeSlack(t)
	helloSent := make(chan struct{})

	f.wsScript = func(_ int32, ctx context.Context, c *websocket.Conn) {
		_ = sendJSON(ctx, c, map[string]any{"type": "hello"})

		close(helloSent)
		<-f.done
	}

	ctx, cancel := context.WithCancel(context.Background())
	errc := runClient(ctx, newClient(f, &recorder{}))

	<-helloSent
	cancel()

	if err := waitErr(t, errc); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
}

func TestIdleConnectionReconnects(t *testing.T) {
	f := newFakeSlack(t)
	second := make(chan struct{})

	f.wsScript = func(n int32, ctx context.Context, c *websocket.Conn) {
		_ = sendJSON(ctx, c, map[string]any{"type": "hello"})

		if n > 1 {
			close(second)
			<-f.done

			return
		}

		// Never read: pings go unanswered, so the client must give up on us.
		<-ctx.Done()
	}

	c := newClient(f, &recorder{})
	socketmode.SetIdleTimeout(c, 60*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errc := runClient(ctx, c)

	select {
	case <-second:
	case <-time.After(guard):
		t.Fatal("no reconnect for an idle connection")
	}

	cancel()
	waitErr(t, errc)
}

func TestRetryAttemptReachesEventHandler(t *testing.T) {
	f := newFakeSlack(t)
	got := make(chan events.Retry, 1)

	r := events.NewRouter()
	r.OnEvent("app_mention", func(_ context.Context, cb *events.EventCallback, _ *events.Event) error {
		got <- cb.Retry

		return nil
	})

	f.wsScript = func(_ int32, ctx context.Context, c *websocket.Conn) {
		_ = sendJSON(ctx, c, map[string]any{"type": "hello"})
		_ = sendJSON(ctx, c, map[string]any{
			"envelope_id": "e1", "type": "events_api", "retry_attempt": 1, "retry_reason": "timeout",
			"payload": map[string]any{"type": "event_callback", "event_id": "Ev1", "event": map[string]any{"type": "app_mention"}},
		})
		_, _ = readAck(ctx, c)
		<-f.done
	}

	ctx, cancel := context.WithCancel(t.Context())
	errc := runClient(ctx, newClient(f, r))

	select {
	case rt := <-got:
		if rt != (events.Retry{Num: 1, Reason: "timeout"}) {
			t.Fatalf("retry = %+v", rt)
		}
	case <-time.After(guard):
		t.Fatal("handler not called")
	}

	cancel()
	_ = waitErr(t, errc)

	if err := r.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// logSink is a log sink the client's goroutines write while the test waits: seen closes once a line contains want.
type logSink struct {
	mu   sync.Mutex
	b    bytes.Buffer
	want string
	seen chan struct{}
	once sync.Once
}

func (l *logSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if bytes.Contains(p, []byte(l.want)) {
		l.once.Do(func() { close(l.seen) })
	}

	return l.b.Write(p)
}

func (l *logSink) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.b.String()
}

func TestHelloIsLoggedAsConnected(t *testing.T) {
	f := newFakeSlack(t)

	f.wsScript = func(_ int32, ctx context.Context, c *websocket.Conn) {
		_ = sendJSON(ctx, c, map[string]any{"type": "hello", "num_connections": 2, "connection_info": map[string]any{"app_id": "A0TEST"}})

		<-f.done
	}

	logs := &logSink{want: `"msg":"socket mode: connected"`, seen: make(chan struct{})}

	c := socketmode.New("xapp-test", &recorder{},
		socketmode.WithAPIURL(f.apiURL()),
		socketmode.WithBackoff(time.Millisecond, 5*time.Millisecond),
		socketmode.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))),
	)

	ctx, cancel := context.WithCancel(context.Background())
	errc := runClient(ctx, c)

	select {
	case <-logs.seen:
	case <-time.After(guard):
		t.Fatalf("no connected log: %s", logs.String())
	}

	cancel()
	waitErr(t, errc)

	got := logs.String()
	if !strings.Contains(got, `"level":"INFO"`) || !strings.Contains(got, `"num_connections":2`) {
		t.Fatalf("connected log = %s", got)
	}

	if strings.Contains(got, "xapp-test") {
		t.Fatal("the app token was logged")
	}
}
