package session

import (
	"container/list"
	"crypto/sha256"
	"sync"
	"time"
)

const (
	maxThrottled     = 1024
	throttleLifetime = 15 * time.Minute // Since the last failure.
	freeFailures     = 4                // The next one causes the first wait.
	firstWait        = time.Second
	longestWait      = time.Minute
)

// Throttle makes sign-ins wait after repeated failures. It counts the failures of
// each account and of each address, and the longer wait applies. Nothing locks an
// account: every wait ends within a minute. It is safe for concurrent use.
type Throttle struct {
	now func() time.Time

	mu      sync.Mutex
	entries map[throttleKey]*list.Element // Of *failures.
	order   *list.List                    // Latest failure first.
}

// throttleKey holds a digest, because a name has any length and can be a password
// typed in the wrong field.
type throttleKey [sha256.Size]byte

func accountKey(username string) throttleKey { return sha256.Sum256([]byte("account " + username)) }
func addressKey(remote string) throttleKey   { return sha256.Sum256([]byte("address " + remote)) }

type failures struct {
	key   throttleKey
	count int
	last  time.Time
}

// NewThrottle returns an empty throttle that reads the time from now.
func NewThrottle(now func() time.Time) *Throttle {
	return &Throttle{now: now, entries: make(map[throttleKey]*list.Element), order: list.New()}
}

// Delay returns how long a sign-in must still wait, 0 when it is allowed. Asking
// does not extend the wait.
func (t *Throttle) Delay(username, remote string) time.Duration {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	return max(t.wait(accountKey(username), now), t.wait(addressKey(remote), now))
}

// Failed counts a refused sign-in.
func (t *Throttle) Failed(username, remote string) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.count(accountKey(username), now)
	t.count(addressKey(remote), now)
}

// Succeeded forgets the failures of the account. Those of the address remain:
// otherwise the owner of one account could sign in between two guesses and try the
// passwords of others without ever waiting.
func (t *Throttle) Succeeded(username, _ string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if element, found := t.entries[accountKey(username)]; found {
		t.remove(element)
	}
}

// wait returns the rest of one key's wait. The caller holds mu.
func (t *Throttle) wait(key throttleKey, now time.Time) time.Duration {
	element, found := t.entries[key]
	if !found {
		return 0
	}
	entry := element.Value.(*failures)
	if entry.expired(now) || entry.count <= freeFailures {
		return 0
	}
	wait := firstWait
	for doubled := freeFailures + 1; doubled < entry.count && wait < longestWait; doubled++ {
		wait *= 2
	}
	return max(0, min(wait, longestWait)-now.Sub(entry.last))
}

// count adds a failure to one key. The caller holds mu.
func (t *Throttle) count(key throttleKey, now time.Time) {
	for oldest := t.order.Back(); oldest != nil && oldest.Value.(*failures).expired(now); oldest = t.order.Back() {
		t.remove(oldest)
	}
	element, found := t.entries[key]
	if !found {
		if len(t.entries) >= maxThrottled {
			t.remove(t.order.Back())
		}
		element = t.order.PushFront(&failures{key: key})
		t.entries[key] = element
	}
	entry := element.Value.(*failures)
	entry.count++
	entry.last = now
	t.order.MoveToFront(element)
}

// remove drops one key. The caller holds mu.
func (t *Throttle) remove(element *list.Element) {
	delete(t.entries, element.Value.(*failures).key)
	t.order.Remove(element)
}

func (f *failures) expired(now time.Time) bool { return now.Sub(f.last) >= throttleLifetime }
