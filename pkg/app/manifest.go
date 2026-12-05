package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tx0tx/slacker/pkg/manifest"
	"github.com/tx0tx/slacker/pkg/spec"
)

// Errors Manifest returns for a configuration it cannot turn into a manifest.
var (
	ErrUnknownEvent      = errors.New("unknown event")
	ErrUnknownMethod     = errors.New("unknown Web API method")
	ErrUnknownScope      = errors.New("unknown scope")
	ErrTokenType         = errors.New("not available to this token type")
	ErrTransport         = errors.New("transport")
	ErrDuplicateFunction = errors.New("duplicate function callback_id")
)

// Scopes Slack documents for features that are not Web API methods or events.
const (
	// ScopeCommands is needed for slash commands and shortcuts
	// (docs.slack.dev/reference/scopes/commands).
	ScopeCommands = "commands"
	// ScopeIncomingWebhook is needed to post through an incoming webhook
	// (docs.slack.dev/reference/scopes/incoming-webhook).
	ScopeIncomingWebhook = "incoming-webhook"
	// ScopeAssistantWrite is needed for the assistant view
	// (docs.slack.dev/reference/scopes/assistant.write).
	ScopeAssistantWrite = "assistant:write"
	// ScopeConnectionsWrite is the app-level token scope Socket Mode needs. App-level tokens
	// are created in the app settings and are not part of the manifest.
	ScopeConnectionsWrite = "connections:write"
)

// convPrefixes maps the scope prefixes Slack uses per conversation type.
var convPrefixes = map[string]ConversationType{"channels": Public, "groups": Private, "im": IM, "mpim": MPIM}

// Scopes returns the bot scopes and the user scopes the app's features need, each sorted and
// unique.
func (a *App) Scopes() ([]string, []string, error) {
	convs := a.conversationTypes()
	var errs []error
	bot := make([]string, 0, len(a.cfg.ExtraBotScopes)+2)
	user := make([]string, 0, len(a.cfg.ExtraUserScopes))
	add := func(dst *[]string, scopes []string, tok spec.TokenType, what string) {
		got, err := narrow(scopes, tok, convs)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", what, err))
		}
		*dst = append(*dst, got...)
	}
	for _, name := range a.botEvents() {
		add(&bot, eventScopes(name, &errs), spec.Bot, "event "+name)
	}
	for _, name := range a.cfg.UserEvents {
		add(&user, eventScopes(name, &errs), spec.User, "user event "+name)
	}
	for _, name := range a.cfg.BotMethods {
		add(&bot, methodScopes(name, spec.Bot, &errs), spec.Bot, "method "+name)
	}
	for _, name := range a.cfg.UserMethods {
		add(&user, methodScopes(name, spec.User, &errs), spec.User, "user method "+name)
	}
	if len(a.cfg.SlashCommands) > 0 || len(a.cfg.Shortcuts) > 0 {
		bot = append(bot, ScopeCommands)
	}
	if a.cfg.IncomingWebhook {
		bot = append(bot, ScopeIncomingWebhook)
	}
	if a.cfg.AssistantDescription != "" {
		bot = append(bot, ScopeAssistantWrite)
	}
	for _, s := range a.cfg.ExtraBotScopes {
		errs = append(errs, checkScope(s, spec.Bot)...)
		bot = append(bot, s)
	}
	for _, s := range a.cfg.ExtraUserScopes {
		errs = append(errs, checkScope(s, spec.User)...)
		user = append(user, s)
	}
	return sortedUnique(bot), sortedUnique(user), errors.Join(errs...)
}

func eventScopes(name string, errs *[]error) []string {
	e, ok := spec.LookupEvent(name)
	if !ok || !e.EventsAPI {
		*errs = append(*errs, fmt.Errorf("%w: %q is not an Events API event", ErrUnknownEvent, name))
		return nil
	}
	return e.Scopes
}

func methodScopes(name string, tok spec.TokenType, errs *[]error) []string {
	m, ok := spec.LookupMethod(name)
	if !ok {
		*errs = append(*errs, fmt.Errorf("%w: %q", ErrUnknownMethod, name))
		return nil
	}
	if !m.AcceptsToken(tok) {
		*errs = append(*errs, fmt.Errorf("method %s: %s tokens: %w", name, tok, ErrTokenType))
		return nil
	}
	return m.Scopes[tok]
}

