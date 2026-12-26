package session

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// clock is a settable time source.
type clock struct{ now time.Time }

func newClock() *clock { return &clock{now: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time          { return c.now }
func (c *clock) advance(d time.Duration) { c.now = c.now.Add(d) }

func create(t *testing.T, store *Store, username string) Session {
	t.Helper()
	created, err := store.Create(username, "192.0.2.7", "generation-1")
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func TestSessionExpiry(t *testing.T) {
	type use struct {
		after       time.Duration // Since the previous use.
		interactive bool
		live        bool
	}
	many := func(count int, each use) []use {
		uses := make([]use, count)
		for i := range uses {
			uses[i] = each
		}
		return uses
	}
	for _, tt := range []struct {
		name string
		uses []use
	}{
		{"just before the idle limit", []use{{15*time.Minute - 1, true, true}}},
		{"at the idle limit", []use{{15 * time.Minute, true, false}}},
		{"a request extends the idle time", []use{{10 * time.Minute, true, true}, {10 * time.Minute, true, true}}},
		{"an automatic refresh does not", []use{{10 * time.Minute, false, true}, {5 * time.Minute, false, false}}},
		{"an expired session stays expired", []use{{15 * time.Minute, true, false}, {0, true, false}}},
		{"just before the absolute limit", append(many(47, use{10 * time.Minute, true, true}), use{10*time.Minute - 1, true, true})},
		{"at the absolute limit", append(many(47, use{10 * time.Minute, true, true}), use{10 * time.Minute, true, false})},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := newClock()
			store := NewStore(now.Now)
			id := create(t, store, "anna").ID
			for i, use := range tt.uses {
				now.advance(use.after)
				if _, live := store.Get(id, use.interactive); live != use.live {
					t.Fatalf("use %d: live = %v, want %v", i, live, use.live)
				}
			}
		})
	}
}

func TestSessionEviction(t *testing.T) {
	const limit = 256
	for _, tt := range []struct {
		name        string
		interactive bool // How the oldest session is used before the store is full.
		evicted     int
	}{
		{"the least recently used session leaves", true, 1},
		{"an automatic refresh is not use", false, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The clock stands still: order alone must decide.
			store := NewStore(newClock().Now)
			var ids []string
			for i := range limit {
				ids = append(ids, create(t, store, fmt.Sprintf("user%d", i)).ID)
			}
			if _, live := store.Get(ids[0], tt.interactive); !live {
				t.Fatal("a session left before the store was full")
			}
			ids = append(ids, create(t, store, "last").ID)
			for i, id := range ids {
				if _, live := store.Get(id, false); live != (i != tt.evicted) {
					t.Errorf("session %d: live = %v", i, live)
				}
			}
		})
	}

	t.Run("expired sessions leave first", func(t *testing.T) {
		now := newClock()
		store := NewStore(now.Now)
		for range limit - 1 {
			create(t, store, "expired")
		}
		now.advance(10 * time.Minute)
		kept := create(t, store, "anna")
		now.advance(5 * time.Minute)
		create(t, store, "bruno")
		if _, live := store.Get(kept.ID, false); !live || len(store.sessions) != 2 || store.order.Len() != 2 {
			t.Fatalf("live = %v, %d sessions, %d in order; want 2", live, len(store.sessions), store.order.Len())
		}
	})
}

func TestSessionIdentifiers(t *testing.T) {
	store := NewStore(newClock().Now)
	seen := map[string]bool{}
	for range 100 {
		created := create(t, store, "anna")
		for _, token := range []string{created.ID, created.CSRF} {
			decoded, err := base64.RawURLEncoding.DecodeString(token)
			if err != nil || len(decoded) != 32 {
				t.Fatalf("a token has %d bytes (%v), want 32", len(decoded), err)
			}
			if seen[token] {
				t.Fatal("a token was repeated")
			}
			seen[token] = true
		}
	}
}

type brokenRandom struct{}

func (brokenRandom) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

func TestSessionNeedsRandomness(t *testing.T) {
	store := NewStore(newClock().Now)
	store.random = brokenRandom{}
	if created, err := store.Create("anna", "192.0.2.7", "g"); err == nil || created.ID != "" || len(store.sessions) != 0 {
		t.Fatalf("session = %v, error = %v, stored = %d", created, err, len(store.sessions))
	}
}

func TestSessionChecks(t *testing.T) {
	now := newClock()
	store := NewStore(now.Now)
	start := now.now
	created := create(t, store, "anna")
	if created.Username != "anna" || created.Remote != "192.0.2.7" || created.Generation != "generation-1" ||
		!created.CheckedAt.Equal(start) || !created.PostponedAt.IsZero() {
		t.Fatalf("created = %v", created)
	}

	now.advance(time.Minute)
	store.Postpone(created.ID)
	if got, _ := store.Get(created.ID, false); !got.CheckedAt.Equal(start) || !got.PostponedAt.Equal(now.now) {
		t.Fatalf("after an unavailable check: %v", got)
	}
	now.advance(time.Minute)
	store.Confirm(created.ID, "generation-2")
	got, _ := store.Get(created.ID, false)
	if !got.CheckedAt.Equal(now.now) || !got.PostponedAt.IsZero() || got.Generation != "generation-2" || !got.LastSeen.Equal(start) {
		t.Fatalf("after an accepted check: %v", got)
	}

	store.Delete(created.ID)
	// A check may end after its session.
	store.Confirm(created.ID, "generation-3")
	store.Postpone(created.ID)
	store.Delete(created.ID)
	if _, live := store.Get(created.ID, true); live || store.order.Len() != 0 {
		t.Fatal("a deleted session came back")
	}
}

func TestSessionPrintsNoSecret(t *testing.T) {
	created := create(t, NewStore(newClock().Now), "anna")
	var logged strings.Builder
	slog.New(slog.NewTextHandler(&logged, nil)).Info("event", "session", created)
	for _, text := range []string{logged.String(), fmt.Sprintf("%v %+v %#v %s %q", created, created, created, created, created)} {
		if strings.Contains(text, created.ID) || strings.Contains(text, created.CSRF) || !strings.Contains(text, "anna") {
			t.Fatalf("printed: %s", text)
		}
	}
}
