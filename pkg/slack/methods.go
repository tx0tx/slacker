package slack

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/tx0tx/slacker/pkg/blockkit"
)

// AuthTestResponse is auth.test's answer.
type AuthTestResponse struct {
	Response
	URL    string `json:"url"`
	Team   string `json:"team"`
	User   string `json:"user"`
	TeamID string `json:"team_id"`
	UserID string `json:"user_id"`
	BotID  string `json:"bot_id,omitempty"`
}

// AuthTest checks the token and says who it belongs to.
func (c *Client) AuthTest(ctx context.Context) (*AuthTestResponse, error) {
	var out AuthTestResponse
	if err := c.Call(ctx, "auth.test", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Message is a chat.postMessage request. Text is the notification fallback when Blocks are set.
type Message struct {
	Channel        string          `json:"channel"`
	Text           string          `json:"text,omitempty"`
	Blocks         blockkit.Blocks `json:"blocks,omitempty"`
	ThreadTS       string          `json:"thread_ts,omitempty"`
	ReplyBroadcast bool            `json:"reply_broadcast,omitempty"`
	UnfurlLinks    *bool           `json:"unfurl_links,omitempty"`
	UnfurlMedia    *bool           `json:"unfurl_media,omitempty"`
	Mrkdwn         *bool           `json:"mrkdwn,omitempty"`
	Metadata       json.RawMessage `json:"metadata,omitempty"`
}

// PostMessageResponse is chat.postMessage's answer.
type PostMessageResponse struct {
	Response
	Channel string          `json:"channel"`
	TS      string          `json:"ts"`
	Message json.RawMessage `json:"message"`
}

// PostMessage validates the blocks against Block Kit's limits for messages and sends msg.
func (c *Client) PostMessage(ctx context.Context, msg *Message) (*PostMessageResponse, error) {
	if err := validateMessage("chat.postMessage", msg); err != nil {
		return nil, err
	}
	var out PostMessageResponse
	if err := c.Call(ctx, "chat.postMessage", msg, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ViewResponse is the answer of views.open, views.push, views.update and views.publish.
type ViewResponse struct {
	Response
	View json.RawMessage `json:"view"`
}

// OpenView opens a modal in reply to an interaction's trigger_id.
func (c *Client) OpenView(ctx context.Context, triggerID string, view *blockkit.View) (*ViewResponse, error) {
	return c.view(ctx, "views.open", map[string]any{"trigger_id": triggerID}, view)
}

// PublishView publishes a Home tab for userID.
func (c *Client) PublishView(ctx context.Context, userID string, view *blockkit.View) (*ViewResponse, error) {
	return c.view(ctx, "views.publish", map[string]any{"user_id": userID}, view)
}

func (c *Client) view(ctx context.Context, method string, args map[string]any, view *blockkit.View) (*ViewResponse, error) {
	if err := view.Validate(); err != nil {
		return nil, fmt.Errorf("slack: %s: %w", method, err)
	}
	args["view"] = view
	var out ViewResponse
	if err := c.Call(ctx, method, args, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateMessage replaces the message at ts in msg.Channel (chat.update). Only the fields
// set in msg change.
func (c *Client) UpdateMessage(ctx context.Context, ts string, msg *Message) (*PostMessageResponse, error) {
	if err := validateMessage("chat.update", msg); err != nil {
		return nil, err
	}
	args := struct {
		*Message
		TS string `json:"ts"`
	}{msg, ts}
	var out PostMessageResponse
	if err := c.Call(ctx, "chat.update", args, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteMessage deletes the message at ts in channel (chat.delete).
func (c *Client) DeleteMessage(ctx context.Context, channel, ts string) error {
	return c.Call(ctx, "chat.delete", map[string]string{"channel": channel, "ts": ts}, nil)
}

// PostEphemeralResponse is chat.postEphemeral's answer.
type PostEphemeralResponse struct {
	Response
	MessageTS string `json:"message_ts"`
}

// PostEphemeral shows msg to user only, in msg.Channel (chat.postEphemeral).
func (c *Client) PostEphemeral(ctx context.Context, user string, msg *Message) (*PostEphemeralResponse, error) {
	if err := validateMessage("chat.postEphemeral", msg); err != nil {
		return nil, err
	}
	args := struct {
		*Message
		User string `json:"user"`
	}{msg, user}
	var out PostEphemeralResponse
	if err := c.Call(ctx, "chat.postEphemeral", args, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func validateMessage(method string, msg *Message) error {
	if len(msg.Blocks) == 0 {
		return nil
	}
	if err := blockkit.ValidateBlocks(blockkit.SurfaceMessage, msg.Blocks); err != nil {
		return fmt.Errorf("slack: %s: %w", method, err)
	}
	return nil
}

// UpdateView replaces the view viewID (views.update). A non-empty hash makes Slack refuse
// the update if the view changed since that hash was issued.
func (c *Client) UpdateView(ctx context.Context, viewID, hash string, view *blockkit.View) (*ViewResponse, error) {
	args := map[string]any{"view_id": viewID}
	if hash != "" {
		args["hash"] = hash
	}
	return c.view(ctx, "views.update", args, view)
}

// PushView pushes a view onto the modal stack in reply to a trigger_id (views.push).
func (c *Client) PushView(ctx context.Context, triggerID string, view *blockkit.View) (*ViewResponse, error) {
	return c.view(ctx, "views.push", map[string]any{"trigger_id": triggerID}, view)
}

// AddReaction adds the emoji name (without colons) to the message at ts (reactions.add).
func (c *Client) AddReaction(ctx context.Context, channel, ts, name string) error {
	return c.Call(ctx, "reactions.add", map[string]string{"channel": channel, "timestamp": ts, "name": name}, nil)
}

// RemoveReaction removes the emoji name from the message at ts (reactions.remove).
func (c *Client) RemoveReaction(ctx context.Context, channel, ts, name string) error {
	return c.Call(ctx, "reactions.remove", map[string]string{"channel": channel, "timestamp": ts, "name": name}, nil)
}
