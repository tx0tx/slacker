package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tx0tx/slacker/pkg/events"
)

var errBoom = errors.New("boom")

func TestURLVerification(t *testing.T) {
	out, err := events.NewRouter().HandleEventsAPI(context.Background(),
		[]byte(`{"type":"url_verification","challenge":"abc123","token":"t"}`))
	if err != nil {
		t.Fatal(err)
	}

	if string(out) != `{"challenge":"abc123"}` {
		t.Fatalf("body = %s", out)
	}
}

func TestEventRouting(t *testing.T) {
	const cb = `{"type":"event_callback","team_id":"T1","event_id":"Ev1","event":{"type":"%s","user":"U1","text":"hi","channel":"C1"}}`

	tests := []struct {
		name      string
		eventType string
		register  []string
		wantCalls []string
		wantErr   error
	}{
		{"specific handler", "app_mention", []string{"app_mention"}, []string{"app_mention"}, nil},
		{"wildcard only", "message", []string{"*"}, []string{"*"}, nil},
		{"specific and wildcard", "app_mention", []string{"app_mention", "*"}, []string{"app_mention", "*"}, nil},
		{"unregistered", "reaction_added", []string{"app_mention"}, nil, events.ErrNoHandler},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := events.NewRouter()

			var calls []string

			for _, key := range tc.register {
				r.OnEvent(key, func(_ context.Context, _ *events.EventCallback, ev *events.Event) error {
					if ev.User != "U1" || len(ev.Raw) == 0 {
						t.Errorf("event not decoded: %+v", ev)
					}

					calls = append(calls, key)

					return nil
				})
			}

			_, err := r.HandleEventsAPI(context.Background(), []byte(strings.Replace(cb, "%s", tc.eventType, 1)))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}

			drain(t, r)

			if !slices.Equal(calls, tc.wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, tc.wantCalls)
			}
		})
	}
}

func TestEventHandlerErrorGoesToOnError(t *testing.T) {
	var got error

	r := events.NewRouter(events.WithOnError(func(_ context.Context, err error) { got = err }))
	r.OnEvent("message", func(context.Context, *events.EventCallback, *events.Event) error { return errBoom })

	if _, err := r.HandleEventsAPI(context.Background(), []byte(`{"type":"event_callback","event":{"type":"message"}}`)); err != nil {
		t.Fatalf("ack err = %v", err)
	}

	drain(t, r)

	if !errors.Is(got, errBoom) {
		t.Fatalf("OnError got %v", got)
	}
}

func TestBlockActionsTwoHandlers(t *testing.T) {
	r := events.NewRouter()

	got := map[string]string{}

	r.OnBlockAction("approve", func(_ context.Context, in *events.Interaction, a events.BlockAction) error {
		got["approve"] = a.Value + "/" + in.User.ID
		return nil
	})
	r.OnBlockAction("pick", func(_ context.Context, _ *events.Interaction, a events.BlockAction) error {
		got["pick"] = a.SelectedOption.Value

		return nil
	})

	payload := `{"type":"block_actions","user":{"id":"U1"},"actions":[
	 {"type":"button","action_id":"approve","block_id":"b1","value":"yes"},
	 {"type":"static_select","action_id":"pick","selected_option":{"text":{"type":"plain_text","text":"A"},"value":"a"}},
	 {"type":"button","action_id":"ignored"}]}`

	if _, err := r.HandleInteraction(context.Background(), []byte(payload)); err != nil {
		t.Fatal(err)
	}

	drain(t, r)

	if got["approve"] != "yes/U1" || got["pick"] != "a" {
		t.Fatalf("got %v", got)
	}

	_, err := r.HandleInteraction(context.Background(), []byte(`{"type":"block_actions","actions":[{"action_id":"nope"}]}`))
	if !errors.Is(err, events.ErrNoHandler) {
		t.Fatalf("err = %v", err)
	}
}

func TestViewSubmissionErrors(t *testing.T) {
	r := events.NewRouter()
	r.OnViewSubmission("form", func(_ context.Context, in *events.Interaction) (*events.ViewResponse, error) {
		v := in.View.State.Values["blk"]["act"].Value
		if v != "bad" {
			t.Errorf("state value = %q", v)
		}

		return &events.ViewResponse{ResponseAction: "errors", Errors: map[string]string{"blk": "nope"}}, nil
	})
	r.OnViewClosed("form", func(context.Context, *events.Interaction) error { return nil })

	payload := `{"type":"view_submission","view":{"callback_id":"form","state":{"values":{"blk":{"act":{"type":"plain_text_input","value":"bad"}}}}}}`

	out, err := r.HandleInteraction(context.Background(), []byte(payload))
	if err != nil {
		t.Fatal(err)
	}

	if string(out) != `{"response_action":"errors","errors":{"blk":"nope"}}` {
		t.Fatalf("body = %s", out)
	}

	out, err = r.HandleInteraction(context.Background(), []byte(`{"type":"view_closed","view":{"callback_id":"form"}}`))
	if err != nil || out != nil {
		t.Fatalf("closed: %s %v", out, err)
	}
}

