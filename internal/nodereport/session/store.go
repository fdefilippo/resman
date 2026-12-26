// Package session keeps the signed-in sessions of the node report and slows down
// failed sign-ins. All state is bounded, in memory only, and lost on restart.
package session

import (
	"container/list"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
)

const (
	maxSessions   = 256
	maxPerAccount = 8
	idleLimit     = 15 * time.Minute
	absoluteLimit = 8 * time.Hour
	tokenBytes    = 32
)

// Session is one signed-in browser. The store hands out copies.
type Session struct {
	ID       string // Secret: whoever has it is signed in.
	CSRF     string // Secret: forms of this session carry it.
	Username string // Canonical account name.
	Remote   string // Browser address at sign-in.

	Created  time.Time
	LastSeen time.Time // Last request that was not an automatic refresh.

	// CheckedAt is when the account was last accepted, and Generation the access
	// policy which that check applied.
	CheckedAt  time.Time
	Generation string
	// PostponedAt is when a later check could not be completed, if one could not.
	PostponedAt time.Time
}

// String omits both secrets, also when a session is logged or printed with %+v.
func (s Session) String() string {
	return fmt.Sprintf("session{%q from %s, created %s}", s.Username, s.Remote, s.Created.Format(time.RFC3339))
}

// GoString implements fmt.GoStringer.
func (s Session) GoString() string { return s.String() }

// LogValue implements slog.LogValuer.
func (s Session) LogValue() slog.Value { return slog.StringValue(s.String()) }

// Store holds at most 256 sessions, and at most 8 of one account. It is safe for concurrent use.
type Store struct {
	now    func() time.Time
	random io.Reader

	mu       sync.Mutex
	sessions map[string]*list.Element // Of *Session.
	order    *list.List               // Most recently used first.
}

// NewStore returns an empty store that reads the time from now.
func NewStore(now func() time.Time) *Store {
	return &Store{now: now, random: rand.Reader, sessions: make(map[string]*list.Element), order: list.New()}
}

// Create starts a session for an account that was accepted just now. It takes the
// place of the browser's previous session, whose identifier is replaced, if any.
//
// An account that has too many sessions loses its own one that has been unused for
// longest. Otherwise a full store drops the one unused for longest of all. Create
// returns the session that it dropped, or nil.
func (s *Store) Create(replaced, username, remote, generation string) (Session, *Session, error) {
	id, err := newToken(s.random)
	if err != nil {
		return Session{}, nil, err
	}
	csrf, err := newToken(s.random)
	if err != nil {
		return Session{}, nil, err
	}
	now := s.now()
	created := Session{
		ID: id, CSRF: csrf, Username: username, Remote: remote,
		Created: now, LastSeen: now, CheckedAt: now, Generation: generation,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var own []*list.Element // Sessions of the account, unused for longest first.
	for element := s.order.Back(); element != nil; {
		previous := element.Prev()
		switch session := held(element); {
		case session.ID == replaced || session.expired(now):
			s.remove(element)
		case session.Username == username:
			own = append(own, element)
		}
		element = previous
	}
	var evicted *Session
	switch {
	case len(own) >= maxPerAccount:
		evicted = s.remove(own[0])
	case len(s.sessions) >= maxSessions:
		evicted = s.remove(s.order.Back())
	}
	stored := created
	s.sessions[id] = s.order.PushFront(&stored)
	return created, evicted, nil
}

// Get returns a live session. Only an interactive request counts as use: an
// automatic refresh neither extends the idle time nor protects from eviction.
func (s *Store) Get(id string, interactive bool) (Session, bool) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	element, found := s.sessions[id]
	if !found {
		return Session{}, false
	}
	session := held(element)
	if session.expired(now) {
		s.remove(element)
		return Session{}, false
	}
	if interactive {
		session.LastSeen = now
		s.order.MoveToFront(element)
	}
	return *session, true
}

// Confirm records that the account was accepted again.
func (s *Store) Confirm(id, generation string) {
	now := s.now()
	s.update(id, func(session *Session) {
		session.CheckedAt, session.Generation, session.PostponedAt = now, generation, time.Time{}
	})
}

// Postpone records that a check of the account could not be completed.
func (s *Store) Postpone(id string) {
	now := s.now()
	s.update(id, func(session *Session) { session.PostponedAt = now })
}

// Delete ends a session.
func (s *Store) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if element, found := s.sessions[id]; found {
		s.remove(element)
	}
}

// update changes a session that is still stored.
func (s *Store) update(id string, change func(*Session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if element, found := s.sessions[id]; found {
		change(held(element))
	}
}

// remove drops a stored session and returns it. The caller holds mu.
func (s *Store) remove(element *list.Element) *Session {
	session := held(element)
	delete(s.sessions, session.ID)
	s.order.Remove(element)
	return session
}

// NewToken returns 256 random bits as text for a cookie or a form.
func NewToken() (string, error) { return newToken(rand.Reader) }

func newToken(random io.Reader) (string, error) {
	token := make([]byte, tokenBytes)
	if _, err := io.ReadFull(random, token); err != nil {
		return "", fmt.Errorf("create a random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(token), nil
}

func held(element *list.Element) *Session { return element.Value.(*Session) }

func (s *Session) expired(now time.Time) bool {
	return now.Sub(s.LastSeen) >= idleLimit || now.Sub(s.Created) >= absoluteLimit
}
