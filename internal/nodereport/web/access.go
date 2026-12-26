package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

const (
	recheckInterval = 5 * time.Minute
	// recheckPause follows a check that could not be completed.
	recheckPause = 30 * time.Second
	// unconfirmedLimit ends a session that no check has accepted for so long.
	unconfirmedLimit = 30 * time.Minute

	// The authentication socket accepts 8 connections at a time. Sign-ins cannot
	// take the turns of rechecks, and one connection stays free for a check whose
	// client has given up.
	signInSlots  = 4
	recheckSlots = 3
	// queueTime bounds the wait of a recheck for its turn.
	queueTime = 10 * time.Second

	// statusLifetime is how long all sessions share one answer of the daemon.
	statusLifetime = 5 * time.Second
)

// refreshHeader marks a request that a page sent by itself. It does not extend the
// idle time of the session.
const refreshHeader = "Resman-Report-Refresh"

type sessionHandler func(http.ResponseWriter, *http.Request, session.Session)

// signedIn calls next with a live session whose account was checked recently.
// Every other request goes to the sign-in page.
func (s *server) signedIn(next sessionHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := cookieValue(r, sessionCookie)
		current, live := s.Sessions.Get(id, r.Header.Get(refreshHeader) == "")
		if live {
			if err := s.recheckIfDue(r.Context(), current); err != nil {
				// Only this browser stopped waiting, so the session goes on.
				http.Error(w, "The request ended before the account was checked.", http.StatusServiceUnavailable)
				return
			}
			current, live = s.Sessions.Get(id, false)
		}
		if !live {
			if id != "" {
				clearCookie(w, sessionCookie)
			}
			if r.Header.Get("HX-Request") != "" {
				// htmx would follow a redirection and put the form inside the page. This
				// header makes it leave the page instead.
				w.Header().Set("HX-Redirect", "/login")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r, current)
	}
}

// recheckIfDue returns after the check that a session needs, if any, and fails
// only when ctx ends first. Concurrent requests of a session share one check,
// which goes on without them.
func (s *server) recheckIfDue(ctx context.Context, current session.Session) error {
	latest := s.status.get(ctx)
	if !s.due(current, latest) {
		return ctx.Err()
	}
	_, err := s.rechecks.do(ctx, current.ID, func() struct{} {
		s.recheck(current.ID, latest)
		return struct{}{}
	})
	return err
}

// due decides whether an account must be checked now. A change of the allowed
// groups is noticed by the first request that comes statusLifetime after it, or
// later by the time that the daemon took for the shared answer.
func (s *server) due(current session.Session, latest snapshot) bool {
	now := s.now()
	age := now.Sub(current.CheckedAt)
	switch {
	case age >= unconfirmedLimit:
		return true
	case now.Sub(current.PostponedAt) < recheckPause:
		return false
	case age >= recheckInterval:
		return true
	}
	// An older answer of the daemon says nothing about the policy that the check
	// applied. An unknown generation is not a changed one.
	return latest.err == nil && latest.asked.After(current.CheckedAt) &&
		latest.status.PolicyGeneration != "" && latest.status.PolicyGeneration != current.Generation
}

// recheck asks whether the account of a session may still sign in, and ends the
// session if not.
func (s *server) recheck(id string, latest snapshot) {
	current, live := s.Sessions.Get(id, false)
	if !live || !s.due(current, latest) {
		return // Another request has just done it.
	}
	log := s.Log.With("account", current.Username, "remote", current.Remote)
	response, err := s.askAgain(current)
	switch {
	case err == nil && response.Outcome == authcheck.OutcomeAccepted && response.Username == current.Username:
		s.Sessions.Confirm(id, response.Generation)
	case err == nil && response.Outcome == authcheck.OutcomeAccepted:
		s.Sessions.Delete(id)
		log.Warn("Session ended", "reason", "the check returned another account", "returned", response.Username)
	case err == nil && response.Outcome == authcheck.OutcomeRefused:
		s.Sessions.Delete(id)
		log.Warn("Session ended", "reason", "the account was refused")
	case s.now().Sub(current.CheckedAt) >= unconfirmedLimit:
		s.Sessions.Delete(id)
		log.Warn("Session ended", "reason", "the account could not be checked in time", "error", unavailableCheck(err))
	default:
		s.Sessions.Postpone(id)
		log.Error("Session check unavailable", "last_accepted", current.CheckedAt, "error", unavailableCheck(err))
	}
}

