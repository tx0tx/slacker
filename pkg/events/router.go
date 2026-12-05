package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/tx0tx/slacker/pkg/slack"
)

const (
	wildcard         = "*"
	typeURLVerify    = "url_verification"
	typeEventCB      = "event_callback"
	typeBlockActions = "block_actions"
	typeSuggestion   = "block_suggestion"
	typeViewSubmit   = "view_submission"
	typeViewClosed   = "view_closed"
	typeShortcut     = "shortcut"
	typeMessageAct   = "message_action"
	typeFunctionExec = "function_executed"
)

var (
	// ErrNoHandler means nothing is registered for the payload. Transports
	// answer it with an empty success so Slack does not retry.
	ErrNoHandler = errors.New("events: no handler registered")
	// ErrMalformed means the payload could not be parsed.
	ErrMalformed = errors.New("events: malformed payload")
)

// EventHandler handles an Events API event.
type EventHandler func(ctx context.Context, cb *EventCallback, ev *Event) error

// BlockActionHandler handles one action of a block_actions payload.
type BlockActionHandler func(ctx context.Context, in *Interaction, a BlockAction) error

// SuggestionHandler answers a block_suggestion with options.
type SuggestionHandler func(ctx context.Context, in *Interaction) (*OptionsResponse, error)

// ViewSubmissionHandler handles a view_submission; a nil response closes the view.
type ViewSubmissionHandler func(ctx context.Context, in *Interaction) (*ViewResponse, error)

// ViewClosedHandler handles a view_closed.
type ViewClosedHandler func(ctx context.Context, in *Interaction) error

// ShortcutHandler handles a global shortcut or a message shortcut.
type ShortcutHandler func(ctx context.Context, in *Interaction) error

// FunctionHandler runs one of the app's custom workflow steps and returns its outputs. The
// router then completes the step: functions.completeSuccess with the outputs, or
// functions.completeError with the error's message, which the workflow's builder sees: return
// a message meant for them, not internal details. A panic completes the step with
// "internal error".
type FunctionHandler func(ctx context.Context, fe *FunctionExecuted) (map[string]any, error)

// WithFunctionClient sets how the router builds the client that completes a custom step
// from the step's bot_access_token; default slack.New(token).
func WithFunctionClient(fn func(token string) *slack.Client) RouterOption {
	return func(r *Router) { r.functionClient = fn }
}

// SlashCommandHandler handles a slash command; a nil response sends an empty acknowledgement.
type SlashCommandHandler func(ctx context.Context, cmd *SlashCommand) (*Response, error)

// RouterOption configures a Router.
type RouterOption func(*Router)

// WithLogger sets the logger used for handler errors.
func WithLogger(l *slog.Logger) RouterOption {
	return func(r *Router) { r.log = l }
}

// Router dispatches payloads to registered handlers. Register every handler
// before the first dispatch; dispatch is safe for concurrent use.
//
// Payloads that need no response body (events, block actions, shortcuts and
// view_closed) are acknowledged at once and their handlers run in the
// background, so Slack's three-second deadline never depends on the handler.
// Slash commands, view submissions and block suggestions answer with a body
// and run before the response. Call Shutdown to wait for background handlers.
type Router struct {
	log     *slog.Logger
	timeout time.Duration
	sem     chan struct{}
	dedup   Dedup
	onError func(context.Context, error)

	bgMu    sync.Mutex
	closing bool
	wg      sync.WaitGroup
	stopCtx context.Context //nolint:containedctx // cancelled by Shutdown to end background handlers
	stopAll context.CancelFunc

	mu          sync.RWMutex
	events      map[string]EventHandler
	actions     map[string]BlockActionHandler
	suggestions map[string]SuggestionHandler
	submissions map[string]ViewSubmissionHandler
	closures    map[string]ViewClosedHandler
	shortcuts   map[string]ShortcutHandler
	commands    map[string]SlashCommandHandler
	functions   map[string]FunctionHandler

	functionClient func(token string) *slack.Client
}

