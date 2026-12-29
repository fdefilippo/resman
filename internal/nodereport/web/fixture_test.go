package web

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

const (
	testHost     = "report.example:1975"
	testPassword = "correct horse"
	testRemote   = "192.0.2.7"
)

// fixture is a handler with a settable clock, daemon and authentication service.
type fixture struct {
	t       *testing.T
	handler *server

	mu         sync.Mutex // Guards the fields below.
	now        time.Time
	realTime   bool // Ignore now, inside a synctest bubble.
	generation string
	statusErr  error
	statuses   int           // Calls of Status.
	statusTime time.Duration // Of each of them.
	requests   []authcheck.Request
	check      func(context.Context, authcheck.Request) (authcheck.Response, error)
	log        bytes.Buffer
	secrets    []string

	status    reportapi.Status // Host and PolicyGeneration are filled in.
	usage     reportapi.Usage
	slowUsage bool // Usage lasts until its caller gives up.
	current   []reportapi.CurrentUser
	series    func(uid int, metric reportapi.SeriesMetric, start, end time.Time) reportapi.Series // Nil for one point.
	hostCPU   func(start, end time.Time) reportapi.Series                                         // Nil for one point.
	decisions reportapi.Decisions                                                                 // Oldest first.
	maxCycles int                                                                                 // Of one answer, if not zero, instead of the limit of the request.
	asked     []cycleRequest
	processes reportapi.Processes
	history   map[string]error // What each history call returns, by its name.
	calls     []string         // History calls.
	reading   bool             // A history call is running.
}

// cycleRequest holds the arguments of a call of Decisions.
type cycleRequest struct {
	start, end time.Time
	limit      int
}

// Write implements io.Writer for the log.
func (f *fixture) Write(line []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.log.Write(line)
}

type fakeAPI struct {
	API // Any other method panics.
	*fixture
}

func (a fakeAPI) Status(context.Context) (reportapi.Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.statuses++
	a.now = a.now.Add(a.statusTime)
	if a.statusErr != nil {
		return reportapi.Status{}, a.statusErr
	}
	status := a.status
	status.Host, status.PolicyGeneration = "host01", a.generation
	return status, nil
}

// read records a history call and reports one that overlaps another.
func (a fakeAPI) read(name string) error {
	a.mu.Lock()
	overlaps := a.reading
	a.reading = true
	a.calls = append(a.calls, name)
	err := a.history[name]
	a.mu.Unlock()
	if overlaps {
		a.t.Errorf("%s runs together with another history request", name)
	}
	runtime.Gosched()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reading = false
	return err
}

func (a fakeAPI) Usage(ctx context.Context, start, end time.Time) (reportapi.Usage, error) {
	err := a.read("usage")
	if a.slowUsage {
		<-ctx.Done()
		return reportapi.Usage{}, fmt.Errorf("%w: %w", reportapi.ErrUnreachable, ctx.Err())
	}
	usage := a.usage
	usage.Range = reportapi.Range{Start: start.Truncate(time.Minute), End: end.Truncate(time.Minute)}
	return usage, err
}

func (a fakeAPI) UserSeries(_ context.Context, uids []int, metric reportapi.SeriesMetric, start, end time.Time) (reportapi.UserSeries, error) {
	err := a.read(fmt.Sprintf("series %s %v", metric, uids))
	if err == nil {
		err = a.history["series"]
	}
	result := reportapi.UserSeries{Range: reportapi.Range{Start: start, End: end}, Users: map[int]reportapi.Series{}}
	for _, uid := range uids {
		if a.series != nil {
			result.Users[uid] = a.series(uid, metric, start, end)
			continue
		}
		result.Users[uid] = reportapi.Series{Bucket: time.Hour, Points: []reportapi.Point{{Start: end.Add(-2 * time.Hour), Value: known(250)}}}
	}
	return result, err
}

func (a fakeAPI) HostCPU(_ context.Context, start, end time.Time) (reportapi.HostCPU, error) {
	err := a.read("host CPU")
	result := reportapi.HostCPU{Range: reportapi.Range{Start: start, End: end}}
	if a.hostCPU != nil {
		result.Series = a.hostCPU(start, end)
	} else {
		result.Series = reportapi.Series{Bucket: time.Hour, Points: []reportapi.Point{{Start: end.Add(-2 * time.Hour), Value: known(63)}}}
	}
	return result, err
}

func (a fakeAPI) Decisions(_ context.Context, start, end time.Time, limit int) (reportapi.Decisions, error) {
	err := a.read("decisions")
	a.asked = append(a.asked, cycleRequest{start, end, limit})
	limit = min(limit, orDefault(a.maxCycles, limit))
	answer := reportapi.Decisions{Range: reportapi.Range{Start: start, End: end}}
	for _, cycle := range a.decisions.Decisions {
		if !cycle.FinishedAt.Before(start) && cycle.FinishedAt.Before(end) {
			answer.Decisions = append(answer.Decisions, cycle)
		}
	}
	for i := range answer.Decisions { // By default, one cycle for each decision.
		cycle := &answer.Decisions[i]
		cycle.Cycles = orDefault(cycle.Cycles, 1)
		cycle.FirstFinishedAt = orDefault(cycle.FirstFinishedAt, cycle.FinishedAt)
	}
	answer.Decisions = answer.Decisions[max(0, len(answer.Decisions)-limit):]
	answer.LimitReached = a.decisions.LimitReached || len(answer.Decisions) >= limit
	return answer, err
}

