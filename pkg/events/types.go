package events

import (
	"encoding/json"
	"fmt"
)

// Authorization describes an installation the event is visible to.
type Authorization struct {
	EnterpriseID        string `json:"enterprise_id"`
	TeamID              string `json:"team_id"`
	UserID              string `json:"user_id"`
	IsBot               bool   `json:"is_bot"`
	IsEnterpriseInstall bool   `json:"is_enterprise_install"`
}

// EventCallback is the outer Events API envelope, also used for
// url_verification requests.
type EventCallback struct {
	Token              string          `json:"token"`
	TeamID             string          `json:"team_id"`
	APIAppID           string          `json:"api_app_id"`
	Type               string          `json:"type"`
	EventID            string          `json:"event_id"`
	Challenge          string          `json:"challenge"`
	EventTime          int64           `json:"event_time"`
	Event              json.RawMessage `json:"event"`
	Authorizations     []Authorization `json:"authorizations"`
	IsExtSharedChannel bool            `json:"is_ext_shared_channel"`
	EventContext       string          `json:"event_context"`
	// Retry is set by the router from the transport: X-Slack-Retry-Num and
	// X-Slack-Retry-Reason over HTTP, retry_attempt and retry_reason in Socket Mode.
	Retry Retry `json:"-"`
}

// Event holds the fields most inner events share. Raw is the whole inner
// event, for decoding type specific fields.
type Event struct {
	Type        string          `json:"type"`
	Subtype     string          `json:"subtype"`
	User        string          `json:"user"`
	BotID       string          `json:"bot_id"`
	Channel     string          `json:"channel"`
	ChannelType string          `json:"channel_type"`
	Text        string          `json:"text"`
	TS          string          `json:"ts"`
	ThreadTS    string          `json:"thread_ts"`
	EventTS     string          `json:"event_ts"`
	Team        string          `json:"team"`
	Raw         json.RawMessage `json:"-"`
}

// TextObject is a Block Kit text object as it appears in options.
type TextObject struct {
	Type  string `json:"type,omitempty"`
	Text  string `json:"text"`
	Emoji bool   `json:"emoji,omitempty"`
}

// Option is a selectable option in a select menu, checkbox group or radio group.
type Option struct {
	Text        TextObject  `json:"text"`
	Value       string      `json:"value"`
	Description *TextObject `json:"description,omitempty"`
}

// OptionGroup groups options in an options response.
type OptionGroup struct {
	Label   TextObject `json:"label"`
	Options []Option   `json:"options"`
}

// Team identifies the workspace an interaction came from.
type Team struct {
	ID     string `json:"id"`
	Domain string `json:"domain"`
}

// User identifies the person who triggered an interaction.
type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
	TeamID   string `json:"team_id"`
}

// Channel identifies the conversation an interaction happened in.
type Channel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ActionState is the current value of one input in a view's state.
type ActionState struct {
	Type                  string   `json:"type"`
	Value                 string   `json:"value"`
	SelectedOption        *Option  `json:"selected_option"`
	SelectedOptions       []Option `json:"selected_options"`
	SelectedUser          string   `json:"selected_user"`
	SelectedUsers         []string `json:"selected_users"`
	SelectedChannel       string   `json:"selected_channel"`
	SelectedChannels      []string `json:"selected_channels"`
	SelectedConversation  string   `json:"selected_conversation"`
	SelectedConversations []string `json:"selected_conversations"`
	SelectedDate          string   `json:"selected_date"`
	SelectedTime          string   `json:"selected_time"`
}

// ViewState holds a view's input values, keyed by block id then action id.
type ViewState struct {
	Values map[string]map[string]ActionState `json:"values"`
}

// View is the modal or home tab view in a view_submission, view_closed or
// block_actions payload.
type View struct {
	ID              string    `json:"id"`
	Type            string    `json:"type"`
	CallbackID      string    `json:"callback_id"`
	PrivateMetadata string    `json:"private_metadata"`
	Hash            string    `json:"hash"`
	State           ViewState `json:"state"`
}

// BlockAction is one action in a block_actions payload.
type BlockAction struct {
	Type                  string   `json:"type"`
	ActionID              string   `json:"action_id"`
	BlockID               string   `json:"block_id"`
	Value                 string   `json:"value"`
	ActionTS              string   `json:"action_ts"`
	SelectedOption        *Option  `json:"selected_option"`
	SelectedOptions       []Option `json:"selected_options"`
	SelectedUser          string   `json:"selected_user"`
	SelectedUsers         []string `json:"selected_users"`
	SelectedChannel       string   `json:"selected_channel"`
	SelectedChannels      []string `json:"selected_channels"`
	SelectedConversation  string   `json:"selected_conversation"`
	SelectedConversations []string `json:"selected_conversations"`
	SelectedDate          string   `json:"selected_date"`
	SelectedTime          string   `json:"selected_time"`
	InitialDate           string   `json:"initial_date"`
}

