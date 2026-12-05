package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"slices"
	"testing"

	"github.com/tx0tx/slacker/pkg/app"
	"github.com/tx0tx/slacker/pkg/events"
	"github.com/tx0tx/slacker/pkg/spec"
)

var update = flag.Bool("update", false, "rewrite golden files")

func noopEvent(context.Context, *events.EventCallback, *events.Event) error { return nil }

func noopAction(context.Context, *events.Interaction, events.BlockAction) error { return nil }

func noopCommand(context.Context, *events.SlashCommand) (*events.Response, error) { return nil, nil }

func noopShortcut(context.Context, *events.Interaction) error { return nil }

func deployBot() *app.App {
	return app.New("Deploy Bot",
		app.Description("Ships services"),
		app.SocketMode(),
		app.OnEvent("app_mention", noopEvent),
		app.OnEvent("message", noopEvent),
		app.ConversationTypes(app.Public, app.Private),
		app.OnBlockAction("approve", noopAction),
		app.WithSlashCommand(app.SlashCommand{Command: "/deploy", Description: "Deploy a service", UsageHint: "[service]"}, noopCommand),
		app.WithShortcut(app.Shortcut{Name: "Deploy", CallbackID: "deploy", Description: "Start a deploy", Type: "global"}, noopShortcut),
		app.UsesMethods("chat.postMessage", "conversations.history", "conversations.setTopic"),
		app.WithIncomingWebhook(),
		app.HomeTab(),
	)
}

func encode(t *testing.T, a *app.App) (string, string) {
	t.Helper()
	m, err := a.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	j, err := m.JSON()
	if err != nil {
		t.Fatal(err)
	}
	y, err := m.YAML()
	if err != nil {
		t.Fatal(err)
	}
	return string(j), string(y)
}

func TestManifestIsByteIdentical(t *testing.T) {
	t.Parallel()
	j0, y0 := encode(t, deployBot())
	for range 20 {
		j, y := encode(t, deployBot())
		if j != j0 || y != y0 {
			t.Fatal("the same constructors gave a different manifest")
		}
	}
	// Options given in another order describe the same deployment.
	reordered := app.New("Deploy Bot",
		app.HomeTab(), app.WithIncomingWebhook(),
		app.UsesMethods("conversations.setTopic", "chat.postMessage", "conversations.history"),
		app.WithShortcut(app.Shortcut{Name: "Deploy", CallbackID: "deploy", Description: "Start a deploy", Type: "global"}, noopShortcut),
		app.WithSlashCommand(app.SlashCommand{Command: "/deploy", Description: "Deploy a service", UsageHint: "[service]"}, noopCommand),
		app.OnBlockAction("approve", noopAction),
		app.ConversationTypes(app.Private, app.Public),
		app.OnEvent("message", noopEvent), app.OnEvent("app_mention", noopEvent),
		app.SocketMode(), app.Description("Ships services"),
	)
	if j, y := encode(t, reordered); j != j0 || y != y0 {
		t.Fatal("option order changed the manifest")
	}
}