func checkScope(name string, tok spec.TokenType) []error {
	s, ok := spec.LookupScope(name)
	if !ok {
		return []error{fmt.Errorf("%w: %q", ErrUnknownScope, name)}
	}
	if !s.Allows(tok) {
		return []error{fmt.Errorf("scope %s: %s tokens: %w", name, tok, ErrTokenType)}
	}
	return nil
}

// narrow picks the scopes to request from a documented list for one feature. Slack lists
// alternatives (one per conversation type, sometimes a broad and a narrow one) as a flat
// list. The rule, applied deterministically:
//  1. drop scopes the token type cannot hold (per the scope reference);
//  2. scopes prefixed channels:, groups:, im:, mpim: are kept only for the selected
//     conversation types, and per type the most specific one (with a dotted suffix such as
//     channels:write.topic) wins over a broad one (channels:manage); ties go to the first in
//     sorted order;
//  3. any other scope is kept.
func narrow(scopes []string, tok spec.TokenType, convs []ConversationType) ([]string, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	var usable []string
	for _, s := range scopes {
		if sc, ok := spec.LookupScope(s); !ok || sc.Allows(tok) {
			usable = append(usable, s)
		}
	}
	if len(usable) == 0 {
		return nil, fmt.Errorf("needs one of %v: %s tokens: %w", scopes, tok, ErrTokenType)
	}
	byType := make(map[ConversationType][]string, len(convs))
	var out []string
	for _, s := range usable {
		prefix, _, _ := strings.Cut(s, ":")
		if t, ok := convPrefixes[prefix]; ok {
			byType[t] = append(byType[t], s)
			continue
		}
		out = append(out, s)
	}
	for _, t := range convs {
		if best := mostSpecific(byType[t]); best != "" {
			out = append(out, best)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("needs one of %v, none for conversation types %v: %w", scopes, convs, ErrTokenType)
	}
	return out, nil
}

func mostSpecific(candidates []string) string {
	c := slices.Clone(candidates)
	slices.Sort(c)
	for _, s := range c {
		if _, after, _ := strings.Cut(s, ":"); strings.Contains(after, ".") {
			return s
		}
	}
	if len(c) == 0 {
		return ""
	}
	return c[0]
}

// Manifest derives the app manifest from the app's configuration and validates it against
// the manifest schema. Equal configurations give equal manifests, byte for byte, through
// Manifest.JSON and Manifest.YAML.
func (a *App) Manifest() (*manifest.Manifest, error) {
	cfg := a.Config()
	bot, user, scopeErr := a.Scopes()
	if scopeErr != nil {
		return nil, scopeErr
	}
	err := checkTransport(&cfg)
	if err != nil {
		return nil, err
	}
	m := &manifest.Manifest{
		Metadata: &manifest.Metadata{MajorVersion: 1},
		DisplayInformation: &manifest.DisplayInformation{
			Name: cfg.Name, Description: cfg.Description,
			LongDescription: cfg.LongDescription, BackgroundColor: cfg.BackgroundColor,
		},
		Features:    features(&cfg, len(bot) > 0),
		OAuthConfig: oauthConfig(&cfg, bot, user),
		Settings:    settings(&cfg),
	}
	if m.Functions, err = functions(cfg.Functions); err != nil {
		return nil, err
	}
	if err = m.Validate(); err != nil {
		return nil, fmt.Errorf("app manifest: %w", err)
	}
	return m, nil
}

func checkTransport(cfg *Config) error {
	needs := len(cfg.BotEvents)+len(cfg.UserEvents)+len(cfg.SlashCommands) > 0 || cfg.Interactivity
	switch {
	case cfg.SocketMode && cfg.RequestURL != "":
		return fmt.Errorf("%w: choose SocketMode or HTTP, not both", ErrTransport)
	case needs && !cfg.SocketMode && cfg.RequestURL == "":
		return fmt.Errorf("%w: events, interactivity or slash commands need SocketMode or HTTP(url)", ErrTransport)
	}
	return nil
}

func features(cfg *Config, hasBotScopes bool) *manifest.Features {
	f := &manifest.Features{}
	if hasBotScopes || cfg.BotDisplayName != "" {
		name := cfg.BotDisplayName
		if name == "" {
			name = cfg.Name
		}
		f.BotUser = &manifest.BotUser{DisplayName: name, AlwaysOnline: new(cfg.AlwaysOnline)}
	}
	if cfg.HomeTab || cfg.MessagesTab {
		f.AppHome = &manifest.AppHome{HomeTabEnabled: new(cfg.HomeTab), MessagesTabEnabled: new(cfg.MessagesTab)}
	}
	for _, c := range sortedBy(cfg.SlashCommands, func(c SlashCommand) string { return c.Command }) {
		sc := manifest.SlashCommand{Command: c.Command, Description: c.Description, UsageHint: c.UsageHint, URL: cfg.RequestURL}
		if c.ShouldEscape {
			sc.ShouldEscape = new(true)
		}
		f.SlashCommands = append(f.SlashCommands, sc)
	}
	for _, s := range sortedBy(cfg.Shortcuts, func(s Shortcut) string { return s.CallbackID }) {
		f.Shortcuts = append(f.Shortcuts, manifest.Shortcut{Name: s.Name, CallbackID: s.CallbackID, Description: s.Description, Type: s.Type})
	}
	if cfg.AssistantDescription != "" {
		f.AssistantView = &manifest.AssistantView{AssistantDescription: cfg.AssistantDescription}
		for _, p := range cfg.SuggestedPrompts {
			f.AssistantView.SuggestedPrompts = append(f.AssistantView.SuggestedPrompts,
				manifest.AssistantViewSuggestedPrompt{Title: p.Title, Message: p.Message})
		}
	}
	if f.BotUser == nil && f.AppHome == nil && f.AssistantView == nil && len(f.SlashCommands)+len(f.Shortcuts) == 0 {
		return nil
	}
	return f
}

func oauthConfig(cfg *Config, bot, user []string) *manifest.OAuthConfig {
	if len(bot)+len(user)+len(cfg.RedirectURLs) == 0 {
		return nil
	}
	o := &manifest.OAuthConfig{RedirectURLs: sortedUnique(cfg.RedirectURLs)}
	if len(bot)+len(user) > 0 {
		o.Scopes = &manifest.OAuthConfigScopes{Bot: bot, User: user}
	}
	return o
}

func settings(cfg *Config) *manifest.Settings {
	s := &manifest.Settings{
		SocketModeEnabled:    new(cfg.SocketMode),
		OrgDeployEnabled:     new(cfg.OrgDeploy),
		TokenRotationEnabled: new(cfg.TokenRotation),
	}
	if len(cfg.Functions) > 0 {
		s.FunctionRuntime = "remote"
		s.OrgDeployEnabled = new(true)
	}
	if len(cfg.BotEvents)+len(cfg.UserEvents) > 0 {
		s.EventSubscriptions = &manifest.EventSubscriptions{
			RequestURL: cfg.RequestURL,
			BotEvents:  sortedUnique(cfg.BotEvents),
			UserEvents: sortedUnique(cfg.UserEvents),
		}
	}
	if cfg.Interactivity || len(cfg.Shortcuts) > 0 {
		s.Interactivity = &manifest.Interactivity{IsEnabled: new(true), RequestURL: cfg.RequestURL}
		if cfg.OptionsLoad {
			s.Interactivity.MessageMenuOptionsURL = cfg.RequestURL
		}
	}
	if cfg.IncomingWebhook {
		s.IncomingWebhooks = &manifest.IncomingWebhooks{IncomingWebhooksEnabled: new(true)}
	}
	return s
}

func sortedBy[T any](in []T, key func(T) string) []T {
	out := slices.Clone(in)
	slices.SortStableFunc(out, func(a, b T) int { return strings.Compare(key(a), key(b)) })
	return out
}

func functions(fns []Function) (manifest.HermesFunctions, error) {
	if len(fns) == 0 {
		return nil, nil
	}
	out := make(manifest.HermesFunctions, len(fns))
	for _, f := range fns {
		if _, dup := out[f.CallbackID]; dup {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateFunction, f.CallbackID)
		}
		out[f.CallbackID] = &manifest.HermesFunctionsValue{
			Title: f.Title, Description: f.Description,
			InputParameters: parameters(f.Inputs), OutputParameters: parameters(f.Outputs),
		}
	}
	return out, nil
}

// parameters is never nil: Slack requires input_parameters and output_parameters, {} if empty.
func parameters(ps []Parameter) manifest.HermesTypes {
	out := make(manifest.HermesTypes, len(ps))
	for _, p := range ps {
		t := &manifest.HermesTypesType{Type: p.Type, Title: p.Title, Description: p.Description}
		if p.Required {
			t.IsRequired = new(true)
		}
		out[p.Name] = t
	}
	return out
}