// Interaction is any interactive payload: block_actions, block_suggestion,
// view_submission, view_closed, shortcut or message_action. Raw is the whole
// payload, for fields not modelled here.
type Interaction struct {
	Type        string          `json:"type"`
	Team        Team            `json:"team"`
	User        User            `json:"user"`
	Channel     Channel         `json:"channel"`
	APIAppID    string          `json:"api_app_id"`
	Token       string          `json:"token"`
	TriggerID   string          `json:"trigger_id"`
	ResponseURL string          `json:"response_url"`
	CallbackID  string          `json:"callback_id"`
	Actions     []BlockAction   `json:"actions"`
	View        *View           `json:"view"`
	Message     json.RawMessage `json:"message"`
	Container   json.RawMessage `json:"container"`
	ActionID    string          `json:"action_id"`
	BlockID     string          `json:"block_id"`
	Value       string          `json:"value"`
	Raw         json.RawMessage `json:"-"`
}

// SlashCommand is a slash command invocation. The tags are the keys Slack uses
// in its form encoded request and in Socket Mode payloads.
type SlashCommand struct {
	Command             string `json:"command"`
	Text                string `json:"text"`
	ResponseURL         string `json:"response_url"`
	TriggerID           string `json:"trigger_id"`
	UserID              string `json:"user_id"`
	UserName            string `json:"user_name"`
	TeamID              string `json:"team_id"`
	TeamDomain          string `json:"team_domain"`
	ChannelID           string `json:"channel_id"`
	ChannelName         string `json:"channel_name"`
	EnterpriseID        string `json:"enterprise_id"`
	EnterpriseName      string `json:"enterprise_name"`
	IsEnterpriseInstall string `json:"is_enterprise_install"`
	APIAppID            string `json:"api_app_id"`
}

// Response is the reply to a slash command or message interaction.
type Response struct {
	ResponseType    string          `json:"response_type,omitempty"`
	Text            string          `json:"text,omitempty"`
	Blocks          json.RawMessage `json:"blocks,omitempty"`
	ReplaceOriginal bool            `json:"replace_original,omitempty"`
	DeleteOriginal  bool            `json:"delete_original,omitempty"`
}

// ViewResponse is the reply to a view_submission.
type ViewResponse struct {
	ResponseAction string            `json:"response_action,omitempty"`
	Errors         map[string]string `json:"errors,omitempty"`
	View           json.RawMessage   `json:"view,omitempty"`
}

// OptionsResponse is the reply to a block_suggestion.
type OptionsResponse struct {
	Options      []Option      `json:"options,omitempty"`
	OptionGroups []OptionGroup `json:"option_groups,omitempty"`
}

// Decode unmarshals the whole inner event into v, for fields Event does not model.
func (ev *Event) Decode(v any) error {
	if err := json.Unmarshal(ev.Raw, v); err != nil {
		return fmt.Errorf("%w: %s event: %w", ErrMalformed, ev.Type, err)
	}

	return nil
}

// AssistantThreadEvent is assistant_thread_started or assistant_thread_context_changed;
// decode it with Event.Decode.
type AssistantThreadEvent struct {
	Type            string          `json:"type"`
	AssistantThread AssistantThread `json:"assistant_thread"`
	EventTS         string          `json:"event_ts"`
}

// AssistantThread is the thread a user opened with the app's assistant.
type AssistantThread struct {
	UserID    string `json:"user_id"`
	ChannelID string `json:"channel_id"`
	ThreadTS  string `json:"thread_ts"`
	// Context is the channel the user was viewing when they opened the thread.
	Context struct {
		ChannelID    string `json:"channel_id"`
		TeamID       string `json:"team_id"`
		EnterpriseID string `json:"enterprise_id"`
	} `json:"context"`
}

// FunctionExecuted is a function_executed event: a workflow reached one of the app's
// custom steps.
type FunctionExecuted struct {
	Function struct {
		ID          string `json:"id"`
		CallbackID  string `json:"callback_id"`
		Title       string `json:"title"`
		Description string `json:"description"`
		AppID       string `json:"app_id"`
	} `json:"function"`
	Inputs              map[string]json.RawMessage `json:"inputs"`
	FunctionExecutionID string                     `json:"function_execution_id"`
	WorkflowExecutionID string                     `json:"workflow_execution_id"`
	EventTS             string                     `json:"event_ts"`
	// BotAccessToken is a token valid for this execution only; the router uses it to
	// complete the step.
	BotAccessToken string `json:"bot_access_token"`
}
