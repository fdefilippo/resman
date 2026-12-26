package web

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/reportapi"
)

func TestRecheck(t *testing.T) {
	const (
		accepted    = authcheck.OutcomeAccepted
		refused     = authcheck.OutcomeRefused
		unavailable = authcheck.OutcomeUnavailable
	)
	type step struct {
		after      time.Duration
		generation string // Of the daemon; empty when it is unreachable.
		outcome    authcheck.Outcome
		checked    bool
		live       bool
	}
	for _, tt := range []struct {
		name  string
		steps []step
	}{
		{"before five minutes", []step{{5*time.Minute - 1, "g1", refused, false, true}}},
		{"after five minutes", []step{{5 * time.Minute, "g1", accepted, true, true}, {5*time.Minute - 1, "g1", refused, false, true}, {1, "g1", accepted, true, true}}},
		{"refused", []step{{5 * time.Minute, "g1", refused, true, false}, {0, "g1", accepted, false, false}}},
		{"changed groups", []step{{time.Minute, "g2", accepted, true, true}, {time.Minute, "g2", refused, false, true}}},
		{"changed groups, refused", []step{{time.Minute, "g2", refused, true, false}}},
		{"changed groups within the cache lifetime", []step{
			{time.Second, "g1", refused, false, true},
			{5*time.Second - 1, "g2", refused, false, true},
			{1, "g2", refused, true, false},
		}},
		{"an unavailable check is not repeated at once", []step{
			{5 * time.Minute, "g1", unavailable, true, true},
			{30*time.Second - 1, "g2", refused, false, true},
			{1, "g2", accepted, true, true},
		}},
		{"unavailable until thirty minutes", []step{
			{10 * time.Minute, "g1", unavailable, true, true},
			{10 * time.Minute, "g1", unavailable, true, true},
			{10*time.Minute - 1, "g1", unavailable, true, true},
			{1, "g1", unavailable, true, false}, // The limit overrides the pause between checks.
		}},
		{"available again at thirty minutes", []step{
			{14 * time.Minute, "g1", unavailable, true, true},
			{14 * time.Minute, "g1", unavailable, true, true},
			{2 * time.Minute, "g1", accepted, true, true},
			{4 * time.Minute, "g1", refused, false, true},
		}},
		{"daemon unreachable", []step{
			{time.Minute, "", refused, false, true}, // Unknown is not changed.
			{4 * time.Minute, "", unavailable, true, true},
			{14 * time.Minute, "", unavailable, true, true},
			{11 * time.Minute, "", unavailable, true, false},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			b := f.signedIn()
			for i, step := range tt.steps {
				f.advance(step.after)
				var err error
				if step.generation == "" {
					err = reportapi.ErrUnreachable
				}
				f.daemon(step.generation, err)
				f.answer(step.outcome, nil)
				before := len(f.checks())
				answer := b.get("/")
				checks := f.checks()[before:]
				if live := answer.Code == http.StatusOK; live != step.live || (!live && answer.Header().Get("Location") != "/login") {
					t.Fatalf("step %d: status %d, want live = %v", i, answer.Code, step.live)
				}
				if (len(checks) == 1) != step.checked || len(checks) > 1 {
					t.Fatalf("step %d: %d checks, want one = %v", i, len(checks), step.checked)
				}
				want := authcheck.Request{Operation: authcheck.OperationRecheck, Username: "anna", RemoteAddress: testRemote}
				if step.checked && checks[0] != want {
					t.Fatalf("step %d: request %+v, want %+v", i, checks[0], want)
				}
				if live := b.cookies[sessionCookie] != ""; live != step.live {
					t.Fatalf("step %d: cookie kept = %v", i, live)
				}
			}
			last := tt.steps[len(tt.steps)-1]
			if ended := strings.Contains(f.logged(), `level=WARN msg="Session ended" account=anna remote=192.0.2.7`); !last.live && !ended {
				t.Fatalf("log = %s", f.logged())
			}
		})
	}
}

