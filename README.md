# slacker

[![Go Reference](https://pkg.go.dev/badge/github.com/tx0tx/slacker.svg)](https://pkg.go.dev/github.com/tx0tx/slacker)
[![ci](https://github.com/tx0tx/slacker/actions/workflows/ci.yml/badge.svg)](https://github.com/tx0tx/slacker/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/tx0tx/slacker?filter=v*&sort=semver)](https://github.com/tx0tx/slacker/releases)
[![go](https://img.shields.io/github/go-mod/go-version/tx0tx/slacker)](go.mod)
[![license](https://img.shields.io/github/license/tx0tx/slacker)](LICENSE)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/tx0tx/slacker/badge)](https://scorecard.dev/viewer/?uri=github.com/tx0tx/slacker)

A Slack library for Go: Web API client, Block Kit builders, Events API / interactivity /
slash command listeners over HTTP or Socket Mode, and an app manifest generator that derives
exactly the OAuth scopes your app's features need from Slack's own specifications.

```sh
go get github.com/tx0tx/slacker
```

## Build an app; get its manifest

```go
a := app.New("Deploy Bot",
	app.SocketMode(),                        // or app.HTTP("https://example.com/slack")
	app.OnEvent("app_mention", onMention),
	app.OnEvent("message", onMessage),       // message.channels, .groups, .im, .mpim
	app.ConversationTypes(app.Public),       // ...narrowed to public channels
	app.OnBlockAction("approve", onApprove), // turns interactivity on
	app.WithSlashCommand(app.SlashCommand{Command: "/deploy", Description: "Deploy a service"}, onDeploy),
	app.UsesMethods("chat.postMessage", "reactions.add"),
)

m, err := a.Manifest() // validated against the manifest JSON Schema
yaml, _ := m.YAML()    // paste into api.slack.com/apps → App Manifest
// bot scopes: app_mentions:read, channels:history, chat:write, commands, reactions:write

// Serve it:
http.Handle("/slack", a.HTTPHandler(os.Getenv("SLACK_SIGNING_SECRET")))
// or: a.SocketModeClient(os.Getenv("SLACK_APP_TOKEN")).Run(ctx)
```

Events, block actions, shortcuts and `view_closed` are acknowledged at once and their
handlers run in the background (default timeout 5 minutes, at most 64 at a time), so a slow
handler never makes Slack retry. Redeliveries of an `event_id` already handled are dropped,
and `cb.Retry` says whether a delivery is a retry. Slash commands, view submissions and
options requests return a body, so they run before the response. Call `a.Shutdown(ctx)` on
exit to let running handlers finish; tune with `app.RouterOptions(events.WithHandlerTimeout(…), …)`.

Each feature adds exactly the scopes Slack documents for it, and nothing else; the same
options always produce byte-identical JSON and YAML. Where Slack lists alternative scopes
(one per conversation type), `ConversationTypes` picks which you get.

The same configuration can live in a file:

```sh
go run github.com/tx0tx/slacker/cmd/slackgen manifest -config deploy.json -format yaml
```

`deploy.json` is an `app.Config` (see `cmd/slackgen/testdata/deploy.json`).

## Call the Web API

```go
c := slack.New(os.Getenv("SLACK_BOT_TOKEN"))
_, err := c.PostMessage(ctx, &slack.Message{
	Channel: "C0123456789",
	Text:    "Deployed",
	Blocks:  blockkit.Blocks{blockkit.NewSection(blockkit.NewMrkdwn("*api* is live"))},
})

// Any method by name; unknown methods and missing required arguments are refused locally.
var out struct{ slack.Response; Channels []json.RawMessage `json:"channels"` }
err = c.Call(ctx, "conversations.list", map[string]string{"limit": "100"}, &out)
```

Typed helpers cover `PostMessage`, `UpdateMessage`, `DeleteMessage`, `PostEphemeral`,
`OpenView`, `PushView`, `UpdateView`, `PublishView`, `AddReaction`, `RemoveReaction` and
`UploadFile` (Slack's three-step upload). Cursor-paginated methods iterate:

```go
for ch, err := range slack.Items[Channel](ctx, c, "conversations.list", nil, "channels") { … }
```

HTTP 429 is retried after `Retry-After` using [`tx0tx/retry`](https://github.com/tx0tx/retry)
(`slack.WithRetryPolicy` takes your own `*retry.Policy`); failures are `*slack.APIError`,
`*slack.RateLimitedError` or `*slack.HTTPError`. Calls are paced by each method's documented rate-limit tier: a method may spend a minute's
quota at once, then waits for it to refill (`slack.WithoutPacing()` turns this off).
`slack.NewWebhook(url).Send(ctx, msg)`
posts to an incoming webhook.

## AI assistant and custom workflow steps

```go
a := app.New("Helper", app.SocketMode(),
	app.Assistant("Answers deploy questions", app.SuggestedPrompt{Title: "Status", Message: "What is deployed?"}),
	app.OnEvent("assistant_thread_started", onThread), // ev.Decode(&events.AssistantThreadEvent{})
	app.OnFunction(app.Function{ // declared in the manifest's functions, runtime "remote"
		CallbackID: "triage", Title: "Triage", Description: "Rates an incident",
		Inputs:  []app.Parameter{{Name: "summary", Type: "string", Title: "Summary", Required: true}},
		Outputs: []app.Parameter{{Name: "priority", Type: "string", Title: "Priority"}},
	}, func(ctx context.Context, fe *events.FunctionExecuted) (map[string]any, error) {
		return map[string]any{"priority": "high"}, nil // the router calls functions.completeSuccess
	}),
)
c.SetAssistantStatus(ctx, channel, threadTS, "is thinking…")
```

## Install into a workspace (OAuth)

```go
bot, user, _ := a.Scopes()
inst := oauth.New(oauth.Config{
	ClientID: id, ClientSecret: secret, RedirectURL: "https://example.com/slack/oauth",
	BotScopes: bot, UserScopes: user,
}, func(ctx context.Context, in *oauth.Installation) error { return save(ctx, in) })
http.Handle("/slack/install", inst.InstallHandler()) // state cookie, redirect to Slack
http.Handle("/slack/oauth", inst.CallbackHandler())  // check state, exchange code, save

// With app.TokenRotation(), tokens expire after 12 hours; this refreshes them 5 minutes early:
c := slack.New("", slack.WithTokenSource(inst.RotatingToken(in.Bot, saveToken)))
```

## Block Kit

`blockkit` has typed builders for blocks, elements, composition objects and surfaces, checks
Slack's documented limits locally (`ValidateBlocks`, `View.Validate`), and can ask Slack with
`blockkit.Validate(ctx, client, blocks)` (the `blocks.validate` method).

## Testing

```go
srv := slacktest.NewServer(t)                 // fake Web API; every method answers ok
srv.Reply("conversations.info", `{"ok":true,"channel":{"id":"C1"}}`)
c := srv.Client()                             // points at srv, pacing off
// ... run your code with c ...
srv.Calls("chat.postMessage")                 // forms sent, in order

h := a.HTTPHandler(secret)
h.ServeHTTP(rec, slacktest.EventRequest(secret, map[string]any{"type": "app_mention", "text": "hi"}))
```

## Packages

| Package | What |
| --- | --- |
| `pkg/app` | options → handlers + manifest + scopes |
| `pkg/slack` | Web API client, incoming webhooks |
| `pkg/blockkit` | Block Kit types, builders, validation |
| `pkg/events` | request signing, Events API, interactivity, slash commands, `Router` |
| `pkg/socketmode` | Socket Mode client (ack, reconnect, backoff) |
| `pkg/oauth` | OAuth v2 install flow, rotating tokens |
| `pkg/slacktest` | fake Web API server, signed request helpers for tests |
| `pkg/manifest` | manifest types and validation generated from the JSON Schema |
| `pkg/spec` | generated tables: methods, events, scopes per token type |

## Generated code

`make generate` regenerates `pkg/spec/tables_gen.go` and `pkg/manifest/manifest_gen.go` from the
pinned specifications in `api/` (sources and checksums in `api/SOURCES.md`). CI fails if
regeneration changes anything. `make ci` runs that check, lint and tests.
