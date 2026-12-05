package events

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
)

const maxBodyBytes = 1 << 20

// HTTPHandler serves Slack's HTTP deliveries on one endpoint: a JSON body is an
// Events API request, a form with "payload" an interaction and a form with
// "command" a slash command. The signature is checked over the raw body before
// anything is parsed, except that Slack's ssl_check probe of a slash command
// URL is answered 200 without dispatching anything. X-Slack-Retry-Num and
// X-Slack-Retry-Reason become EventCallback.Retry.
func (r *Router) HTTPHandler(v *Verifier) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)

			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxBodyBytes))
		if err != nil {
			status := http.StatusBadRequest

			if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
				status = http.StatusRequestEntityTooLarge
			}

			http.Error(w, "cannot read body", status)

			return
		}

		if isSSLCheck(req, body) {
			w.WriteHeader(http.StatusOK)

			return
		}

		if verr := v.Verify(req.Header, body); verr != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)

			return
		}

		out, err := r.route(req, body)

		r.respond(w, req, out, err)
	})
}

// isSSLCheck reports whether the request is Slack's ssl_check probe, which
// carries no payload to dispatch.
func isSSLCheck(req *http.Request, body []byte) bool {
	mt, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || mt != "application/x-www-form-urlencoded" {
		return false
	}

	form, err := url.ParseQuery(string(body))

	return err == nil && form.Get("ssl_check") == "1" && form.Get("command") == "" && form.Get("payload") == ""
}

func retryFromHeader(h http.Header) Retry {
	rt := Retry{Reason: h.Get("X-Slack-Retry-Reason")}
	if n, err := strconv.Atoi(h.Get("X-Slack-Retry-Num")); err == nil && n > 0 {
		rt.Num = n
	}

	return rt
}

func (r *Router) route(req *http.Request, body []byte) ([]byte, error) {
	ctx := ContextWithRetry(req.Context(), retryFromHeader(req.Header))

	mt, _, mimeErr := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if mimeErr != nil || mt != "application/x-www-form-urlencoded" {
		return r.HandleEventsAPI(ctx, body)
	}

	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, errors.Join(ErrMalformed, err)
	}

	if p := form.Get("payload"); p != "" {
		return r.HandleInteraction(ctx, []byte(p))
	}

	if form.Get("command") == "" {
		return nil, errors.Join(ErrMalformed, errors.New("form has neither payload nor command")) //nolint:err113 // one-off detail joined with the sentinel
	}

	flat := make(map[string]string, len(form))
	for k := range form {
		flat[k] = form.Get(k)
	}

	raw, err := json.Marshal(flat)
	if err != nil {
		return nil, errors.Join(ErrMalformed, err)
	}

	var cmd SlashCommand
	if uerr := json.Unmarshal(raw, &cmd); uerr != nil {
		return nil, errors.Join(ErrMalformed, uerr)
	}

	return r.HandleSlashCommand(ctx, &cmd)
}

func (r *Router) respond(w http.ResponseWriter, req *http.Request, out []byte, err error) {
	switch {
	case errors.Is(err, ErrNoHandler):
		w.WriteHeader(http.StatusOK)
	case errors.Is(err, ErrShuttingDown):
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
	case errors.Is(err, ErrMalformed):
		http.Error(w, "bad request", http.StatusBadRequest)
	case err != nil:
		r.log.ErrorContext(req.Context(), "slack handler failed", slog.Any("error", err))
		http.Error(w, "internal error", http.StatusInternalServerError)
	case len(out) == 0:
		w.WriteHeader(http.StatusOK)
	default:
		w.Header().Set("Content-Type", "application/json")
		//nolint:gosec // G705: the body is JSON marshalled from handler values and served as application/json
		if _, werr := w.Write(out); werr != nil {
			r.log.WarnContext(req.Context(), "slack response write failed", slog.Any("error", werr))
		}
	}
}
