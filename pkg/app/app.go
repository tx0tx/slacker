// Package app builds a Slack app from options and derives its app manifest from the same
// options: the features the app is constructed with (events, interactivity, slash commands,
// shortcuts, Web API methods, incoming webhooks) decide the manifest's settings and exactly
// the OAuth scopes they need, taken from the generated tables in package spec. The same
// options always give byte-identical JSON and YAML.
//
//	a := app.New("Deploy Bot",
//		app.SocketMode(),
//		app.OnEvent("app_mention", onMention),
//		app.WithSlashCommand(app.SlashCommand{Command: "/deploy", Description: "Deploy a service"}, onDeploy),
//		app.UsesMethods("chat.postMessage"),
//	)
//	m, err := a.Manifest() // bot scopes: app_mentions:read, chat:write, commands
package app

import (
	"context"
	"net/http"
	"slices"

	"github.com/tx0tx/slacker/pkg/events"
	"github.com/tx0tx/slacker/pkg/socketmode"
)

// ConversationType narrows scopes that Slack documents per conversation type.
type ConversationType string

// Conversation types, named after Slack's conversation kinds.
const (
	Public  ConversationType = "public"  // channels:* scopes, message.channels
	Private ConversationType = "private" // groups:* scopes, message.groups
	IM      ConversationType = "im"      // im:* scopes, message.im
	MPIM    ConversationType = "mpim"    // mpim:* scopes, message.mpim
)

// AllConversationTypes is the default when ConversationTypes is not given.
var AllConversationTypes = []ConversationType{Public, Private, IM, MPIM}

// SlashCommand declares a slash command for the manifest.
type SlashCommand struct {
	Command      string `json:"command"`
	Description  string `json:"description"`
	UsageHint    string `json:"usage_hint,omitempty"`
	ShouldEscape bool   `json:"should_escape,omitempty"`
}

// Shortcut declares a global or message shortcut for the manifest.
type Shortcut struct {
	Name        string `json:"name"`
	CallbackID  string `json:"callback_id"`
	Description string `json:"description"`
	// Type is "global" or "message".
	Type string `json:"type"`
}

// Config is everything that decides an app's manifest. Options fill it in; cmd/slackgen
// reads it as JSON for deployments that are described in a file.
type Config struct {
	Name            string `json:"name"`
	Description     string `json:"description,omitempty"`
	LongDescription string `json:"long_description,omitempty"`
	BackgroundColor string `json:"background_color,omitempty"`
	BotDisplayName  string `json:"bot_display_name,omitempty"`
	AlwaysOnline    bool   `json:"always_online,omitempty"`

	// SocketMode receives events over Socket Mode; otherwise RequestURL receives them over HTTP
	// (one URL for events, interactivity, options and slash commands, as events.Router serves).
	SocketMode bool   `json:"socket_mode,omitempty"`
	RequestURL string `json:"request_url,omitempty"`

	// BotEvents and UserEvents are event subscriptions as the manifest names them
	// (e.g. "app_mention", "message.channels").
	BotEvents     []string       `json:"bot_events,omitempty"`
	UserEvents    []string       `json:"user_events,omitempty"`
	Interactivity bool           `json:"interactivity,omitempty"`
	OptionsLoad   bool           `json:"options_load,omitempty"`
	SlashCommands []SlashCommand `json:"slash_commands,omitempty"`
	Shortcuts     []Shortcut     `json:"shortcuts,omitempty"`

	// BotMethods and UserMethods are the Web API methods called with the bot and user token.
	BotMethods  []string `json:"bot_methods,omitempty"`
	UserMethods []string `json:"user_methods,omitempty"`
	// ConversationTypes narrows per-conversation-type scopes; empty means all four.
	ConversationTypes []ConversationType `json:"conversation_types,omitempty"`

	IncomingWebhook bool     `json:"incoming_webhook,omitempty"`
	HomeTab         bool     `json:"home_tab,omitempty"`
	MessagesTab     bool     `json:"messages_tab,omitempty"`
	RedirectURLs    []string `json:"redirect_urls,omitempty"`
	TokenRotation   bool     `json:"token_rotation,omitempty"`
	OrgDeploy       bool     `json:"org_deploy,omitempty"`

	// AssistantDescription turns on the AI assistant view; SuggestedPrompts are offered in it.
	AssistantDescription string            `json:"assistant_description,omitempty"`
	SuggestedPrompts     []SuggestedPrompt `json:"suggested_prompts,omitempty"`

	// Functions are the custom workflow steps the app provides.
	Functions []Function `json:"functions,omitempty"`

	// ExtraBotScopes and ExtraUserScopes add scopes no declared feature implies.
	ExtraBotScopes  []string `json:"extra_bot_scopes,omitempty"`
	ExtraUserScopes []string `json:"extra_user_scopes,omitempty"`
}

