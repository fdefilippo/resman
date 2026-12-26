package session

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// begin counts an attempt even while it would have to wait.
func begin(throttle *Throttle, username, remote string) *Attempt {
	attempt := &Attempt{account: accountKey(username), address: addressKey(remote), began: throttle.now()}
	throttle.start(attempt)
	return attempt
}

// delay returns the wait without beginning an attempt.
func delay(throttle *Throttle, username, remote string) time.Duration {
	attempt, wait := throttle.Begin(username, remote)
	if attempt != nil {
		throttle.Undo(attempt)
	}
	return wait
}

func TestThrottle(t *testing.T) {
	const here, elsewhere = "192.0.2.7", "2001:db8::7"
	fail := func(throttle *Throttle, count int, username, remote string) {
		for range count {
			attempt := begin(throttle, username, remote)
			throttle.Failed(attempt)
		}
	}

	t.Run("the wait doubles up to its limit", func(t *testing.T) {
		throttle := NewThrottle(newClock().Now)
		for i, want := range []time.Duration{0, 0, 0, 0, 0, 1, 2, 4, 8, 16, 32, 60, 60} {
			if got := delay(throttle, "anna", here); got != want*time.Second {
				t.Fatalf("after %d failures: wait = %v, want %v", i, got, want*time.Second)
			}
			fail(throttle, 1, "anna", here)
		}
		fail(throttle, 200, "anna", here)
		if got := delay(throttle, "anna", here); got != time.Minute {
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
		{"other account, same address", func(th *Throttle, _ *clock) { fail(th, 5, "anna", here) }, "bruno", here, 0},
		{"many failures from one address", func(th *Throttle, _ *clock) { fail(th, 19, "anna", here) }, "bruno", here, 0},
		{"too many failures from one address", func(th *Throttle, _ *clock) { fail(th, 20, "anna", here) }, "bruno", here, time.Second},
		{"the address wait doubles too", func(th *Throttle, _ *clock) { fail(th, 22, "anna", here) }, "bruno", here, 4 * time.Second},
		{"same IPv6 network", func(th *Throttle, _ *clock) { fail(th, 20, "anna", elsewhere) }, "bruno", "2001:db8::ffff:1", time.Second},
		{"other IPv6 network", func(th *Throttle, _ *clock) { fail(th, 20, "anna", elsewhere) }, "bruno", "2001:db8:0:1::7", 0},
		{"same loopback network", func(th *Throttle, _ *clock) { fail(th, 20, "anna", "127.0.0.1") }, "bruno", "127.9.9.9", time.Second},
		{"neighbour in an IPv4 network", func(th *Throttle, _ *clock) { fail(th, 20, "anna", here) }, "bruno", "192.0.2.8", 0},
		{"IPv4 written as IPv6", func(th *Throttle, _ *clock) { fail(th, 20, "anna", "::ffff:192.0.2.7") }, "bruno", here, time.Second},
		{"two IPv4 addresses written as IPv6", func(th *Throttle, _ *clock) { fail(th, 20, "anna", "::ffff:192.0.2.7") }, "bruno", "::ffff:192.0.2.8", 0},
		{"loopback written as IPv6", func(th *Throttle, _ *clock) { fail(th, 20, "anna", "::ffff:127.0.0.1") }, "bruno", "127.0.0.2", time.Second},
		{"same account in capitals", func(th *Throttle, _ *clock) { fail(th, 5, "anna", here) }, "ANNA", elsewhere, time.Second},
		{"other account, other address", func(th *Throttle, _ *clock) { fail(th, 50, "anna", here) }, "bruno", elsewhere, 0},
		{"a name equal to an address", func(th *Throttle, _ *clock) { fail(th, 50, elsewhere, here) }, "bruno", elsewhere, 0},
		{"the longer wait counts", func(th *Throttle, _ *clock) {
			fail(th, 5, "anna", here)
			fail(th, 22, "bruno", elsewhere)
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
			th.Succeeded(begin(th, "anna", here))
		}, "anna", elsewhere, 0},
		// Otherwise a valid account would let its owner guess the others' passwords.
		{"success does not clear the address", func(th *Throttle, _ *clock) {
			fail(th, 22, "bruno", here)
			th.Succeeded(begin(th, "anna", here))
		}, "carla", here, 4 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := newClock()
			throttle := NewThrottle(now.Now)
			tt.prepare(throttle, now)
			if got := delay(throttle, tt.username, tt.remote); got != tt.want {
				t.Fatalf("wait = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("a flood does not end a wait", func(t *testing.T) {
		now := newClock()
		throttle := NewThrottle(now.Now)
		fail(throttle, 11, "anna", here)
		fail(throttle, 1, "carla", here) // Without a wait, so it leaves first.
		now.advance(time.Second)
		for i := range 5_000 {
			// Every failure has another account and another network.
			fail(throttle, 1, fmt.Sprintf("name%d", i), fmt.Sprintf("2001:db8:%x::1", i))
		}
		if got := delay(throttle, "anna", "198.51.100.9"); got != 59*time.Second || len(throttle.entries) != 1024 {
			t.Fatalf("wait = %v, %d entries", got, len(throttle.entries))
		}
	})

	t.Run("only waits remain", func(t *testing.T) {
		now := newClock()
		throttle := NewThrottle(now.Now)
		for i := range 1_100 {
			fail(throttle, 11, fmt.Sprintf("name%d", i), here)
		}
		entries := len(throttle.entries)
		if first, last := delay(throttle, "name0", elsewhere), delay(throttle, "name1099", elsewhere); first != 0 || last != time.Minute || entries != 1024 {
			t.Fatalf("waits = %v and %v, %d entries", first, last, entries)
		}
	})

	t.Run("many names stay bounded", func(t *testing.T) {
		now := newClock()
		throttle := NewThrottle(now.Now)
		for i := range 10_000 {
			fail(throttle, 1, fmt.Sprintf("name%d", i), here)
			now.advance(time.Millisecond)
			if len(throttle.entries) > 1024 {
				t.Fatalf("%d entries after %d names", len(throttle.entries), i+1)
			}
		}
		// The address fails each time, so its entry is never the oldest.
		if got := delay(throttle, "anna", here); got <= 59*time.Second {
			t.Fatalf("the address waits %v, want almost a minute", got)
		}
	})
}

// throttleState describes every entry, oldest first.
func throttleState(throttle *Throttle) (state []string) {
	names := map[throttleKey]string{}
	for _, name := range []string{"anna", "bruno", "carla"} {
		names[accountKey(name)] = name
	}
	for _, address := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"} {
		names[addressKey(address)] = address
	}
	for element := throttle.order.Back(); element != nil; element = element.Prev() {
		entry := element.Value.(*failures)
		state = append(state, fmt.Sprintf("%s %d %s", names[entry.key], entry.count(), entry.latest().Format("04:05")))
	}
	return state
}

func TestThrottleAttempts(t *testing.T) {
	const one, two, three = "192.0.2.1", "192.0.2.2", "192.0.2.3"
	// Each case starts with anna failing twice from address one at 00:00 and bruno
	// once from address two at 00:10. It goes on at 00:20.
	before := []string{"anna 2 00:00", one + " 2 00:00", "bruno 1 00:10", two + " 1 00:10"}
	for _, tt := range []struct {
		name string
		run  func(*Throttle, *clock)
		want []string
	}{
		{"undone", func(th *Throttle, _ *clock) { th.Undo(begin(th, "anna", one)) }, before},
		{"undone without earlier failures", func(th *Throttle, _ *clock) { th.Undo(begin(th, "carla", three)) }, before},
		{"still running", func(th *Throttle, _ *clock) { begin(th, "anna", one) },
			[]string{"bruno 1 00:10", two + " 1 00:10", "anna 3 00:20", one + " 3 00:20"}},
		{"failed later, counted from its beginning", func(th *Throttle, now *clock) {
			attempt := begin(th, "anna", one)
			now.advance(10 * time.Second)
			th.Failed(attempt)
		}, []string{"bruno 1 00:10", two + " 1 00:10", "anna 3 00:20", one + " 3 00:20"}},
		{"undone after a later failure", func(th *Throttle, now *clock) {
			undone := begin(th, "anna", one)
			now.advance(10 * time.Second)
			th.Failed(begin(th, "anna", one))
			th.Undo(undone)
		}, []string{"bruno 1 00:10", two + " 1 00:10", "anna 3 00:30", one + " 3 00:30"}},
		{"undone before an earlier failure ends", func(th *Throttle, now *clock) {
			failed := begin(th, "anna", one)
			now.advance(10 * time.Second)
			th.Undo(begin(th, "anna", one))
			th.Failed(failed)
		}, []string{"bruno 1 00:10", two + " 1 00:10", "anna 3 00:20", one + " 3 00:20"}},
		{"failures end in the other order", func(th *Throttle, now *clock) {
			first := begin(th, "anna", one)
			now.advance(10 * time.Second)
			th.Failed(begin(th, "anna", one))
			th.Failed(first)
		}, []string{"bruno 1 00:10", two + " 1 00:10", "anna 4 00:30", one + " 4 00:30"}},
		{"all undone", func(th *Throttle, now *clock) {
			first := begin(th, "anna", two)
			now.advance(10 * time.Second)
			second := begin(th, "bruno", one)
			th.Undo(first)
			th.Undo(second)
		}, before},
		{"accepted", func(th *Throttle, _ *clock) { th.Succeeded(begin(th, "anna", one)) },
			[]string{one + " 2 00:00", "bruno 1 00:10", two + " 1 00:10"}},
		{"accepted beside a running guess", func(th *Throttle, now *clock) {
			guess := begin(th, "anna", three)
			now.advance(10 * time.Second)
			th.Succeeded(begin(th, "anna", one))
			th.Failed(guess)
		}, []string{one + " 2 00:00", "bruno 1 00:10", two + " 1 00:10", "anna 1 00:20", three + " 1 00:20"}},
		{"ended twice", func(th *Throttle, _ *clock) {
			attempt := begin(th, "anna", one)
			th.Undo(attempt)
			th.Undo(attempt)
			th.Failed(attempt)
		}, before},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := newClock()
			throttle := NewThrottle(now.Now)
			throttle.Failed(begin(throttle, "anna", one))
			throttle.Failed(begin(throttle, "anna", one))
			now.advance(10 * time.Second)
			throttle.Failed(begin(throttle, "bruno", two))
			now.advance(10 * time.Second)
			tt.run(throttle, now)
			got := throttleState(throttle)
			// Both keys of one attempt have the same time, so their order is free.
			slices.Sort(got)
			want := slices.Sorted(slices.Values(tt.want))
			if !slices.Equal(got, want) {
				t.Fatalf("state = %q, want %q", got, want)
			}
			if !slices.IsSortedFunc(orderedTimes(throttle), time.Time.Compare) {
				t.Fatalf("the entries are out of order: %q", throttleState(throttle))
			}
		})
	}

	for _, tt := range []struct {
		name string
		drop func(*Throttle, *clock)
	}{
		{"evicted", func(th *Throttle, now *clock) {
			now.advance(time.Second)
			for i := range 1024 {
				th.Failed(begin(th, fmt.Sprintf("name%d", i), fmt.Sprintf("2001:db8:%x::1", i)))
			}
		}},
		{"expired", func(_ *Throttle, now *clock) { now.advance(15 * time.Minute) }},
	} {
		for ending, end := range map[string]func(*Throttle, *Attempt){
			"undone": (*Throttle).Undo, "failed": (*Throttle).Failed, "accepted": (*Throttle).Succeeded,
		} {
			t.Run(tt.name+" while running, then "+ending, func(t *testing.T) {
				now := newClock()
				throttle := NewThrottle(now.Now)
				throttle.Failed(begin(throttle, "anna", one))
				attempt := begin(throttle, "anna", one)
				tt.drop(throttle, now)
				// New failures have taken the place of the old ones.
				throttle.Failed(begin(throttle, "anna", one))
				throttle.Failed(begin(throttle, "anna", one))
				end(throttle, attempt)
				for _, key := range []throttleKey{accountKey("anna"), addressKey(one)} {
					if element := throttle.entries[key]; element == nil || element.Value.(*failures).count() != 2 {
						t.Errorf("the new entry was changed: %v", element)
					}
				}
			})
			t.Run(tt.name+" and gone, then "+ending, func(t *testing.T) {
				now := newClock()
				throttle := NewThrottle(now.Now)
				attempt := begin(throttle, "anna", one)
				tt.drop(throttle, now)
				throttle.Failed(begin(throttle, "bruno", two)) // It removes what has expired.
				end(throttle, attempt)
				if throttle.entries[accountKey("anna")] != nil || throttle.entries[addressKey(one)] != nil {
					t.Error("a dropped entry came back")
				}
			})
		}
	}

	t.Run("undone after the earlier failures expired", func(t *testing.T) {
		now := newClock()
		throttle := NewThrottle(now.Now)
		for range 10 {
			throttle.Failed(begin(throttle, "anna", one))
		}
		now.advance(15*time.Minute - time.Second)
		attempt := begin(throttle, "anna", one)
		now.advance(time.Second)
		throttle.Undo(attempt)
		throttle.Failed(begin(throttle, "anna", one))
		if got := throttle.entries[accountKey("anna")].Value.(*failures).count(); got != 1 {
			t.Fatalf("count = %d, want 1", got)
		}
	})
}

func orderedTimes(throttle *Throttle) (times []time.Time) {
	for element := throttle.order.Back(); element != nil; element = element.Prev() {
		times = append(times, element.Value.(*failures).latest())
	}
	return times
}