func TestGoldenManifest(t *testing.T) {
	t.Parallel()
	j, y := encode(t, deployBot())
	for file, got := range map[string]string{"testdata/deploy_bot.json": j, "testdata/deploy_bot.yaml": y} {
		if *update {
			if err := os.WriteFile(file, []byte(got), 0o600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if string(want) != got {
			t.Errorf("%s differs (go test ./app -update to rewrite):\n%s", file, got)
		}
	}
}

func botScopes(t *testing.T, opts ...app.Option) []string {
	t.Helper()
	bot, _, err := app.New("x", append([]app.Option{app.SocketMode()}, opts...)...).Scopes()
	if err != nil {
		t.Fatal(err)
	}
	return bot
}

// TestEachFeatureAddsExactlyItsScopes checks each feature against the generated tables.
func TestEachFeatureAddsExactlyItsScopes(t *testing.T) {
	t.Parallel()
	method := func(name string) []string {
		m, ok := spec.LookupMethod(name)
		if !ok {
			t.Fatalf("no method %s", name)
		}
		return m.Scopes[spec.Bot]
	}
	event := func(name string) []string {
		e, ok := spec.LookupEvent(name)
		if !ok {
			t.Fatalf("no event %s", name)
		}
		return e.Scopes
	}
	tests := []struct {
		name string
		opt  app.Option
		want []string
	}{
		{"nothing", app.HomeTab(), nil},
		{"interactivity alone", app.OnBlockAction("a", noopAction), nil},
		{"app_mention", app.OnEvent("app_mention", noopEvent), event("app_mention")},
		{"app_home_opened needs none", app.OnEvent("app_home_opened", noopEvent), nil},
		{"chat.postMessage", app.UsesMethods("chat.postMessage"), method("chat.postMessage")},
		{"auth.test needs none", app.UsesMethods("auth.test"), nil},
		{"views.open needs none", app.UsesMethods("views.open"), nil},
		{"slash command", app.WithSlashCommand(app.SlashCommand{Command: "/a", Description: "b"}, noopCommand), []string{app.ScopeCommands}},
		{"shortcut", app.WithShortcut(app.Shortcut{Name: "n", CallbackID: "c", Description: "d", Type: "message"}, noopShortcut), []string{app.ScopeCommands}},
		{"incoming webhook", app.WithIncomingWebhook(), []string{app.ScopeIncomingWebhook}},
		{
			"message events, all conversation types", app.OnEvent("message", noopEvent),
			sorted(event("message.channels"), event("message.groups"), event("message.im"), event("message.mpim")),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := botScopes(t, tt.opt)
			if !slices.Equal(got, sorted(tt.want)) {
				t.Fatalf("scopes = %v, want %v", got, sorted(tt.want))
			}
		})
	}
}

func sorted(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestConversationTypesNarrowAlternatives(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		types []app.ConversationType
		want  []string
	}{
		{"public only", []app.ConversationType{app.Public}, []string{"channels:history", "channels:write.topic"}},
		{"im only", []app.ConversationType{app.IM}, []string{"im:history", "im:write.topic"}},
		{"all", nil, []string{
			"channels:history", "channels:write.topic", "groups:history", "groups:write.topic",
			"im:history", "im:write.topic", "mpim:history", "mpim:write.topic",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := botScopes(t, app.UsesMethods("conversations.history", "conversations.setTopic"), app.ConversationTypes(tt.types...))
			if !slices.Equal(got, tt.want) {
				t.Fatalf("scopes = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestNoUnusedScope: the scopes of all features together are exactly the union of each
// feature's scopes, so nothing is added that no feature asked for.
func TestNoUnusedScope(t *testing.T) {
	t.Parallel()
	opts := []app.Option{
		app.OnEvent("app_mention", noopEvent),
		app.UsesMethods("chat.postMessage", "reactions.add"),
		app.WithIncomingWebhook(),
		app.WithSlashCommand(app.SlashCommand{Command: "/a", Description: "b"}, noopCommand),
	}
	union := make([]string, 0, len(opts))
	for _, o := range opts {
		union = append(union, botScopes(t, o)...)
	}
	if got := botScopes(t, opts...); !slices.Equal(got, sorted(union)) {
		t.Fatalf("all features = %v, union of each = %v", got, sorted(union))
	}
}

func TestManifestErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		a    *app.App
		want error
	}{
		{"unknown event", app.New("x", app.SocketMode(), app.WithEvents("no_such_event")), app.ErrUnknownEvent},
		{"RTM-only event", app.New("x", app.SocketMode(), app.WithEvents("hello")), app.ErrUnknownEvent},
		{"unknown method", app.New("x", app.UsesMethods("chat.noSuchMethod")), app.ErrUnknownMethod},
		{"user-only method with a bot token", app.New("x", app.UsesMethods("admin.apps.approve")), app.ErrTokenType},
		{"user-only scope as bot", app.New("x", app.ExtraBotScopes("admin")), app.ErrTokenType},
		{"unknown scope", app.New("x", app.ExtraBotScopes("nope:read")), app.ErrUnknownScope},
		{"events without transport", app.New("x", app.WithEvents("app_mention")), app.ErrTransport},
		{"both transports", app.New("x", app.SocketMode(), app.HTTP("https://example.com/slack")), app.ErrTransport},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := tt.a.Manifest(); !errors.Is(err, tt.want) {
				t.Fatalf("Manifest() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestHTTPTransportSetsRequestURLs(t *testing.T) {
	t.Parallel()
	const u = "https://example.com/slack"
	a := app.New("x", app.HTTP(u), app.OnEvent("app_mention", noopEvent),
		app.WithSlashCommand(app.SlashCommand{Command: "/a", Description: "b"}, noopCommand),
		app.OnBlockSuggestion("pick", func(context.Context, *events.Interaction) (*events.OptionsResponse, error) { return nil, nil }))
	m, err := a.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	s := m.Settings
	if s.EventSubscriptions.RequestURL != u || s.Interactivity.RequestURL != u ||
		s.Interactivity.MessageMenuOptionsURL != u || m.Features.SlashCommands[0].URL != u || *s.SocketModeEnabled {
		t.Fatalf("request URLs not set: %+v %+v", s, m.Features.SlashCommands)
	}
}

func TestConfigRoundTripsThroughJSON(t *testing.T) {
	t.Parallel()
	a := deployBot()
	b, err := json.Marshal(a.Config())
	if err != nil {
		t.Fatal(err)
	}
	var cfg app.Config
	if err = json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	j0, y0 := encode(t, a)
	if j, y := encode(t, app.FromConfig(cfg)); j != j0 || y != y0 {
		t.Fatal("FromConfig(Config()) gave a different manifest")
	}
}

func TestRouterGetsTheHandlers(t *testing.T) {
	t.Parallel()
	r := deployBot().Router()
	if !slices.Equal(r.EventTypes(), []string{"app_mention", "message"}) || !slices.Equal(r.SlashCommands(), []string{"/deploy"}) || !r.HasInteractivity() {
		t.Fatalf("router: events %v commands %v", r.EventTypes(), r.SlashCommands())
	}
}

func TestFeatureScopesAreDocumented(t *testing.T) {
	t.Parallel()
	for scope, tok := range map[string]spec.TokenType{
		app.ScopeCommands: spec.Bot, app.ScopeIncomingWebhook: spec.Bot, app.ScopeConnectionsWrite: spec.AppLevel,
	} {
		s, ok := spec.LookupScope(scope)
		if !ok || !s.Allows(tok) {
			t.Errorf("scope %s is not documented for %s tokens", scope, tok)
		}
	}
}

func TestRouterOptionsAndShutdown(t *testing.T) {
	got := make(chan error, 1)
	a := app.New("x",
		app.RouterOptions(events.WithOnError(func(_ context.Context, err error) { got <- err })),
		app.OnEvent("app_mention", func(context.Context, *events.EventCallback, *events.Event) error { return errors.New("boom") }),
	)

	if _, err := a.Router().HandleEventsAPI(t.Context(), []byte(`{"type":"event_callback","event":{"type":"app_mention"}}`)); err != nil {
		t.Fatal(err)
	}

	if err := a.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := <-got; err == nil {
		t.Fatal("OnError not called")
	}
}

func TestAssistantAndFunctionInManifest(t *testing.T) {
	a := app.New("Helper",
		app.SocketMode(),
		app.Assistant("Answers deploy questions", app.SuggestedPrompt{Title: "Status", Message: "What is deployed?"}),
		app.OnFunction(app.Function{
			CallbackID: "triage", Title: "Triage", Description: "Rates an incident",
			Inputs:  []app.Parameter{{Name: "summary", Type: "string", Title: "Summary", Required: true}},
			Outputs: []app.Parameter{{Name: "priority", Type: "string", Title: "Priority"}},
		}, func(context.Context, *events.FunctionExecuted) (map[string]any, error) { return nil, nil }),
	)

	m, err := a.Manifest()
	if err != nil {
		t.Fatal(err)
	}

	av := m.Features.AssistantView
	if av == nil || av.AssistantDescription != "Answers deploy questions" || len(av.SuggestedPrompts) != 1 {
		t.Fatalf("assistant view %+v", av)
	}

	if !slices.Contains(m.OAuthConfig.Scopes.Bot, app.ScopeAssistantWrite) {
		t.Fatalf("bot scopes %v", m.OAuthConfig.Scopes.Bot)
	}

	if !slices.Contains(m.Settings.EventSubscriptions.BotEvents, "function_executed") {
		t.Fatalf("bot events %v", m.Settings.EventSubscriptions.BotEvents)
	}
}

func TestFunctionsAreDeclaredInManifest(t *testing.T) {
	a := app.New("Helper", app.SocketMode(),
		app.OnFunction(app.Function{
			CallbackID: "triage", Title: "Triage", Description: "Rates an incident",
			Inputs: []app.Parameter{{Name: "summary", Type: "string", Title: "Summary", Required: true}},
		}, func(context.Context, *events.FunctionExecuted) (map[string]any, error) { return nil, nil }),
	)

	m, err := a.Manifest()
	if err != nil {
		t.Fatal(err)
	}

	f := m.Functions["triage"]
	if f == nil || f.Title != "Triage" || f.OutputParameters == nil || len(f.OutputParameters) != 0 {
		t.Fatalf("function %+v", f)
	}

	in := f.InputParameters["summary"]
	if in == nil || in.Type != "string" || in.IsRequired == nil || !*in.IsRequired {
		t.Fatalf("input %+v", in)
	}

	if s := m.Settings; s.FunctionRuntime != "remote" || s.OrgDeployEnabled == nil || !*s.OrgDeployEnabled {
		t.Fatalf("settings runtime %q org deploy %v", s.FunctionRuntime, s.OrgDeployEnabled)
	}

	if !slices.Contains(m.Settings.EventSubscriptions.BotEvents, "function_executed") {
		t.Fatalf("bot events %v", m.Settings.EventSubscriptions.BotEvents)
	}
}

func TestDuplicateFunctionIsAnError(t *testing.T) {
	fn := app.Function{CallbackID: "triage", Title: "T", Description: "D"}
	a := app.FromConfig(app.Config{Name: "x", SocketMode: true, Functions: []app.Function{fn, fn}})

	if _, err := a.Manifest(); !errors.Is(err, app.ErrDuplicateFunction) {
		t.Fatalf("err = %v", err)
	}
}