// NewRouter returns an empty Router.
func NewRouter(opts ...RouterOption) *Router {
	r := &Router{
		log:         slog.New(slog.DiscardHandler),
		timeout:     defaultHandlerTimeout,
		sem:         make(chan struct{}, defaultMaxConcurrency),
		dedup:       NewMemoryDedup(defaultDedupTTL),
		events:      map[string]EventHandler{},
		actions:     map[string]BlockActionHandler{},
		suggestions: map[string]SuggestionHandler{},
		submissions: map[string]ViewSubmissionHandler{},
		closures:    map[string]ViewClosedHandler{},
		shortcuts:   map[string]ShortcutHandler{},
		commands:    map[string]SlashCommandHandler{},
		functions:   map[string]FunctionHandler{},

		functionClient: func(token string) *slack.Client { return slack.New(token) },
	}
	r.stopCtx, r.stopAll = context.WithCancel(context.Background())

	for _, o := range opts {
		o(r)
	}

	return r
}

func register[H any](r *Router, m map[string]H, kind, key string, h H) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, dup := m[key]; dup {
		panic(fmt.Sprintf("events: duplicate %s handler registered for %q", kind, key))
	}

	m[key] = h
}

func lookup[H any](r *Router, m map[string]H, key string) (H, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	h, ok := m[key]

	return h, ok
}

// OnEvent registers a handler for an inner event type such as "app_mention".
// The type "*" receives every event, in addition to a specific handler.
func (r *Router) OnEvent(eventType string, h EventHandler) {
	register(r, r.events, "event", eventType, h)
}

// OnBlockAction registers a handler for an action id; it runs once per
// matching action in a block_actions payload.
func (r *Router) OnBlockAction(actionID string, h BlockActionHandler) {
	register(r, r.actions, "block action", actionID, h)
}

// OnBlockSuggestion registers an options loader for an action id.
func (r *Router) OnBlockSuggestion(actionID string, h SuggestionHandler) {
	register(r, r.suggestions, "block suggestion", actionID, h)
}

// OnViewSubmission registers a handler for a view callback id.
func (r *Router) OnViewSubmission(callbackID string, h ViewSubmissionHandler) {
	register(r, r.submissions, "view submission", callbackID, h)
}

// OnViewClosed registers a handler for a view callback id.
func (r *Router) OnViewClosed(callbackID string, h ViewClosedHandler) {
	register(r, r.closures, "view closed", callbackID, h)
}

// OnShortcut registers a handler for a global or message shortcut callback id.
func (r *Router) OnShortcut(callbackID string, h ShortcutHandler) {
	register(r, r.shortcuts, "shortcut", callbackID, h)
}

// OnFunction registers the handler for the custom workflow step callbackID; it receives
// function_executed events for that step.
func (r *Router) OnFunction(callbackID string, h FunctionHandler) {
	register(r, r.functions, "function", callbackID, h)
}

// OnSlashCommand registers a handler for a command, including its leading "/".
func (r *Router) OnSlashCommand(command string, h SlashCommandHandler) {
	register(r, r.commands, "slash command", command, h)
}

func keys[H any](r *Router, m map[string]H, skip string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	out := make([]string, 0, len(m))
	for k := range m {
		if k != skip {
			out = append(out, k)
		}
	}

	slices.Sort(out)

	return out
}

// EventTypes lists the registered event types, sorted, without "*". It includes
// function_executed when a function handler is registered.
func (r *Router) EventTypes() []string {
	out := keys(r, r.events, wildcard)
	if len(keys(r, r.functions, "")) > 0 && !slices.Contains(out, typeFunctionExec) {
		out = append(out, typeFunctionExec)
		slices.Sort(out)
	}

	return out
}

// SlashCommands lists the registered commands, sorted.
func (r *Router) SlashCommands() []string { return keys(r, r.commands, "") }

// Shortcuts lists the registered shortcut callback ids, sorted.
func (r *Router) Shortcuts() []string { return keys(r, r.shortcuts, "") }

// HasInteractivity reports whether any block action, suggestion, view or shortcut handler exists.
func (r *Router) HasInteractivity() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return len(r.actions)+len(r.suggestions)+len(r.submissions)+len(r.closures)+len(r.shortcuts) > 0
}

// HasOptionsLoad reports whether any block_suggestion handler exists.
func (r *Router) HasOptionsLoad() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return len(r.suggestions) > 0
}

