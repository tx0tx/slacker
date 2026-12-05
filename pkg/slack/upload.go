package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

// ErrUploadLength is returned when FileUpload.Length is not positive.
var ErrUploadLength = errors.New("slack: upload: Length must be the content size in bytes")

// FileUpload is one file to upload with UploadFile.
type FileUpload struct {
	// Filename and Content are required; Length must be Content's exact size in bytes.
	Filename string
	Content  io.Reader
	Length   int64
	// Title defaults to Filename. AltText describes an image for screen readers.
	Title   string
	AltText string
	// Channel shares the file there, in the thread ThreadTS if set, with InitialComment.
	// Without Channel the file is uploaded privately.
	Channel        string
	ThreadTS       string
	InitialComment string
}

// UploadedFile is one file in files.completeUploadExternal's answer.
type UploadedFile struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// UploadFile uploads f the way Slack requires since files.upload was retired: it asks
// files.getUploadURLExternal for an upload URL, sends the content there, and finishes with
// files.completeUploadExternal. The content is streamed once and is not retried. Sending it
// ignores the HTTP client's overall Timeout, which a large file can outlast: bound it with ctx.
func (c *Client) UploadFile(ctx context.Context, f *FileUpload) (*UploadedFile, error) {
	if f.Length <= 0 {
		return nil, ErrUploadLength
	}
	args := map[string]string{"filename": f.Filename, "length": strconv.FormatInt(f.Length, 10)}
	if f.AltText != "" {
		args["alt_txt"] = f.AltText
	}
	var target struct {
		Response
		UploadURL string `json:"upload_url"`
		FileID    string `json:"file_id"`
	}
	if err := c.Call(ctx, "files.getUploadURLExternal", args, &target); err != nil {
		return nil, err
	}
	if err := c.sendUpload(ctx, target.UploadURL, f); err != nil {
		return nil, err
	}
	title := f.Title
	if title == "" {
		title = f.Filename
	}
	files, encErr := json.Marshal([]UploadedFile{{ID: target.FileID, Title: title}})
	if encErr != nil {
		return nil, fmt.Errorf("slack: files.completeUploadExternal: %w", encErr)
	}
	done := map[string]string{"files": string(files)}
	for k, v := range map[string]string{"channel_id": f.Channel, "thread_ts": f.ThreadTS, "initial_comment": f.InitialComment} {
		if v != "" {
			done[k] = v
		}
	}
	var out struct {
		Response
		Files []UploadedFile `json:"files"`
	}
	if err := c.Call(ctx, "files.completeUploadExternal", done, &out); err != nil {
		return nil, err
	}
	if len(out.Files) == 0 {
		return &UploadedFile{ID: target.FileID, Title: title}, nil
	}
	return &out.Files[0], nil
}

func (c *Client) sendUpload(ctx context.Context, uploadURL string, f *FileUpload) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, f.Content)
	if err != nil {
		return fmt.Errorf("slack: upload: %w", redactURL(err))
	}
	req.ContentLength = f.Length
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", c.userAgent)
	// A large file can take longer than the client's overall Timeout; ctx bounds the transfer.
	hc := *c.hc
	hc.Timeout = 0
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("slack: upload: %w", redactURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 512))
		if readErr != nil {
			body = nil
		}
		return &HTTPError{Method: "upload", StatusCode: resp.StatusCode, Body: string(body)}
	}
	return nil
}
