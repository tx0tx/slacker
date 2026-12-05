package events_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tx0tx/slacker/pkg/events"
)

const mention = `{"type":"event_callback","event_id":"Ev1","event":{"type":"app_mention"}}`

func TestEventAckedBeforeHandlerFinishes(t *testing.T) {
	r := events.NewRouter()
	release := make(chan struct{})
	handlerCtxErr := make(chan error, 1)

	r.OnEvent("app_mention", func(ctx context.Context, _ *events.EventCallback, _ *events.Event) error {
		<-release
		handlerCtxErr <- ctx.Err()

		return nil
	})

	reqCtx, cancelReq := context.WithCancel(t.Context())

	if _, err := r.HandleEventsAPI(reqCtx, []byte(mention)); err != nil {
		t.Fatal(err)
	}

	cancelReq() // the HTTP request ends once the ack is written
	close(release)
	drain(t, r)

	if err := <-handlerCtxErr; err != nil {
		t.Fatalf("handler context ended with the request: %v", err)
	}
}

func TestDuplicateEventIDHandledOnce(t *testing.T) {
	r := events.NewRouter()

	var calls atomic.Int32

	r.OnEvent("app_mention", func(context.Context, *events.EventCallback, *events.Event) error {
		calls.Add(1)

		return nil
	})

	for range 3 {
		if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); err != nil {
			t.Fatal(err)
		}
	}

	drain(t, r)

	if n := calls.Load(); n != 1 {
		t.Fatalf("handler ran %d times, want 1", n)
	}
}

func TestDedupOffHandlesEveryDelivery(t *testing.T) {
	r := events.NewRouter(events.WithDedup(nil))

	var calls atomic.Int32

	r.OnEvent("app_mention", func(context.Context, *events.EventCallback, *events.Event) error {
		calls.Add(1)

		return nil
	})

	for range 2 {
		if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); err != nil {
			t.Fatal(err)
		}
	}

	drain(t, r)

	if n := calls.Load(); n != 2 {
		t.Fatalf("handler ran %d times, want 2", n)
	}
}

func TestRetryHeadersReachHandler(t *testing.T) {
	r := events.NewRouter()
	got := make(chan events.Retry, 1)

	r.OnEvent("app_mention", func(_ context.Context, cb *events.EventCallback, _ *events.Event) error {
		got <- cb.Retry

		return nil
	})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/slack", strings.NewReader(mention))
	req.Header = signedHeader(fixedNow.Unix(), []byte(mention))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Slack-Retry-Num", "2")
	req.Header.Set("X-Slack-Retry-Reason", "http_timeout")

	rec := httptest.NewRecorder()
	r.HTTPHandler(events.NewVerifier(testSecret, events.WithClock(fixedClock))).ServeHTTP(rec, req)
	drain(t, r)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	if rt := <-got; rt != (events.Retry{Num: 2, Reason: "http_timeout"}) {
		t.Fatalf("retry = %+v", rt)
	}
}

func TestPayloadAfterShutdownIsRefused(t *testing.T) {
	r := events.NewRouter()
	r.OnEvent("app_mention", func(context.Context, *events.EventCallback, *events.Event) error { return nil })
	drain(t, r)

	if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); !errors.Is(err, events.ErrShuttingDown) {
		t.Fatalf("err = %v, want ErrShuttingDown", err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/slack", strings.NewReader(mention))
	req.Header = signedHeader(fixedNow.Unix(), []byte(mention))
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	r.HTTPHandler(events.NewVerifier(testSecret, events.WithClock(fixedClock))).ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestShutdownDeadlineCancelsHandlers(t *testing.T) {
	r := events.NewRouter()
	started := make(chan struct{})
	ended := make(chan error, 1)

	r.OnEvent("app_mention", func(ctx context.Context, _ *events.EventCallback, _ *events.Event) error {
		close(started)
		<-ctx.Done()
		ended <- ctx.Err()

		return nil
	})

	if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); err != nil {
		t.Fatal(err)
	}

	<-started

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := r.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown err = %v", err)
	}

	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("handler ctx err = %v", err)
	}
}

func TestHandlerTimeoutBoundsHandler(t *testing.T) {
	r := events.NewRouter(events.WithHandlerTimeout(time.Millisecond))
	got := make(chan error, 1)

	r.OnEvent("app_mention", func(ctx context.Context, _ *events.EventCallback, _ *events.Event) error {
		<-ctx.Done()
		got <- ctx.Err()

		return nil
	})

	if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); err != nil {
		t.Fatal(err)
	}

	drain(t, r)

	if err := <-got; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ctx err = %v", err)
	}
}

func TestHandlerPanicReported(t *testing.T) {
	got := make(chan error, 1)
	r := events.NewRouter(events.WithOnError(func(_ context.Context, err error) { got <- err }))
	r.OnShortcut("open", func(context.Context, *events.Interaction) error { panic("kaboom") })

	if _, err := r.HandleInteraction(t.Context(), []byte(`{"type":"shortcut","callback_id":"open"}`)); err != nil {
		t.Fatal(err)
	}

	drain(t, r)

	if err := <-got; err == nil || !strings.Contains(err.Error(), "kaboom") {
		t.Fatalf("err = %v", err)
	}
}

func TestFullConcurrencyWaitsUpToRequestDeadline(t *testing.T) {
	r := events.NewRouter(events.WithMaxConcurrency(1), events.WithDedup(nil))
	release := make(chan struct{})

	r.OnEvent("app_mention", func(context.Context, *events.EventCallback, *events.Event) error {
		<-release

		return nil
	})

	if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := r.HandleEventsAPI(ctx, []byte(mention)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	close(release)
	drain(t, r)
}

func TestFullConcurrencyBlocksUntilASlotFrees(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := events.NewRouter(events.WithMaxConcurrency(1), events.WithDedup(nil))
		release := make(chan struct{})

		r.OnEvent("app_mention", func(context.Context, *events.EventCallback, *events.Event) error {
			<-release

			return nil
		})

		if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); err != nil {
			t.Fatal(err)
		}

		var acked atomic.Bool

		go func() {
			if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); err == nil {
				acked.Store(true)
			}
		}()

		synctest.Wait()

		if acked.Load() {
			t.Fatal("second event acked while the only slot was busy")
		}

		release <- struct{}{}
		synctest.Wait()

		if !acked.Load() {
			t.Fatal("second event not acked after the slot freed")
		}

		close(release)
		drain(t, r)
	})
}

func TestOnErrorGetsALiveContextAfterTimeout(t *testing.T) {
	got := make(chan error, 1)
	r := events.NewRouter(
		events.WithHandlerTimeout(time.Millisecond),
		events.WithOnError(func(ctx context.Context, _ error) { got <- ctx.Err() }),
	)
	r.OnEvent("app_mention", func(ctx context.Context, _ *events.EventCallback, _ *events.Event) error {
		<-ctx.Done()

		return ctx.Err()
	})

	if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); err != nil {
		t.Fatal(err)
	}

	drain(t, r)

	if err := <-got; err != nil {
		t.Fatalf("OnError ctx err = %v, want a live context", err)
	}
}

func TestOnErrorPanicIsContained(t *testing.T) {
	r := events.NewRouter(events.WithOnError(func(context.Context, error) { panic("hook broke") }))
	r.OnEvent("app_mention", func(context.Context, *events.EventCallback, *events.Event) error {
		return errors.New("boom")
	})

	if _, err := r.HandleEventsAPI(t.Context(), []byte(mention)); err != nil {
		t.Fatal(err)
	}

	drain(t, r)
}