// HandleEventsAPI dispatches an Events API body. For url_verification it
// returns the challenge response; otherwise it starts the handlers in the
// background and returns no body. A delivery whose event_id was already seen
// is dropped. Retry information comes from ContextWithRetry.
func (r *Router) HandleEventsAPI(ctx context.Context, body []byte) ([]byte, error) {
	var cb EventCallback
	if err := json.Unmarshal(body, &cb); err != nil {
		return nil, fmt.Errorf("%w: events api: %w", ErrMalformed, err)
	}

	switch cb.Type {
	case typeURLVerify:
		out, err := json.Marshal(map[string]string{"challenge": cb.Challenge})
		if err != nil {
			return nil, fmt.Errorf("events: encode challenge: %w", err)
		}

		return out, nil
	case typeEventCB:
		return nil, r.dispatchEvent(ctx, &cb)
	default:
		return nil, fmt.Errorf("%w: events api type %q", ErrNoHandler, cb.Type)
	}
}

func (r *Router) dispatchEvent(ctx context.Context, cb *EventCallback) error {
	ev := Event{Raw: cb.Event}
	if err := json.Unmarshal(cb.Event, &ev); err != nil {
		return fmt.Errorf("%w: inner event: %w", ErrMalformed, err)
	}

	var hs []EventHandler

	if ev.Type == typeFunctionExec {
		h, err := r.functionHandler(&ev)
		if err != nil {
			return err
		}

		if h != nil {
			hs = append(hs, h)
		}
	}

	for _, key := range []string{ev.Type, wildcard} {
		if h, ok := lookup(r, r.events, key); ok {
			hs = append(hs, h)
		}
	}

	if len(hs) == 0 {
		return fmt.Errorf("%w: event %q", ErrNoHandler, ev.Type)
	}

	cb.Retry = retryFrom(ctx)
	what := fmt.Sprintf("event %q", ev.Type)

	// Reserve before recording the event_id, so a delivery refused here
	// (shutdown, no free slot) is not mistaken for a handled one when Slack retries.
	if err := r.reserve(ctx, what); err != nil {
		return err
	}

	if r.dedup != nil && cb.EventID != "" {
		seen, err := r.dedup.Seen(ctx, cb.EventID)

		switch {
		case err != nil:
			r.log.WarnContext(ctx, "slack event dedup failed; handling anyway",
				slog.String("event_id", cb.EventID), slog.Any("error", err))
		case seen:
			r.log.DebugContext(ctx, "slack event already handled",
				slog.String("event_id", cb.EventID), slog.Int("retry_num", cb.Retry.Num))
			r.release()

			return nil
		}
	}

	r.launch(ctx, what, func(ctx context.Context) error {
		var errs []error

		for _, h := range hs {
			if err := h(ctx, cb, &ev); err != nil {
				errs = append(errs, err)
			}
		}

		return errors.Join(errs...)
	})

	return nil
}

// functionHandler returns an EventHandler that runs the registered step for a
// function_executed event and completes it, or nil when no step matches.
func (r *Router) functionHandler(ev *Event) (EventHandler, error) {
	var fe FunctionExecuted
	if err := ev.Decode(&fe); err != nil {
		return nil, err
	}

	h, ok := lookup(r, r.functions, fe.Function.CallbackID)
	if !ok {
		return nil, nil
	}

	return func(ctx context.Context, _ *EventCallback, _ *Event) error {
		outputs, runErr := callFunction(ctx, h, &fe)

		c := r.functionClient(fe.BotAccessToken)
		if runErr != nil {
			msg := runErr.Error()
			if errors.Is(runErr, errFunctionPanicked) {
				msg = "internal error" // the panic and its stack go to the log and OnError, not to Slack
			}

			if err := c.FailFunction(ctx, fe.FunctionExecutionID, msg); err != nil {
				return errors.Join(runErr, err)
			}

			return runErr
		}

		return c.CompleteFunction(ctx, fe.FunctionExecutionID, outputs)
	}, nil
}

var errFunctionPanicked = errors.New("function handler panicked")

