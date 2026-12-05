package slack_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tx0tx/slacker/pkg/slack"
)

func TestPacingByTier(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		method   string
		calls    int
		opts     []slack.Option
		wantWait time.Duration
	}{
		{"tier 2 burst is free", "conversations.list", 20, nil, 0}, // conversations.list is tier 2
		{"tier 2 beyond burst waits", "conversations.list", 22, nil, 6 * time.Second},
		{"tier 1 waits a minute", "admin.teams.create", 2, nil, time.Minute},
		{"special tier not paced", "chat.postMessage", 200, nil, 0},
		{"pacing off", "conversations.list", 22, []slack.Option{slack.WithoutPacing()}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := server(t, [3]string{"200", `{"ok":true}`, ""})
			synctest.Test(t, func(t *testing.T) {
				opts := append([]slack.Option{
					slack.WithBaseURL(srv.URL), slack.WithHTTPClient(inProcess(srv)),
					slack.WithStrictMethods(false),
				}, tt.opts...)
				c := slack.New(fakeToken, opts...)
				start := time.Now()
				for range tt.calls {
					if err := c.Call(context.Background(), tt.method, nil, nil); err != nil {
						t.Fatal(err)
					}
				}
				if waited := time.Since(start); waited != tt.wantWait {
					t.Fatalf("waited %v, want %v", waited, tt.wantWait)
				}
			})
		})
	}
}

func TestPacingWaitEndsWithContext(t *testing.T) {
	t.Parallel()
	srv, calls := server(t, [3]string{"200", `{"ok":true}`, ""})
	synctest.Test(t, func(t *testing.T) {
		c := slack.New(fakeToken, slack.WithBaseURL(srv.URL), slack.WithHTTPClient(inProcess(srv)), slack.WithStrictMethods(false))
		if err := c.Call(t.Context(), "admin.teams.create", nil, nil); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := c.Call(ctx, "admin.teams.create", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
	})
	if len(*calls) != 1 {
		t.Fatalf("calls = %d", len(*calls))
	}
}
