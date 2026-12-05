// Package slacktest helps test code built on slacker: a fake Web API server that records
// calls and serves canned replies, and requests signed the way Slack signs them.
//
//	srv := slacktest.NewServer(t)
//	srv.Reply("conversations.info", `{"ok":true,"channel":{"id":"C1","name":"general"}}`)
//	c := srv.Client()
//	... run the code under test with c ...
//	if calls := srv.Calls("chat.postMessage"); len(calls) != 1 || calls[0].Get("text") != "hi" { ... }
package slacktest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tx0tx/slacker/pkg/slack"
)

// Server is a fake Slack Web API. Every method answers {"ok":true} unless given a reply;
// files.getUploadURLExternal answers with an upload URL on this server, so UploadFile works.
type Server struct {
	*httptest.Server

	mu      sync.Mutex
	replies map[string]reply
	calls   []Call
	uploads map[string][]byte
}

// Call is one recorded request.
type Call struct {
	Method string
	Token  string
	Form   url.Values
}

type reply struct {
	status int
	body   string
}

// NewServer starts a Server and closes it when the test ends.
func NewServer(t testing.TB) *Server {
	t.Helper()

	s := &Server{replies: map[string]reply{}, uploads: map[string][]byte{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)

	return s
}

// Client returns a client for this server, authenticated with "xoxb-test", with pacing off
// so tests never wait. opts are applied after those defaults.
func (s *Server) Client(opts ...slack.Option) *slack.Client {
	all := make([]slack.Option, 0, 3+len(opts))
	all = append(all, slack.WithBaseURL(s.URL+"/api/"), slack.WithHTTPClient(s.Server.Client()), slack.WithoutPacing())

	return slack.New("xoxb-test", append(all, opts...)...)
}

// Reply makes method answer with body: a JSON string, or a value to encode as JSON.
func (s *Server) Reply(method string, body any) { s.ReplyStatus(method, http.StatusOK, body) }

// ReplyError makes method answer {"ok":false,"error":code}.
func (s *Server) ReplyError(method, code string) {
	s.Reply(method, map[string]any{"ok": false, "error": code})
}

// ReplyStatus makes method answer with an HTTP status and body, for example 429 or 500.
func (s *Server) ReplyStatus(method string, status int, body any) {
	text, ok := body.(string)
	if !ok {
		b, err := json.Marshal(body)
		if err != nil {
			panic("slacktest: reply for " + method + ": " + err.Error())
		}

		text = string(b)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.replies[method] = reply{status: status, body: text}
}

// Calls returns the forms sent to method, in order; with no method, every call's form.
func (s *Server) Calls(method string) []url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []url.Values

	for _, c := range s.calls {
		if method == "" || c.Method == method {
			out = append(out, c.Form)
		}
	}

	return out
}

// AllCalls returns every recorded call, in order.
func (s *Server) AllCalls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.calls)
}

// Upload returns the content uploaded for fileID by UploadFile.
func (s *Server) Upload(fileID string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.uploads[fileID]
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body) //nolint:errcheck // a short read is recorded as is

	if id, ok := strings.CutPrefix(r.URL.Path, "/upload/"); ok {
		s.mu.Lock()
		s.uploads[id] = body
		s.mu.Unlock()
		_, _ = io.WriteString(w, "OK - "+strconv.Itoa(len(body))) //nolint:errcheck // test server

		return
	}

	method := strings.TrimPrefix(r.URL.Path, "/api/")
	form, _ := url.ParseQuery(string(body)) //nolint:errcheck // an unparsable body records as empty

	s.mu.Lock()
	s.calls = append(s.calls, Call{Method: method, Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), Form: form})
	rep, ok := s.replies[method]
	n := len(s.calls)
	s.mu.Unlock()

	if !ok {
		rep = reply{status: http.StatusOK, body: `{"ok":true}`}
		if method == "files.getUploadURLExternal" {
			id := "F" + strconv.Itoa(n)
			rep.body = `{"ok":true,"file_id":"` + id + `","upload_url":"` + s.URL + `/upload/` + id + `"}`
		}
	}

	if rep.status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "1")
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rep.status)
	_, _ = io.WriteString(w, rep.body) //nolint:errcheck // test server
}

// Sign returns the X-Slack-Signature value Slack would send for body at ts.
func Sign(secret string, ts time.Time, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + strconv.FormatInt(ts.Unix(), 10) + ":"))
	mac.Write(body)

	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// SignedRequest returns a POST to target with body, signed now with secret, for an
// events.Router HTTP handler. A body starting with "{" is sent as JSON, anything else as a
// form (interactions and slash commands); see EventRequest, InteractionRequest and
// CommandRequest.
func SignedRequest(secret, target string, body []byte) *http.Request {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, target, bytes.NewReader(body))

	ct := "application/x-www-form-urlencoded"
	if bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		ct = "application/json"
	}

	now := time.Now()
	req.Header.Set("Content-Type", ct)
	req.Header.Set("X-Slack-Request-Timestamp", strconv.FormatInt(now.Unix(), 10))
	req.Header.Set("X-Slack-Signature", Sign(secret, now, body))

	return req
}

// eventSeq numbers events: a clock would repeat under synctest, and the router drops a
// repeated event_id.
var eventSeq atomic.Int64

// EventRequest wraps inner (an event such as {"type":"app_mention",...}) in an
// event_callback and signs it.
func EventRequest(secret string, inner any) *http.Request {
	ev, err := json.Marshal(inner)
	if err != nil {
		panic("slacktest: event: " + err.Error())
	}

	body, _ := json.Marshal(map[string]any{ //nolint:errcheck,errchkjson // raw JSON and strings always encode
		"type": "event_callback", "event_id": "Ev" + strconv.FormatInt(eventSeq.Add(1), 10),
		"team_id": "T0", "api_app_id": "A0", "event": json.RawMessage(ev),
	})

	return SignedRequest(secret, "/slack", body)
}

// InteractionRequest signs an interactive payload (block_actions, view_submission, ...)
// sent as Slack sends it, in a payload form field.
func InteractionRequest(secret string, payload any) *http.Request {
	b, err := json.Marshal(payload)
	if err != nil {
		panic("slacktest: interaction: " + err.Error())
	}

	return SignedRequest(secret, "/slack", []byte(url.Values{"payload": {string(b)}}.Encode()))
}

// CommandRequest signs a slash command invocation; fields add to command and text.
func CommandRequest(secret, command, text string, fields url.Values) *http.Request {
	form := url.Values{"command": {command}, "text": {text}}
	maps.Copy(form, fields)

	return SignedRequest(secret, "/slack", []byte(form.Encode()))
}