func TestSuggestionAndShortcut(t *testing.T) {
	r := events.NewRouter()
	r.OnBlockSuggestion("users", func(_ context.Context, in *events.Interaction) (*events.OptionsResponse, error) {
		return &events.OptionsResponse{Options: []events.Option{{Text: events.TextObject{Type: "plain_text", Text: in.Value}, Value: "1"}}}, nil
	})

	var (
		mu        sync.Mutex
		shortcuts []string
	)

	r.OnShortcut("open", func(_ context.Context, in *events.Interaction) error {
		mu.Lock()
		defer mu.Unlock()

		shortcuts = append(shortcuts, in.Type)

		return nil
	})

	out, err := r.HandleInteraction(context.Background(), []byte(`{"type":"block_suggestion","action_id":"users","value":"ja"}`))
	if err != nil {
		t.Fatal(err)
	}

	var resp events.OptionsResponse
	if uerr := json.Unmarshal(out, &resp); uerr != nil || len(resp.Options) != 1 || resp.Options[0].Text.Text != "ja" {
		t.Fatalf("options = %s %v", out, uerr)
	}

	for _, typ := range []string{"shortcut", "message_action"} {
		if _, ierr := r.HandleInteraction(context.Background(), []byte(`{"type":"`+typ+`","callback_id":"open"}`)); ierr != nil {
			t.Fatal(ierr)
		}
	}

	drain(t, r)
	slices.Sort(shortcuts)

	if !slices.Equal(shortcuts, []string{"message_action", "shortcut"}) {
		t.Fatalf("shortcuts = %v", shortcuts)
	}
}

func TestSlashCommand(t *testing.T) {
	r := events.NewRouter()
	r.OnSlashCommand("/biscotti", func(_ context.Context, c *events.SlashCommand) (*events.Response, error) {
		return &events.Response{ResponseType: "ephemeral", Text: "got " + c.Text}, nil
	})

	out, err := r.HandleSlashCommand(context.Background(), &events.SlashCommand{Command: "/biscotti", Text: "ping"})
	if err != nil {
		t.Fatal(err)
	}

	if string(out) != `{"response_type":"ephemeral","text":"got ping"}` {
		t.Fatalf("body = %s", out)
	}

	if _, nerr := r.HandleSlashCommand(context.Background(), &events.SlashCommand{Command: "/other"}); !errors.Is(nerr, events.ErrNoHandler) {
		t.Fatalf("err = %v", nerr)
	}
}

func TestMalformed(t *testing.T) {
	r := events.NewRouter()
	if _, err := r.HandleEventsAPI(context.Background(), []byte(`{`)); !errors.Is(err, events.ErrMalformed) {
		t.Fatalf("err = %v", err)
	}

	if _, err := r.HandleInteraction(context.Background(), []byte(`[`)); !errors.Is(err, events.ErrMalformed) {
		t.Fatalf("err = %v", err)
	}
}

func TestDuplicateRegistrationPanics(t *testing.T) {
	tests := map[string]func(r *events.Router){
		"event":   func(r *events.Router) { r.OnEvent("x", nil); r.OnEvent("x", nil) },
		"action":  func(r *events.Router) { r.OnBlockAction("x", nil); r.OnBlockAction("x", nil) },
		"suggest": func(r *events.Router) { r.OnBlockSuggestion("x", nil); r.OnBlockSuggestion("x", nil) },
		"submit":  func(r *events.Router) { r.OnViewSubmission("x", nil); r.OnViewSubmission("x", nil) },
		"closed":  func(r *events.Router) { r.OnViewClosed("x", nil); r.OnViewClosed("x", nil) },
		"short":   func(r *events.Router) { r.OnShortcut("x", nil); r.OnShortcut("x", nil) },
		"command": func(r *events.Router) { r.OnSlashCommand("/x", nil); r.OnSlashCommand("/x", nil) },
	}

	for name, fn := range tests {
		t.Run(name, func(t *testing.T) {
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, "duplicate") {
					t.Fatalf("panic = %q", msg)
				}
			}()

			fn(events.NewRouter())
		})
	}
}

func TestIntrospection(t *testing.T) {
	r := events.NewRouter()
	if r.HasInteractivity() || r.HasOptionsLoad() {
		t.Fatal("empty router reports interactivity")
	}

	r.OnEvent("message", nil)
	r.OnEvent("app_mention", nil)
	r.OnEvent("*", nil)
	r.OnSlashCommand("/b", nil)
	r.OnSlashCommand("/a", nil)
	r.OnShortcut("z", nil)
	r.OnShortcut("y", nil)

	if got := r.EventTypes(); !slices.Equal(got, []string{"app_mention", "message"}) {
		t.Fatalf("EventTypes = %v", got)
	}

	if got := r.SlashCommands(); !slices.Equal(got, []string{"/a", "/b"}) {
		t.Fatalf("SlashCommands = %v", got)
	}

	if got := r.Shortcuts(); !slices.Equal(got, []string{"y", "z"}) {
		t.Fatalf("Shortcuts = %v", got)
	}

	if !r.HasInteractivity() || r.HasOptionsLoad() {
		t.Fatal("flags wrong before suggestion")
	}

	r.OnBlockSuggestion("s", nil)

	if !r.HasOptionsLoad() {
		t.Fatal("HasOptionsLoad false")
	}
}
