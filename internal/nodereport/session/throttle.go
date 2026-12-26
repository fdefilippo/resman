package session

import (
	"container/list"
	"crypto/sha256"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	maxThrottled     = 1024
	throttleLifetime = 15 * time.Minute // Since the last failure.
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
	order   *list.List                    // Latest failure first.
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
// an IPv6 /64 network and the loopback network of IPv4.
func addressKey(remote string) throttleKey {
	if address, err := netip.ParseAddr(remote); err == nil {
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

type failures struct {
	key   throttleKey
	count int
	last  time.Time
}

// wait returns the rest of the wait that the failures cause.
func (f *failures) wait(now time.Time) time.Duration {
	if f.expired(now) || f.count <= f.key.tolerated {
		return 0
	}
	wait := firstWait
	for doubled := f.key.tolerated + 1; doubled < f.count && wait < longestWait; doubled++ {
		wait *= 2
	}
	return max(0, min(wait, longestWait)-now.Sub(f.last))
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
	return element.Value.(*failures).wait(now)
}

// count adds a failure to one key. The caller holds mu.
func (t *Throttle) count(key throttleKey, now time.Time) {
	for oldest := t.order.Back(); oldest != nil && oldest.Value.(*failures).expired(now); oldest = t.order.Back() {
		t.remove(oldest)
	}
	element, found := t.entries[key]
	if !found {
		if len(t.entries) >= maxThrottled {
			t.remove(t.leastUseful(now))
		}
		element = t.order.PushFront(&failures{key: key})
		t.entries[key] = element
	}
	entry := element.Value.(*failures)
	entry.count++
	entry.last = now
	t.order.MoveToFront(element)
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

func (f *failures) expired(now time.Time) bool { return now.Sub(f.last) >= throttleLifetime }
