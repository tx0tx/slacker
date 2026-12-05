package events

import (
	"testing"
	"time"
)

func TestMemoryDedupForgetsAfterTTL(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	d := NewMemoryDedup(time.Minute)
	d.now = func() time.Time { return now }

	steps := []struct {
		advance  time.Duration
		key      string
		wantSeen bool
	}{
		{0, "Ev1", false},
		{30 * time.Second, "Ev1", true},
		{0, "Ev2", false},
		{29 * time.Second, "Ev1", true}, // still inside the TTL of its first sighting
		{time.Minute, "Ev1", false},
	}

	for i, s := range steps {
		now = now.Add(s.advance)

		seen, err := d.Seen(t.Context(), s.key)
		if err != nil || seen != s.wantSeen {
			t.Fatalf("step %d: Seen(%q) = %v, %v; want %v", i, s.key, seen, err, s.wantSeen)
		}
	}
}