func TestRecheckUsesTheSignInAddress(t *testing.T) {
	for _, tt := range []struct{ peer, want string }{
		{"192.0.2.7:50000", "192.0.2.7"},
		{"[::ffff:192.0.2.7]:50000", "192.0.2.7"},
		{"[2001:DB8:0::7]:50000", "2001:db8::7"},
		{"[fe80::1%eth0]:50000", "fe80::1%eth0"},
	} {
		t.Run(tt.peer, func(t *testing.T) {
			f := newFixture(t)
			b := f.browser()
			b.remote = tt.peer
			b.signInAs("anna")
			b.remote = "198.51.100.9:50000"
			f.advance(5 * time.Minute)
			b.get("/")
			checks := f.checks()
			if len(checks) != 2 || checks[0].RemoteAddress != tt.want || checks[1].RemoteAddress != tt.want {
				t.Fatalf("checks = %+v, want address %s", checks, tt.want)
			}
		})
	}
}

func TestRecheckRefusesAnotherAccount(t *testing.T) {
	f := newFixture(t)
	b := f.signedIn()
	f.answerWith(func(context.Context, authcheck.Request) (authcheck.Response, error) {
		return authcheck.Response{Outcome: authcheck.OutcomeAccepted, Username: "bruno", Generation: "g1"}, nil
	})
	f.advance(5 * time.Minute)
	if answer := b.get("/"); answer.Code != http.StatusSeeOther {
		t.Fatalf("status %d", answer.Code)
	}
}

func TestConcurrentRequestsShareOneRecheck(t *testing.T) {
	const requests = 20
	f := newFixture(t)
	b := f.signedIn()
	f.advance(5 * time.Minute)
	entered, release := make(chan struct{}, requests), make(chan struct{})
	f.answerWith(func(context.Context, authcheck.Request) (authcheck.Response, error) {
		entered <- struct{}{}
		<-release
		return authcheck.Response{Outcome: authcheck.OutcomeAccepted, Username: "anna", Generation: "g1"}, nil
	})

	// A request that leaves early does not end the check for the others.
	leaving, leave := context.WithCancel(t.Context())
	left := make(chan int)
	early := b.request(http.MethodGet, "/", nil).WithContext(leaving)
	go func() { left <- b.send(early).Code }()
	<-entered
	leave()
	if code := <-left; code != http.StatusServiceUnavailable {
		t.Errorf("abandoned request: status %d", code)
	}

	var group sync.WaitGroup
	for range requests {
		request := b.request(http.MethodGet, "/", nil)
		group.Go(func() {
			if answer := b.send(request); answer.Code != http.StatusOK {
				t.Errorf("status %d", answer.Code)
			}
		})
	}
	close(release)
	group.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	// One check and one status since the session became due.
	if len(f.requests) != 2 || f.statuses != 1 {
		t.Fatalf("%d checks and %d status requests, want 2 and 1", len(f.requests), f.statuses)
	}
}

func TestNeedlessRechecks(t *testing.T) {
	t.Run("an answer older than the sign-in", func(t *testing.T) {
		f := newFixture(t)
		first := f.signedIn()
		f.advance(time.Second)
		first.get("/") // All sessions now share this answer.
		f.daemon("g2", nil)
		f.advance(time.Second)
		second := f.signedIn()
		f.advance(time.Second)
		if second.get("/"); len(f.checks()) != 2 {
			t.Fatalf("%d checks, want only the two sign-ins", len(f.checks()))
		}
	})
	t.Run("a request that was late for the shared check", func(t *testing.T) {
		f := newFixture(t)
		b := f.signedIn()
		f.handler.recheck(b.cookies[sessionCookie], snapshot{})
		if len(f.checks()) != 1 {
			t.Fatalf("%d checks, want only the sign-in", len(f.checks()))
		}
	})
}