func (a fakeAPI) CurrentUsers(context.Context) ([]reportapi.CurrentUser, error) {
	if err := a.read("current users"); err != nil {
		return nil, err
	}
	return a.current, nil
}

func (a fakeAPI) Processes(_ context.Context, query reportapi.ProcessQuery) (reportapi.Processes, error) {
	err := a.read(fmt.Sprintf("processes of at least %v, %d rows", query.MinRuntime, query.Limit))
	if err == nil {
		err = a.history["processes"]
	}
	return a.processes, err
}

type fakeAuth struct{ *fixture }

func (a fakeAuth) Check(ctx context.Context, request authcheck.Request) (authcheck.Response, error) {
	a.mu.Lock()
	a.requests = append(a.requests, request)
	check := a.check
	a.mu.Unlock()
	return check(ctx, request)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, now: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC), generation: "g1", secrets: []string{testPassword}}
	f.answer(authcheck.OutcomeAccepted, nil)
	handler, err := newServer(Options{
		API: fakeAPI{fixture: f}, Auth: fakeAuth{f},
		Sessions: session.NewStore(f.clock), Throttle: session.NewThrottle(f.clock),
		Log: slog.New(slog.NewTextHandler(f, nil)),
	}, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	handler.refusalTime = 0
	f.handler = handler
	t.Cleanup(func() {
		logged := f.logged()
		for _, secret := range f.secrets {
			if strings.Contains(logged, secret) {
				t.Errorf("the log contains the secret %q:\n%s", secret, logged)
			}
		}
	})
	return f
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.realTime {
		return time.Now()
	}
	return f.now
}

func (f *fixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func (f *fixture) daemon(generation string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.generation, f.statusErr = generation, err
}

// answer makes the authentication service answer every check alike, for the
// account "anna" and the policy that the daemon has at that time.
func (f *fixture) answer(outcome authcheck.Outcome, err error) {
	f.answerWith(func(context.Context, authcheck.Request) (authcheck.Response, error) {
		response := authcheck.Response{Outcome: outcome}
		if outcome == authcheck.OutcomeAccepted {
			f.mu.Lock()
			defer f.mu.Unlock()
			response.Username, response.Generation = "anna", f.generation
		}
		return response, err
	})
}

func (f *fixture) answerWith(check func(context.Context, authcheck.Request) (authcheck.Response, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.check = check
}

func (f *fixture) checks() []authcheck.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]authcheck.Request(nil), f.requests...)
}

func (f *fixture) logged() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.log.String()
}

// browser keeps cookies as a browser does.
type browser struct {
	f       *fixture
	remote  string
	cookies map[string]string
}

func (f *fixture) browser() *browser {
	return &browser{f: f, remote: testRemote + ":50000", cookies: map[string]string{}}
}

// request builds a request like a current browser's same-origin one. Headers are
// name and value pairs; an empty value removes the header.
func (b *browser) request(method, path string, form url.Values, headers ...string) *http.Request {
	r := httptest.NewRequest(method, "https://"+testHost+path, strings.NewReader(form.Encode()))
	r.RemoteAddr = b.remote
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "null") // The effect of "Referrer-Policy: no-referrer".
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Del(headers[i])
		if headers[i+1] != "" {
			r.Header.Set(headers[i], headers[i+1])
		}
	}
	for name, value := range b.cookies {
		r.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	return r
}

func (b *browser) send(r *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	b.f.handler.ServeHTTP(recorder, r)
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.MaxAge < 0 {
			delete(b.cookies, cookie.Name)
			continue
		}
		b.cookies[cookie.Name] = cookie.Value
		b.f.mu.Lock()
		b.f.secrets = append(b.f.secrets, cookie.Value)
		b.f.mu.Unlock()
	}
	return recorder
}

func (b *browser) get(path string, headers ...string) *httptest.ResponseRecorder {
	return b.send(b.request(http.MethodGet, path, nil, headers...))
}

func (b *browser) post(path string, form url.Values, headers ...string) *httptest.ResponseRecorder {
	return b.send(b.request(http.MethodPost, path, form, headers...))
}

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// token returns the CSRF token in the form of a page.
func (b *browser) token(page *httptest.ResponseRecorder) string {
	b.f.t.Helper()
	match := csrfField.FindStringSubmatch(page.Body.String())
	if match == nil {
		b.f.t.Fatalf("status %d: no form in %s", page.Code, page.Body)
	}
	b.f.mu.Lock()
	b.f.secrets = append(b.f.secrets, match[1])
	b.f.mu.Unlock()
	return match[1]
}

func (b *browser) signInAs(username string, headers ...string) *httptest.ResponseRecorder {
	b.f.t.Helper()
	form := url.Values{"csrf": {b.token(b.get("/login"))}, "username": {username}, "password": {testPassword}}
	return b.post("/login", form, headers...)
}

// signedIn returns a browser with a new session.
func (f *fixture) signedIn() *browser {
	f.t.Helper()
	b := f.browser()
	if answer := b.signInAs("anna"); answer.Code != http.StatusSeeOther || b.cookies[sessionCookie] == "" {
		f.t.Fatalf("sign-in: status %d, %s", answer.Code, answer.Body)
	}
	return b
}
