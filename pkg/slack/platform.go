package slack

import (
	"context"
	"encoding/json"
	"fmt"
)

// SetAssistantStatus shows status (such as "is thinking…") in an assistant thread; an empty
// status clears it (assistant.threads.setStatus).
func (c *Client) SetAssistantStatus(ctx context.Context, channel, threadTS, status string) error {
	return c.Call(ctx, "assistant.threads.setStatus",
		map[string]string{"channel_id": channel, "thread_ts": threadTS, "status": status}, nil)
}

// SetAssistantTitle names an assistant thread in the user's history (assistant.threads.setTitle).
func (c *Client) SetAssistantTitle(ctx context.Context, channel, threadTS, title string) error {
	return c.Call(ctx, "assistant.threads.setTitle",
		map[string]string{"channel_id": channel, "thread_ts": threadTS, "title": title}, nil)
}

// SuggestedPrompt is one prompt offered in an assistant thread.
type SuggestedPrompt struct {
	Title   string `json:"title"`
	Message string `json:"message"`
}

// SetSuggestedPrompts offers up to four prompts in an assistant thread, under an optional
// title (assistant.threads.setSuggestedPrompts).
func (c *Client) SetSuggestedPrompts(ctx context.Context, channel, threadTS, title string, prompts ...SuggestedPrompt) error {
	encoded, err := json.Marshal(prompts)
	if err != nil {
		return fmt.Errorf("slack: assistant.threads.setSuggestedPrompts: %w", err)
	}
	args := map[string]string{"channel_id": channel, "prompts": string(encoded)}
	if threadTS != "" {
		args["thread_ts"] = threadTS
	}
	if title != "" {
		args["title"] = title
	}
	return c.Call(ctx, "assistant.threads.setSuggestedPrompts", args, nil)
}

// CompleteFunction reports a custom workflow step as done with its outputs
// (functions.completeSuccess). Call it with the step's bot_access_token.
func (c *Client) CompleteFunction(ctx context.Context, executionID string, outputs map[string]any) error {
	if outputs == nil {
		outputs = map[string]any{}
	}
	encoded, err := json.Marshal(outputs)
	if err != nil {
		return fmt.Errorf("slack: functions.completeSuccess: %w", err)
	}
	return c.Call(ctx, "functions.completeSuccess",
		map[string]string{"function_execution_id": executionID, "outputs": string(encoded)}, nil)
}

// FailFunction reports a custom workflow step as failed with a message shown to the
// workflow's builder (functions.completeError).
func (c *Client) FailFunction(ctx context.Context, executionID, message string) error {
	return c.Call(ctx, "functions.completeError",
		map[string]string{"function_execution_id": executionID, "error": message}, nil)
}