// unavailableCheck returns why a check gave no decision. An answer without one has no
// error here: the service that checks accounts logs its reason itself.
func unavailableCheck(err error) error {
	if err != nil {
		return err
	}
	return errors.New("the access check was unavailable; the journal of resman-report-auth@ has the reason")
}

// askAgain waits for a turn, then checks the account from the address at sign-in.
func (s *server) askAgain(current session.Session) (authcheck.Response, error) {
	timeout := time.NewTimer(s.queueTime)
	defer timeout.Stop()
	select {
	case s.recheckSlots <- struct{}{}:
		defer func() { <-s.recheckSlots }()
	case <-timeout.C:
		return authcheck.Response{}, errors.New("too many sessions are being checked")
	}
	return s.Auth.Check(context.Background(), authcheck.Request{
		Operation: authcheck.OperationRecheck, Username: current.Username, RemoteAddress: current.Remote,
	})
}

// snapshot is one answer of the daemon.
type snapshot struct {
	status   reportapi.Status
	err      error
	asked    time.Time // The answer is not older than this.
	answered time.Time // The answer is shared for statusLifetime from here.
}

// statusCache shares the daemon's status between all requests. An error is kept
// for the same time, so a daemon that hangs does not delay every page. The time
// starts with the answer, which can take longer than the lifetime itself.
type statusCache struct {
	api     API
	log     *slog.Logger
	now     func() time.Time
	flights flights[struct{}, snapshot]

	mu     sync.Mutex // Never held during a request to the daemon.
	latest snapshot
}

// get returns a recent answer. When ctx ends first, the result holds its error.
func (c *statusCache) get(ctx context.Context) snapshot {
	if known, fresh := c.known(); fresh {
		return known
	}
	latest, err := c.flights.do(ctx, struct{}{}, c.fetch)
	if err != nil {
		return snapshot{err: err}
	}
	return latest
}

func (c *statusCache) known() (snapshot, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest, now.Sub(c.latest.answered) < statusLifetime
}

func (c *statusCache) fetch() snapshot {
	previous, fresh := c.known()
	if fresh {
		return previous // Another request has just done it.
	}
	next := snapshot{asked: c.now()}
	next.status, next.err = c.api.Status(context.Background())
	next.answered = c.now()
	switch {
	case next.err != nil && previous.err == nil:
		c.log.Warn("ResMan is not reachable", "error", next.err)
	case next.err == nil && previous.err != nil:
		c.log.Info("ResMan is reachable again")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latest = next
	return next
}

// flights runs at most one call for each key. Whoever asks while it runs gets the
// same result. The zero value is ready.
type flights[K comparable, V any] struct {
	mu      sync.Mutex // Never held during a call.
	running map[K]*flight[V]
}

type flight[V any] struct {
	done  chan struct{} // Closed after value is set.
	value V
}

// do fails only when ctx ends first. The call itself goes on.
func (f *flights[K, V]) do(ctx context.Context, key K, call func() V) (V, error) {
	joined := f.join(key, call)
	select {
	case <-joined.done:
		return joined.value, nil
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

func (f *flights[K, V]) join(key K, call func() V) *flight[V] {
	f.mu.Lock()
	defer f.mu.Unlock()
	if running, found := f.running[key]; found {
		return running
	}
	started := &flight[V]{done: make(chan struct{})}
	if f.running == nil {
		f.running = make(map[K]*flight[V])
	}
	f.running[key] = started
	go func() {
		started.value = call()
		f.mu.Lock()
		delete(f.running, key)
		f.mu.Unlock()
		close(started.done)
	}()
	return started
}
