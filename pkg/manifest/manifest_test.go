package manifest_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/tx0tx/slacker/pkg/manifest"
)

// The two fixtures are slackapi/manifest-schema's own v1 test manifests (tests/manifests/v1).
func TestParseOfficialFixtures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		file    string
		wantErr bool
	}{
		{"testdata/slackapi_v1_valid.json", false},
		{"testdata/slackapi_v1_invalid.json", true},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			t.Parallel()
			b, err := os.ReadFile(tt.file)
			if err != nil {
				t.Fatal(err)
			}
			_, err = manifest.Parse(b)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, manifest.ErrInvalid) {
				t.Fatalf("error %v does not match ErrInvalid", err)
			}
		})
	}
}

func valid() *manifest.Manifest {
	return &manifest.Manifest{DisplayInformation: &manifest.DisplayInformation{Name: "App"}}
}

func TestValidateConstraints(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		mutate   func(m *manifest.Manifest)
		wantPath string
	}{
		{"valid", func(*manifest.Manifest) {}, ""},
		{"missing display_information", func(m *manifest.Manifest) { m.DisplayInformation = nil }, "display_information"},
		{"empty name", func(m *manifest.Manifest) { m.DisplayInformation.Name = "" }, "display_information.name"},
		{"name at 35", func(m *manifest.Manifest) { m.DisplayInformation.Name = strings.Repeat("a", 35) }, ""},
		{"name at 36", func(m *manifest.Manifest) { m.DisplayInformation.Name = strings.Repeat("a", 36) }, "display_information.name"},
		{"name counts characters not bytes", func(m *manifest.Manifest) { m.DisplayInformation.Name = strings.Repeat("é", 35) }, ""},
		{"background colour pattern", func(m *manifest.Manifest) { m.DisplayInformation.BackgroundColor = "red" }, "display_information.background_color"},
		{"slash command without slash", func(m *manifest.Manifest) {
			m.Features = &manifest.Features{SlashCommands: []manifest.SlashCommand{{Command: "deploy", Description: "d"}}}
		}, "features.slash_commands[0].command"},
		{"shortcut type enum", func(m *manifest.Manifest) {
			m.Features = &manifest.Features{Shortcuts: []manifest.Shortcut{{Name: "n", CallbackID: "c", Description: "d", Type: "other"}}}
		}, "features.shortcuts[0].type"},
		{"too many shortcuts", func(m *manifest.Manifest) {
			s := make([]manifest.Shortcut, 0, 11)
			for range 11 {
				s = append(s, manifest.Shortcut{Name: "n", CallbackID: "c", Description: "d", Type: "global"})
			}
			m.Features = &manifest.Features{Shortcuts: s}
		}, "features.shortcuts"},
		{"duplicate bot event", func(m *manifest.Manifest) {
			m.Settings = &manifest.Settings{EventSubscriptions: &manifest.EventSubscriptions{BotEvents: []string{"app_mention", "app_mention"}}}
		}, "settings.event_subscriptions.bot_events[1]"},
		{"interactivity needs is_enabled", func(m *manifest.Manifest) {
			m.Settings = &manifest.Settings{Interactivity: &manifest.Interactivity{}}
		}, "settings.interactivity.is_enabled"},
		{"request url scheme", func(m *manifest.Manifest) {
			m.Settings = &manifest.Settings{Interactivity: &manifest.Interactivity{IsEnabled: new(true), RequestURL: "ftp://x"}}
		}, "settings.interactivity.request_url"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := valid()
			tt.mutate(m)
			err := m.Validate()
			if tt.wantPath == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var ve *manifest.ValidationError
			if !errors.As(err, &ve) || ve.Path != tt.wantPath {
				t.Fatalf("Validate() = %v, want an error at %s", err, tt.wantPath)
			}
			if !errors.Is(err, manifest.ErrInvalid) {
				t.Fatal("error does not match ErrInvalid")
			}
		})
	}
}

func TestYAMLQuotesAndNesting(t *testing.T) {
	t.Parallel()
	m := valid()
	m.DisplayInformation.Description = "on: \"yes\"\nnext"
	m.Features = &manifest.Features{
		BotUser:       &manifest.BotUser{DisplayName: "bot", AlwaysOnline: new(false)},
		SlashCommands: []manifest.SlashCommand{{Command: "/a", Description: "b"}},
	}
	got, err := m.YAML()
	if err != nil {
		t.Fatal(err)
	}
	want := `display_information:
  description: "on: \"yes\"\nnext"
  name: "App"
features:
  bot_user:
    always_online: false
    display_name: "bot"
  slash_commands:
    - command: "/a"
      description: "b"
`
	if string(got) != want {
		t.Fatalf("YAML() =\n%s\nwant\n%s", got, want)
	}
}

func TestEncodingIsStable(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("testdata/slackapi_v1_valid.json")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := manifest.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	j1, _ := m1.JSON()
	m2, err := manifest.Parse(j1)
	if err != nil {
		t.Fatal(err)
	}
	j2, _ := m2.JSON()
	y1, _ := m1.YAML()
	y2, _ := m2.YAML()
	if !bytes.Equal(j1, j2) || !bytes.Equal(y1, y2) {
		t.Fatal("re-encoding a parsed manifest changed its bytes")
	}
}

// A step with no inputs or outputs declares them as {}; only a missing key is invalid.
func TestFunctionParametersMayBeEmpty(t *testing.T) {
	t.Parallel()
	const base = `{"_metadata":{"major_version":1},"display_information":{"name":"x"},` +
		`"functions":{"ping":{"title":"Ping","description":"d"%s}}}`
	if _, err := manifest.Parse([]byte(fmt.Sprintf(base, `,"input_parameters":{},"output_parameters":{}`))); err != nil {
		t.Fatalf("empty parameters: %v", err)
	}
	if _, err := manifest.Parse([]byte(fmt.Sprintf(base, `,"input_parameters":{}`))); !errors.Is(err, manifest.ErrInvalid) {
		t.Fatalf("missing output_parameters: err = %v", err)
	}
}
