package events_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"testing"
	"time"
)

const testSecret = "test-signing-secret"

func sign(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + strconv.FormatInt(ts, 10) + ":"))
	mac.Write(body)

	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func signedHeader(ts int64, body []byte) http.Header {
	h := http.Header{}
	h.Set("X-Slack-Request-Timestamp", strconv.FormatInt(ts, 10))
	h.Set("X-Slack-Signature", sign(testSecret, ts, body))

	return h
}

var fixedNow = time.Unix(1_700_000_000, 0)

func fixedClock() time.Time { return fixedNow }

// drain waits for the router's background handlers.
func drain(t *testing.T, r interface{ Shutdown(context.Context) error }) {
	t.Helper()

	if err := r.Shutdown(t.Context()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}