// App is a Slack app: its manifest configuration and its event router.
type App struct {
	cfg    Config
	router *events.Router
	// messageHandler is set by OnEvent("message"); its subscriptions follow ConversationTypes.
	messageHandler bool
}

// Option configures an App.
type Option func(*App)

// New builds an app named name (the manifest's display name).
func New(name string, opts ...Option) *App {
	a := &App{cfg: Config{Name: name}, router: events.NewRouter()}
	for _, o := range opts {
		o(a)
	}
	return a
}

// FromConfig builds an app with no handlers from cfg, e.g. to print its manifest.
func FromConfig(cfg Config) *App { //nolint:gocritic // hugeParam: called once at startup; a value keeps the caller's Config unshared
	return &App{cfg: cfg, router: events.NewRouter()}
}

// Config returns a copy of the app's configuration.
func (a *App) Config() Config {
	c := a.cfg
	c.BotEvents = a.botEvents()
	return c
}

// Router returns the router holding the app's handlers.
func (a *App) Router() *events.Router { return a.router }

// HTTPHandler serves events, interactivity and slash commands, verifying each request
// with signingSecret.
func (a *App) HTTPHandler(signingSecret string) http.Handler {
	return a.router.HTTPHandler(events.NewVerifier(signingSecret))
}

// Shutdown waits for handlers still running in the background; see events.Router.Shutdown.
func (a *App) Shutdown(ctx context.Context) error {
	return a.router.Shutdown(ctx) //nolint:wrapcheck // already prefixed by package events
}

// RouterOptions configures the app's router: handler timeout, concurrency, dedup, error hook.
func RouterOptions(opts ...events.RouterOption) Option {
	return func(a *App) {
		for _, o := range opts {
			o(a.router)
		}
	}
}

// SocketModeClient returns a Socket Mode client that dispatches to the app's router.
// appToken is an app-level token with the connections:write scope.
func (a *App) SocketModeClient(appToken string, opts ...socketmode.Option) *socketmode.Client {
	return socketmode.New(appToken, a.router, opts...)
}

// Description sets the short description.
func Description(s string) Option { return func(a *App) { a.cfg.Description = s } }

// LongDescription sets the long description (175 to 4000 characters).
func LongDescription(s string) Option { return func(a *App) { a.cfg.LongDescription = s } }

// BackgroundColor sets the app's background colour, e.g. "#2c2d30".
func BackgroundColor(s string) Option { return func(a *App) { a.cfg.BackgroundColor = s } }

// BotUser sets the bot user's display name and presence. Without it, an app with bot scopes
// gets a bot user named after the app.
func BotUser(displayName string, alwaysOnline bool) Option {
	return func(a *App) { a.cfg.BotDisplayName, a.cfg.AlwaysOnline = displayName, alwaysOnline }
}

// SocketMode receives events and interactions over Socket Mode.
func SocketMode() Option { return func(a *App) { a.cfg.SocketMode = true } }

