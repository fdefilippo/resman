package session

import (
	"fmt"
	"testing"
	"time"
)

func TestThrottle(t *testing.T) {
	const here, elsewhere = "192.0.2.7", "2001:db8::7"
	fail := func(throttle *Throttle, count int, username, remote string) {
		for range count {
			throttle.Failed(username, remote)
		}
	}

	t.Run("the wait doubles up to its limit", func(t *testing.T) {
		throttle := NewThrottle(newClock().Now)
		for i, want := range []time.Duration{0, 0, 0, 0, 0, 1, 2, 4, 8, 16, 32, 60, 60} {
			if got := throttle.Delay("anna", here); got != want*time.Second {
				t.Fatalf("after %d failures: wait = %v, want %v", i, got, want*time.Second)
			}
			throttle.Failed("anna", here)
		}
		fail(throttle, 200, "anna", here)
		if got := throttle.Delay("anna", here); got != time.Minute {
			t.Fatalf("after many failures: wait = %v", got)
		}
	})

	for _, tt := range []struct {
		name     string
		prepare  func(*Throttle, *clock)
		username string
		remote   string
		want     time.Duration
	}{
		{"nothing failed", func(*Throttle, *clock) {}, "anna", here, 0},
		{"same account, other address", func(th *Throttle, _ *clock) { fail(th, 5, "anna", here) }, "anna", elsewhere, time.Second},
		{"other account, same address", func(th *Throttle, _ *clock) { fail(th, 5, "anna", here) }, "bruno", here, time.Second},
		{"other account, other address", func(th *Throttle, _ *clock) { fail(th, 50, "anna", here) }, "bruno", elsewhere, 0},
		{"a name equal to an address", func(th *Throttle, _ *clock) { fail(th, 50, elsewhere, here) }, "bruno", elsewhere, 0},
		{"the longer wait counts", func(th *Throttle, _ *clock) {
			fail(th, 5, "anna", here)
			fail(th, 7, "bruno", elsewhere)
		}, "anna", elsewhere, 4 * time.Second},
		{"the wait elapses", func(th *Throttle, now *clock) {
			fail(th, 7, "anna", here)
			now.advance(3 * time.Second)
		}, "anna", here, time.Second},
		{"the wait has elapsed", func(th *Throttle, now *clock) {
			fail(th, 7, "anna", here)
			now.advance(4 * time.Second)
		}, "anna", here, 0},
		{"the count outlives the wait", func(th *Throttle, now *clock) {
			fail(th, 7, "anna", here)
			now.advance(15*time.Minute - 1)
			fail(th, 1, "anna", here)
		}, "anna", here, 8 * time.Second},
		{"the count expires", func(th *Throttle, now *clock) {
			fail(th, 7, "anna", here)
			now.advance(15 * time.Minute)
			fail(th, 1, "anna", here)
		}, "anna", here, 0},
		{"success clears the account", func(th *Throttle, _ *clock) {
			fail(th, 7, "anna", here)
			th.Succeeded("anna", here)
		}, "anna", elsewhere, 0},
		// Otherwise a valid account would let its owner guess the others' passwords.
		{"success does not clear the address", func(th *Throttle, _ *clock) {
			fail(th, 7, "bruno", here)
			th.Succeeded("anna", here)
		}, "carla", here, 4 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := newClock()
			throttle := NewThrottle(now.Now)
			tt.prepare(throttle, now)
			if got := throttle.Delay(tt.username, tt.remote); got != tt.want {
				t.Fatalf("wait = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("many names stay bounded", func(t *testing.T) {
		now := newClock()
		throttle := NewThrottle(now.Now)
		for i := range 10_000 {
			throttle.Failed(fmt.Sprintf("name%d", i), here)
			now.advance(time.Millisecond)
			if len(throttle.entries) > 1024 {
				t.Fatalf("%d entries after %d names", len(throttle.entries), i+1)
			}
		}
		// The address fails each time, so its entry is never the oldest.
		if got := throttle.Delay("anna", here); got <= 59*time.Second {
			t.Fatalf("the address waits %v, want almost a minute", got)
		}
	})
}