// callFunction runs h, turning a panic into an error so the step is still completed.
func callFunction(ctx context.Context, h FunctionHandler, fe *FunctionExecuted) (map[string]any, error) {
	var out map[string]any

	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("%w: %v\n%s", errFunctionPanicked, p, debug.Stack())
			}
		}()

		out, err = h(ctx, fe)

		return err
	}()

	return out, err
}

// HandleInteraction dispatches an interactive payload (the JSON, not the
// form wrapper). It returns the JSON response body, or nil when there is none.
func (r *Router) HandleInteraction(ctx context.Context, payload []byte) ([]byte, error) {
	var in Interaction
	if err := json.Unmarshal(payload, &in); err != nil {
		return nil, fmt.Errorf("%w: interaction: %w", ErrMalformed, err)
	}

	in.Raw = payload

	switch in.Type {
	case typeBlockActions:
		return nil, r.dispatchActions(ctx, &in)
	case typeSuggestion:
		h, ok := lookup(r, r.suggestions, in.ActionID)
		if !ok {
			return nil, fmt.Errorf("%w: block suggestion %q", ErrNoHandler, in.ActionID)
		}

		resp, err := h(ctx, &in)

		return encodeOptional(resp, err)
	case typeViewSubmit:
		h, ok := lookup(r, r.submissions, viewCallbackID(&in))
		if !ok {
			return nil, fmt.Errorf("%w: view submission %q", ErrNoHandler, viewCallbackID(&in))
		}

		resp, err := h(ctx, &in)

		return encodeOptional(resp, err)
	case typeViewClosed:
		h, ok := lookup(r, r.closures, viewCallbackID(&in))
		if !ok {
			return nil, fmt.Errorf("%w: view closed %q", ErrNoHandler, viewCallbackID(&in))
		}

		return nil, r.background(ctx, fmt.Sprintf("view closed %q", viewCallbackID(&in)),
			func(ctx context.Context) error { return h(ctx, &in) })
	case typeShortcut, typeMessageAct:
		h, ok := lookup(r, r.shortcuts, in.CallbackID)
		if !ok {
			return nil, fmt.Errorf("%w: shortcut %q", ErrNoHandler, in.CallbackID)
		}

		return nil, r.background(ctx, fmt.Sprintf("shortcut %q", in.CallbackID),
			func(ctx context.Context) error { return h(ctx, &in) })
	default:
		return nil, fmt.Errorf("%w: interaction type %q", ErrNoHandler, in.Type)
	}
}

func viewCallbackID(in *Interaction) string {
	if in.View == nil {
		return ""
	}

	return in.View.CallbackID
}

func (r *Router) dispatchActions(ctx context.Context, in *Interaction) error {
	type run struct {
		h BlockActionHandler
		i int
	}

	var runs []run

	for i := range in.Actions {
		if h, ok := lookup(r, r.actions, in.Actions[i].ActionID); ok {
			runs = append(runs, run{h, i})
		}
	}

	if len(runs) == 0 {
		return fmt.Errorf("%w: block actions", ErrNoHandler)
	}

	return r.background(ctx, "block actions", func(ctx context.Context) error {
		var errs []error

		for _, x := range runs {
			a := in.Actions[x.i]
			if err := x.h(ctx, in, a); err != nil {
				errs = append(errs, fmt.Errorf("action %q: %w", a.ActionID, err))
			}
		}

		return errors.Join(errs...)
	})
}

// HandleSlashCommand dispatches a slash command and returns the JSON response
// body, or nil when the handler returned no response.
func (r *Router) HandleSlashCommand(ctx context.Context, cmd *SlashCommand) ([]byte, error) {
	h, ok := lookup(r, r.commands, cmd.Command)
	if !ok {
		return nil, fmt.Errorf("%w: slash command %q", ErrNoHandler, cmd.Command)
	}

	resp, err := h(ctx, cmd)

	return encodeOptional(resp, err)
}

// encodeOptional marshals a non-nil response, passing the handler error through.
func encodeOptional[T any](resp *T, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}

	if resp == nil {
		return nil, nil
	}

	out, mErr := json.Marshal(resp)
	if mErr != nil {
		return nil, fmt.Errorf("events: encode response: %w", mErr)
	}

	return out, nil
}