// HTTP receives events and interactions at requestURL (served by App.HTTPHandler).
func HTTP(requestURL string) Option { return func(a *App) { a.cfg.RequestURL = requestURL } }

// WithEvents subscribes the bot to events by their manifest names, without handlers.
func WithEvents(names ...string) Option {
	return func(a *App) { a.cfg.BotEvents = append(a.cfg.BotEvents, names...) }
}

// WithUserEvents subscribes to events on behalf of users (needs user scopes).
func WithUserEvents(names ...string) Option {
	return func(a *App) { a.cfg.UserEvents = append(a.cfg.UserEvents, names...) }
}

// OnEvent handles the inner event type eventType (e.g. "app_mention") and subscribes the bot
// to it. "message" subscribes to message.channels, message.groups, message.im and
// message.mpim, narrowed by ConversationTypes.
func OnEvent(eventType string, h events.EventHandler) Option {
	return func(a *App) {
		a.router.OnEvent(eventType, h)
		if eventType == "message" {
			a.messageHandler = true
			return
		}
		a.cfg.BotEvents = append(a.cfg.BotEvents, eventType)
	}
}

// OnBlockAction handles block_actions for actionID and turns interactivity on.
func OnBlockAction(actionID string, h events.BlockActionHandler) Option {
	return func(a *App) { a.router.OnBlockAction(actionID, h); a.cfg.Interactivity = true }
}

// OnBlockSuggestion serves options for external selects with actionID and turns on
// interactivity and the options load URL.
func OnBlockSuggestion(actionID string, h events.SuggestionHandler) Option {
	return func(a *App) {
		a.router.OnBlockSuggestion(actionID, h)
		a.cfg.Interactivity, a.cfg.OptionsLoad = true, true
	}
}

// OnViewSubmission handles view_submission for callbackID and turns interactivity on.
func OnViewSubmission(callbackID string, h events.ViewSubmissionHandler) Option {
	return func(a *App) { a.router.OnViewSubmission(callbackID, h); a.cfg.Interactivity = true }
}

// OnViewClosed handles view_closed for callbackID and turns interactivity on.
func OnViewClosed(callbackID string, h events.ViewClosedHandler) Option {
	return func(a *App) { a.router.OnViewClosed(callbackID, h); a.cfg.Interactivity = true }
}

// WithShortcut declares a shortcut, handles it, and turns interactivity on.
func WithShortcut(s Shortcut, h events.ShortcutHandler) Option {
	return func(a *App) {
		a.router.OnShortcut(s.CallbackID, h)
		a.cfg.Shortcuts = append(a.cfg.Shortcuts, s)
		a.cfg.Interactivity = true
	}
}

// WithSlashCommand declares a slash command and handles it.
func WithSlashCommand(c SlashCommand, h events.SlashCommandHandler) Option {
	return func(a *App) {
		a.router.OnSlashCommand(c.Command, h)
		a.cfg.SlashCommands = append(a.cfg.SlashCommands, c)
	}
}

// UsesMethods declares Web API methods the app calls with its bot token.
func UsesMethods(names ...string) Option {
	return func(a *App) { a.cfg.BotMethods = append(a.cfg.BotMethods, names...) }
}

// UsesUserMethods declares Web API methods the app calls with user tokens.
func UsesUserMethods(names ...string) Option {
	return func(a *App) { a.cfg.UserMethods = append(a.cfg.UserMethods, names...) }
}

// ConversationTypes limits per-conversation-type scopes and message subscriptions to types.
func ConversationTypes(types ...ConversationType) Option {
	return func(a *App) { a.cfg.ConversationTypes = append(a.cfg.ConversationTypes, types...) }
}

// WithIncomingWebhook lets installers pick a channel for an incoming webhook.
func WithIncomingWebhook() Option { return func(a *App) { a.cfg.IncomingWebhook = true } }