// The service that checks accounts logs its reason itself.
func TestUnavailableRecheckNamesTheJournal(t *testing.T) {
	f := newFixture(t)
	b := f.signedIn()
	f.answer(authcheck.OutcomeUnavailable, nil)
	for _, step := range []struct {
		wait time.Duration
		want string
	}{
		{5 * time.Minute, `msg="Session check unavailable"`},
		{14 * time.Minute, `msg="Session check unavailable"`}, // Or the session would end without use.
		{unconfirmedLimit - 19*time.Minute, `msg="Session ended"`},
	} {
		f.advance(step.wait)
		b.get("/")
		lines := strings.Split(strings.TrimSpace(f.logged()), "\n")
		if last := lines[len(lines)-1]; !strings.Contains(last, step.want) || !strings.Contains(last, "resman-report-auth@") || strings.Contains(last, "<nil>") {
			t.Errorf("after %v the log says: %s", step.wait, last)
		}
	}
}

func TestRecheckQueue(t *testing.T) {
	f := newFixture(t)
	b := f.signedIn()
	f.advance(5 * time.Minute)
	f.handler.queueTime = time.Millisecond
	for range recheckSlots {
		f.handler.recheckSlots <- struct{}{}
	}
	if answer := b.get("/"); answer.Code != http.StatusOK || len(f.checks()) != 1 {
		t.Fatalf("status %d, %d checks", answer.Code, len(f.checks()))
	}
	if !strings.Contains(f.logged(), "Session check unavailable") {
		t.Fatalf("log = %s", f.logged())
	}
	<-f.handler.recheckSlots
	f.handler.queueTime = time.Hour
	f.advance(30 * time.Second)
	if answer := b.get("/"); answer.Code != http.StatusOK || len(f.checks()) != 2 {
		t.Fatalf("status %d, %d checks", answer.Code, len(f.checks()))
	}
}

func TestAutomaticRefreshDoesNotExtendTheSession(t *testing.T) {
	for _, tt := range []struct {
		name    string
		headers []string
		want    int
	}{
		{"visit", nil, http.StatusOK},
		{"automatic refresh", []string{refreshHeader, "1"}, http.StatusSeeOther},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			b := f.signedIn()
			f.advance(10 * time.Minute)
			if answer := b.get("/", tt.headers...); answer.Code != http.StatusOK {
				t.Fatalf("status %d", answer.Code)
			}
			f.advance(10 * time.Minute)
			if answer := b.get("/"); answer.Code != tt.want {
				t.Fatalf("status %d, want %d", answer.Code, tt.want)
			}
		})
	}
}

func TestSlowDaemon(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
	}{
		{"hangs until the client gives up", reportapi.ErrUnreachable},
		{"answers late", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			b := f.signedIn()
			f.daemon("g1", tt.err)
			f.statusTime = 10 * time.Second
			for page := range 3 {
				if answer := b.get("/"); answer.Code != http.StatusOK || f.statuses != 1 {
					t.Fatalf("page %d: status %d after %d requests to the daemon, want one", page, answer.Code, f.statuses)
				}
			}
			f.advance(5 * time.Second)
			if b.get("/"); f.statuses != 2 {
				t.Fatalf("%d requests to the daemon, want 2", f.statuses)
			}
		})
	}
}

func TestStatusCache(t *testing.T) {
	f := newFixture(t)
	first, second := f.signedIn(), f.signedIn()
	f.advance(time.Second)
	for range 10 {
		first.get("/")
		second.get("/")
	}
	if f.statuses != 1 {
		t.Fatalf("%d status requests, want one for all sessions", f.statuses)
	}
	f.daemon("g1", reportapi.ErrUnreachable)
	for range 3 { // An outage is remembered too, and logged when it begins and ends.
		f.advance(5 * time.Second)
		for range 2 {
			if answer := first.get("/"); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "ResMan is not reachable") {
				t.Fatalf("status %d, body %s", answer.Code, answer.Body)
			}
		}
	}
	f.daemon("g1", nil)
	f.advance(5 * time.Second)
	first.get("/")
	log := f.logged()
	if f.statuses != 5 || strings.Count(log, `level=WARN msg="ResMan is not reachable"`) != 1 || strings.Count(log, "ResMan is reachable again") != 1 {
		t.Fatalf("%d status requests, log = %s", f.statuses, log)
	}
}
