package session

import (
	"container/list"
	"crypto/sha256"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxThrottled     = 1024
	throttleLifetime = 15 * time.Minute // Since the latest attempt.
	firstWait        = time.Second
	longestWait      = time.Minute

	// The failure with this number causes the first wait. Many users can share an
	// address, behind NAT or an SSH tunnel, so an address has more of them.
	accountFailures = 5
	addressFailures = 20
)

// Throttle makes sign-ins wait after repeated failures. It counts the failures of
// each account and of each address, and the longer wait applies. Nothing locks an
// account: every wait ends within a minute. It is safe for concurrent use.
type Throttle struct {
	now func() time.Time

	mu      sync.Mutex
	entries map[throttleKey]*list.Element // Of *failures.
	order   *list.List                    // Latest attempt first.
}

// throttleKey holds a digest, because a name has any length and can be a password
// typed in the wrong field.
type throttleKey struct {
	digest    [sha256.Size]byte
	tolerated int // Failures without a wait; it also separates the two kinds.
}

// accountKey ignores case, as directories do. Two local accounts that differ only
// in case share their waits.
func accountKey(username string) throttleKey {
	return throttleKey{sha256.Sum256([]byte(strings.ToLower(username))), accountFailures - 1}
}

// addressKey is the same for all addresses that one host can usually choose from:
// an IPv6 /64 network and the loopback network of IPv4. An IPv4 address written as
// an IPv6 one is the same address.
func addressKey(remote string) throttleKey {
	if address, err := netip.ParseAddr(remote); err == nil {
		address = address.Unmap()
		bits := address.BitLen()
		switch {
		case address.Is6():
			bits = 64
		case address.IsLoopback():
			bits = 8
		}
		if network, err := address.Prefix(bits); err == nil {
			remote = network.String()
		}
	}
	return throttleKey{sha256.Sum256([]byte(remote)), addressFailures - 1}
}

// Attempt is one sign-in that Begin has counted.
type Attempt struct {
	account, address throttleKey
	began            time.Time
}

// failures counts one key. An attempt counts as a failure from its beginning, so
// that neither its duration nor its result shows in the waits.
type failures struct {
	key     throttleKey
	settled int        // Attempts known to have failed.
	last    time.Time  // Latest beginning of those.
	running []*Attempt // Attempts without a result.
}

func (f *failures) count() int { return f.settled + len(f.running) }

// latest returns when the latest attempt began.
func (f *failures) latest() time.Time {
	latest := f.last
	for _, attempt := range f.running {
		if attempt.began.After(latest) {
			latest = attempt.began
		}
	}
	return latest
}

func (f *failures) expired(now time.Time) bool { return now.Sub(f.latest()) >= throttleLifetime }

// wait returns the rest of the wait that the failures cause.
func (f *failures) wait(now time.Time) time.Duration {
	if f.expired(now) || f.count() <= f.key.tolerated {
		return 0
	}
	wait := firstWait
	for doubled := f.key.tolerated + 1; doubled < f.count() && wait < longestWait; doubled++ {
		wait *= 2
	}
	return max(0, min(wait, longestWait)-now.Sub(f.latest()))
}

// NewThrottle returns an empty throttle that reads the time from now.
func NewThrottle(now func() time.Time) *Throttle {
	return &Throttle{now: now, entries: make(map[throttleKey]*list.Element), order: list.New()}
}

// Begin counts a sign-in as failed, unless it must still wait: then it returns the
// wait and no attempt, and the wait does not grow. The caller ends the attempt with
// Failed, Succeeded or Undo once the result is known. Until then it counts, so
// parallel guesses do not pass together.
func (t *Throttle) Begin(username, remote string) (*Attempt, time.Duration) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	attempt := &Attempt{account: accountKey(username), address: addressKey(remote), began: now}
	if wait := max(t.wait(attempt.account, now), t.wait(attempt.address, now)); wait > 0 {
		return nil, wait
	}
	t.start(attempt)
	return attempt, 0
}

// Failed ends an attempt that was refused. It goes on counting from its beginning.
func (t *Throttle) Failed(attempt *Attempt) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, key := range []throttleKey{attempt.account, attempt.address} {
		t.end(key, attempt, func(entry *failures) {
			entry.settled++
			if attempt.began.After(entry.last) {
				entry.last = attempt.began
			}
		})
	}
}

// Undo ends an attempt without a result, as if it had never begun.
func (t *Throttle) Undo(attempt *Attempt) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, key := range []throttleKey{attempt.account, attempt.address} {
		t.end(key, attempt, func(*failures) {})
	}
}

// Succeeded ends an accepted attempt and forgets the failures of the account, but
// not other attempts that are still running. The failures of the address remain:
// otherwise the owner of one account could sign in between two guesses and try the
// passwords of others without ever waiting.
func (t *Throttle) Succeeded(attempt *Attempt) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.end(attempt.account, attempt, func(entry *failures) { entry.settled, entry.last = 0, time.Time{} })
	t.end(attempt.address, attempt, func(*failures) {})
}

// wait returns the rest of one key's wait. The caller holds mu.
func (t *Throttle) wait(key throttleKey, now time.Time) time.Duration {
	element, found := t.entries[key]
	if !found {
		return 0
	}
	return element.Value.(*failures).wait(now)
}

// start counts an attempt for both of its keys. The caller holds mu.
func (t *Throttle) start(attempt *Attempt) {
	now := attempt.began
	for oldest := t.order.Back(); oldest != nil && oldest.Value.(*failures).expired(now); oldest = t.order.Back() {
		t.remove(oldest)
	}
	for _, key := range []throttleKey{attempt.account, attempt.address} {
		element, found := t.entries[key]
		if !found {
			if len(t.entries) >= maxThrottled {
				t.remove(t.leastUseful(now))
			}
			element = t.order.PushFront(&failures{key: key})
			t.entries[key] = element
		}
		entry := element.Value.(*failures)
		entry.running = append(entry.running, attempt)
		t.order.MoveToFront(element)
	}
}

// end takes a running attempt out of one key and applies its result there. An entry
// that was dropped in the meantime, even if a new one has its place, does not hold
// the attempt and stays as it is. The caller holds mu.
func (t *Throttle) end(key throttleKey, attempt *Attempt, apply func(*failures)) {
	element, found := t.entries[key]
	if !found {
		return
	}
	entry := element.Value.(*failures)
	index := slices.Index(entry.running, attempt)
	if index < 0 {
		return
	}
	entry.running = slices.Delete(entry.running, index, index+1)
	apply(entry)
	if entry.count() == 0 {
		t.remove(element)
		return
	}
	// The latest attempt may now be an older one: restore the order.
	for next := element.Next(); next != nil && next.Value.(*failures).latest().After(entry.latest()); next = element.Next() {
		t.order.MoveAfter(element, next)
	}
}

// leastUseful returns the oldest entry that makes nobody wait now, or the oldest of
// all. Otherwise a flood of other names would end a wait. The caller holds mu.
func (t *Throttle) leastUseful(now time.Time) *list.Element {
	for element := t.order.Back(); element != nil; element = element.Prev() {
		if element.Value.(*failures).wait(now) == 0 {
			return element
		}
	}
	return t.order.Back()
}

// remove drops one key. The caller holds mu.
func (t *Throttle) remove(element *list.Element) {
	delete(t.entries, element.Value.(*failures).key)
	t.order.Remove(element)
}