// HomeTab turns the App Home tab on.
func HomeTab() Option { return func(a *App) { a.cfg.HomeTab = true } }

// MessagesTab turns the App Home messages tab on.
func MessagesTab() Option { return func(a *App) { a.cfg.MessagesTab = true } }

// RedirectURLs sets the OAuth redirect URLs for distributed apps.
func RedirectURLs(urls ...string) Option {
	return func(a *App) { a.cfg.RedirectURLs = append(a.cfg.RedirectURLs, urls...) }
}

// SuggestedPrompt is a prompt the assistant view offers before the user types.
type SuggestedPrompt struct {
	Title   string `json:"title"`
	Message string `json:"message"`
}

// Assistant turns on the AI assistant view (the split-view thread users open from the top
// bar) with description and up to four suggested prompts, and adds assistant:write. Handle
// threads with OnEvent("assistant_thread_started", ...) and OnEvent("message", ...) with
// ConversationTypes(IM).
func Assistant(description string, prompts ...SuggestedPrompt) Option {
	return func(a *App) {
		a.cfg.AssistantDescription = description
		a.cfg.SuggestedPrompts = append(a.cfg.SuggestedPrompts, prompts...)
	}
}

// Function declares a custom workflow step in the manifest.
type Function struct {
	CallbackID  string      `json:"callback_id"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Inputs      []Parameter `json:"inputs,omitempty"`
	Outputs     []Parameter `json:"outputs,omitempty"`
}

// Parameter is one input or output of a Function.
type Parameter struct {
	Name string `json:"name"`
	// Type is a Slack type: "string", "integer", "boolean", "slack#/types/user_id",
	// "slack#/types/channel_id", and so on.
	Type        string `json:"type"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// OnFunction declares the custom workflow step fn and runs h when it executes; the router
// completes the step with h's outputs or error. Declaring a step subscribes to
// function_executed and sets function_runtime "remote" and org_deploy_enabled, which Slack
// requires for steps.
func OnFunction(fn Function, h events.FunctionHandler) Option { //nolint:gocritic // hugeParam: called once at startup
	return func(a *App) {
		a.cfg.Functions = append(a.cfg.Functions, fn)
		a.router.OnFunction(fn.CallbackID, h)
	}
}

// TokenRotation turns on token rotation: access tokens then expire after twelve hours.
// Refresh them with oauth.Installer.RotatingToken passed to slack.WithTokenSource.
func TokenRotation() Option { return func(a *App) { a.cfg.TokenRotation = true } }

// OrgDeploy makes the app installable on an Enterprise Grid organisation.
func OrgDeploy() Option { return func(a *App) { a.cfg.OrgDeploy = true } }

// ExtraBotScopes adds bot scopes that no declared feature implies.
func ExtraBotScopes(scopes ...string) Option {
	return func(a *App) { a.cfg.ExtraBotScopes = append(a.cfg.ExtraBotScopes, scopes...) }
}

// ExtraUserScopes adds user scopes that no declared feature implies.
func ExtraUserScopes(scopes ...string) Option {
	return func(a *App) { a.cfg.ExtraUserScopes = append(a.cfg.ExtraUserScopes, scopes...) }
}

func (a *App) conversationTypes() []ConversationType {
	if len(a.cfg.ConversationTypes) == 0 {
		return AllConversationTypes
	}
	return a.cfg.ConversationTypes
}

var messageSubscriptions = map[ConversationType]string{
	Public: "message.channels", Private: "message.groups", IM: "message.im", MPIM: "message.mpim",
}

func (a *App) botEvents() []string {
	out := slices.Clone(a.cfg.BotEvents)
	if len(a.cfg.Functions) > 0 {
		out = append(out, "function_executed")
	}
	if a.messageHandler {
		for _, t := range a.conversationTypes() {
			out = append(out, messageSubscriptions[t])
		}
	}
	return sortedUnique(out)
}

func sortedUnique(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}
