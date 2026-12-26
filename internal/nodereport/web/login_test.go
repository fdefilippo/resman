package web

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
)

func TestSignIn(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		f := newFixture(t)
		b := f.browser()
		answer := b.signInAs("ANNA")
		if answer.Code != http.StatusSeeOther || answer.Header().Get("Location") != "/" {
			t.Fatalf("status %d, location %q", answer.Code, answer.Header().Get("Location"))
		}
		var cookie *http.Cookie
		for _, candidate := range answer.Result().Cookies() {
			if candidate.Name == "__Host-resman_report" {
				cookie = candidate
			}
		}
		if cookie == nil || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode ||
			cookie.Path != "/" || cookie.Domain != "" || cookie.MaxAge != 0 || !cookie.Expires.IsZero() {
			t.Fatalf("session cookie = %+v", cookie)
		}
		want := authcheck.Request{Operation: authcheck.OperationLogin, Username: "ANNA", Password: testPassword, RemoteAddress: testRemote}
		if checks := f.checks(); len(checks) != 1 || checks[0] != want {
			t.Fatalf("checks = %+v", checks)
		}
		home := b.get("/")
		for _, text := range []string{"host01", "anna", `action="/logout"`} {
			if home.Code != http.StatusOK || !strings.Contains(home.Body.String(), text) {
				t.Fatalf("status %d, no %q in %s", home.Code, text, home.Body)
			}
		}
		if log := f.logged(); !strings.Contains(log, `msg="Sign-in accepted" account=anna remote=192.0.2.7`) {
			t.Fatalf("log = %s", log)
		}
		if answer := b.get("/login"); answer.Code != http.StatusSeeOther || answer.Header().Get("Location") != "/" {
			t.Fatalf("sign-in page while signed in: status %d", answer.Code)
		}
	})

	t.Run("every refusal looks the same", func(t *testing.T) {
		// The service gives only an outcome, so the cases differ by account and by
		// what a careless service could add.
		var first string
		for _, tt := range []struct {
			name, username string
			response       authcheck.Response
		}{
			{"wrong password", "anna", authcheck.Response{Outcome: authcheck.OutcomeRefused}},
			{"locked account", "bruno", authcheck.Response{Outcome: authcheck.OutcomeRefused, Generation: "g1"}},
			{"missing group", "carla", authcheck.Response{Outcome: authcheck.OutcomeRefused, Username: "carla", Generation: "g1"}},
			{"unknown account", "nobody-here", authcheck.Response{Outcome: authcheck.OutcomeRefused}},
			{"empty name", "", authcheck.Response{Outcome: authcheck.OutcomeAccepted}}, // The service is not asked.
			{"oversized name", strings.Repeat("a", 257), authcheck.Response{Outcome: authcheck.OutcomeAccepted}},
		} {
			f := newFixture(t)
			f.answerWith(func(context.Context, authcheck.Request) (authcheck.Response, error) { return tt.response, nil })
			b := f.browser()
			token := b.token(b.get("/login"))
			answer := b.post("/login", url.Values{"csrf": {token}, "username": {tt.username}, "password": {testPassword}})
			// Only the form token differs between browsers.
			body := strings.ReplaceAll(answer.Body.String(), token, "TOKEN")
			if first == "" {
				first = body
			}
			if answer.Code != http.StatusUnauthorized || body != first || !strings.Contains(body, "refused") {
				t.Errorf("%s: status %d, body %s\nwant %s", tt.name, answer.Code, body, first)
			}
			if b.cookies[sessionCookie] != "" {
				t.Errorf("%s: a session was created", tt.name)
			}
			if !strings.Contains(f.logged(), `level=WARN msg="Sign-in refused"`) {
				t.Errorf("%s: log = %s", tt.name, f.logged())
			}
		}
	})

	for _, tt := range []struct {
		name    string
		outcome authcheck.Outcome
		err     error
	}{
		{"service answers unavailable", authcheck.OutcomeUnavailable, nil},
		{"service unreachable", authcheck.OutcomeUnavailable, errors.New("connection refused")},
		{"an error never accepts", authcheck.OutcomeAccepted, errors.New("broken answer")},
		{"unknown outcome", "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.answer(tt.outcome, tt.err)
			b := f.browser()
			for range 6 { // An outage is not a failure of the user.
				answer := b.signInAs("anna")
				if body := answer.Body.String(); answer.Code != http.StatusServiceUnavailable || !strings.Contains(body, "not available") || strings.Contains(body, "refused") {
					t.Fatalf("status %d, body %s", answer.Code, body)
				}
			}
			if log := f.logged(); b.cookies[sessionCookie] != "" || !strings.Contains(log, `level=ERROR msg="Sign-in unavailable" account=anna remote=192.0.2.7`) {
				t.Fatalf("cookies = %v, log = %s", b.cookies, log)
			}
			if err := orDefault(tt.err, errors.New("resman-report-auth@")); strings.Contains(f.logged(), "<nil>") || !strings.Contains(f.logged(), err.Error()) {
				t.Errorf("the log does not say where the reason is: %s", f.logged())
			}
		})
	}

	t.Run("a new session has a new identifier", func(t *testing.T) {
		f := newFixture(t)
		b := f.signedIn()
		old := b.cookies[sessionCookie]
		b.signInAgain(t)
		if b.cookies[sessionCookie] == old {
			t.Fatal("the identifier was reused")
		}
		if _, live := f.handler.Sessions.Get(old, false); live {
			t.Fatal("the previous session is still valid")
		}
		planted := f.browser()
		planted.cookies[sessionCookie] = "planted"
		planted.signInAs("anna")
		if planted.cookies[sessionCookie] == "planted" {
			t.Fatal("a planted identifier was adopted")
		}
	})

	t.Run("a check outlives its request", func(t *testing.T) {
		f := newFixture(t)
		b := f.browser()
		form := url.Values{"csrf": {b.token(b.get("/login"))}, "username": {"anna"}, "password": {"wrong"}}
		ctx, cancel := context.WithCancel(t.Context())
		f.answerWith(func(check context.Context, _ authcheck.Request) (authcheck.Response, error) {
			cancel()
			if err := check.Err(); err != nil {
				t.Errorf("the check ended with its request: %v", err)
			}
			return authcheck.Response{Outcome: authcheck.OutcomeRefused}, nil
		})
		b.send(b.request(http.MethodPost, "/login", form).WithContext(ctx))
		if !strings.Contains(f.logged(), "Sign-in refused") {
			t.Fatal("the refusal was not counted")
		}
	})
}

// signInAgain posts the form that was open before the first sign-in.
func (b *browser) signInAgain(t *testing.T) {
	t.Helper()
	b.cookies[loginCookie] = "open-form"
	form := url.Values{"csrf": {"open-form"}, "username": {"anna"}, "password": {testPassword}}
	if answer := b.post("/login", form); answer.Code != http.StatusSeeOther {
		t.Fatalf("status %d", answer.Code)
	}
}

func TestForgedForms(t *testing.T) {
	const own = "https://" + testHost
	for _, tt := range []struct {
		name    string
		token   func(string) string
		headers []string
		allowed bool
	}{
		{name: "current browser", allowed: true},
		{name: "matching origin", headers: []string{"Origin", own}, allowed: true},
		{name: "only a matching origin", headers: []string{"Origin", own, "Sec-Fetch-Site", ""}, allowed: true},
		{name: "neither header", headers: []string{"Origin", "", "Sec-Fetch-Site", ""}, allowed: true},
		{name: "neither header and no token", token: func(string) string { return "" }, headers: []string{"Origin", "", "Sec-Fetch-Site", ""}},
		{name: "no token", token: func(string) string { return "" }},
		{name: "wrong token", token: func(token string) string { return token[1:] + token[:1] }},
		{name: "cross-site", headers: []string{"Sec-Fetch-Site", "cross-site"}},
		{name: "another port of this host", headers: []string{"Sec-Fetch-Site", "same-site"}},
		{name: "no initiator", headers: []string{"Sec-Fetch-Site", "none"}},
		{name: "other origin only", headers: []string{"Origin", "https://evil.example", "Sec-Fetch-Site", ""}},
		{name: "other origin claiming the same site", headers: []string{"Origin", "https://evil.example"}},
		{name: "other port in the origin", headers: []string{"Origin", "https://report.example:8443", "Sec-Fetch-Site", ""}},
		{name: "plain HTTP origin", headers: []string{"Origin", "http://" + testHost, "Sec-Fetch-Site", ""}},
		{name: "anonymous origin only", headers: []string{"Origin", "null", "Sec-Fetch-Site", ""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			change := tt.token
			if change == nil {
				change = func(token string) string { return token }
			}
			want := http.StatusForbidden
			if tt.allowed {
				want = http.StatusSeeOther
			}

			f := newFixture(t)
			b := f.browser()
			form := url.Values{"csrf": {change(b.token(b.get("/login")))}, "username": {"anna"}, "password": {testPassword}}
			if answer := b.post("/login", form, tt.headers...); answer.Code != want {
				t.Errorf("sign-in: status %d, want %d", answer.Code, want)
			}
			if got := len(f.checks()) == 1; got != tt.allowed {
				t.Errorf("password checked = %v", got)
			}

			b = f.signedIn()
			form = url.Values{"csrf": {change(b.token(b.get("/")))}}
			id := b.cookies[sessionCookie]
			if answer := b.post("/logout", form, tt.headers...); answer.Code != want {
				t.Errorf("sign-out: status %d, want %d", answer.Code, want)
			}
			if _, live := f.handler.Sessions.Get(id, false); live == tt.allowed {
				t.Errorf("session live = %v after sign-out", live)
			}
		})
	}

	t.Run("a form token without its cookie", func(t *testing.T) {
		b := newFixture(t).browser()
		form := url.Values{"csrf": {b.token(b.get("/login"))}, "username": {"anna"}, "password": {testPassword}}
		clear(b.cookies)
		answer := b.post("/login", form)
		if answer.Code != http.StatusForbidden || b.token(answer) == form.Get("csrf") {
			t.Fatalf("status %d", answer.Code)
		}
	})
	t.Run("values in the address do not count", func(t *testing.T) {
		b := newFixture(t).browser()
		token := b.token(b.get("/login"))
		if answer := b.post("/login?csrf="+token, url.Values{"username": {"anna"}, "password": {testPassword}}); answer.Code != http.StatusForbidden {
			t.Fatalf("status %d", answer.Code)
		}
	})
	t.Run("an oversized form", func(t *testing.T) {
		f := newFixture(t)
		b := f.browser()
		form := url.Values{"csrf": {b.token(b.get("/login"))}, "username": {"anna"}, "password": {strings.Repeat("x", 20<<10)}}
		if answer := b.post("/login", form); answer.Code != http.StatusBadRequest || len(f.checks()) != 0 {
			t.Fatalf("status %d, %d checks", answer.Code, len(f.checks()))
		}
	})
}

func TestSignOut(t *testing.T) {
	f := newFixture(t)
	b := f.signedIn()
	token := b.token(b.get("/"))
	// Signing out must work while accounts cannot be checked.
	f.advance(10 * time.Minute)
	f.answer(authcheck.OutcomeUnavailable, nil)
	for range 2 { // The second one has no session any more.
		answer := b.post("/logout", url.Values{"csrf": {token}})
		if answer.Code != http.StatusSeeOther || answer.Header().Get("Location") != "/login" || b.cookies[sessionCookie] != "" {
			t.Fatalf("status %d, cookies %v", answer.Code, b.cookies)
		}
	}
	if log := f.logged(); strings.Count(log, `msg="Signed out" account=anna remote=192.0.2.7`) != 1 || len(f.checks()) != 1 {
		t.Fatalf("%d checks, log = %s", len(f.checks()), log)
	}
}

func TestSignInThrottle(t *testing.T) {
	f := newFixture(t)
	f.answer(authcheck.OutcomeRefused, nil)
	b := f.browser()
	for range 6 {
		for _, username := range []string{"anna", "nobody-here"} {
			if answer := b.signInAs(username); answer.Code != http.StatusUnauthorized {
				t.Fatalf("status %d", answer.Code)
			}
		}
		f.advance(time.Second)
	}
	f.advance(-500 * time.Millisecond) // 1.5 of the 2 seconds remain.

	other := f.browser()
	other.remote = "[2001:db8::7]:50000"
	var bodies []string
	for _, tt := range []struct {
		name     string
		b        *browser
		username string
	}{
		{"known account", other, "anna"},
		{"unknown account", b, "nobody-here"},
	} {
		token := tt.b.token(tt.b.get("/login"))
		// The right password must not shorten the wait.
		f.answer(authcheck.OutcomeAccepted, nil)
		answer := tt.b.post("/login", url.Values{"csrf": {token}, "username": {tt.username}, "password": {testPassword}},
			"X-Forwarded-For", "198.51.100.9", "Forwarded", "for=198.51.100.9", "X-Real-IP", "198.51.100.9")
		if answer.Code != http.StatusTooManyRequests || answer.Header().Get("Retry-After") != "2" || !strings.Contains(answer.Body.String(), "Wait 2 seconds") {
			t.Fatalf("%s: status %d, Retry-After %q, body %s", tt.name, answer.Code, answer.Header().Get("Retry-After"), answer.Body)
		}
		bodies = append(bodies, strings.ReplaceAll(answer.Body.String(), token, "TOKEN"))
	}
	if bodies[0] != bodies[1] {
		t.Fatalf("the answers differ:\n%s\n%s", bodies[0], bodies[1])
	}
	if got := len(f.checks()); got != 12 {
		t.Fatalf("%d checks, want none while waiting", got)
	}
	log := f.logged()
	if !strings.Contains(log, `level=WARN msg="Sign-in throttled" account=anna remote=2001:db8::7`) || strings.Contains(log, "198.51.100.9") {
		t.Fatalf("log = %s", log)
	}

	f.advance(2 * time.Second)
	if answer := b.signInAs("anna"); answer.Code != http.StatusSeeOther {
		t.Fatalf("after the wait: status %d", answer.Code)
	}
}

func TestUncheckableInputIsNotCounted(t *testing.T) {
	f := newFixture(t)
	b := f.browser()
	for range 30 {
		for _, change := range []url.Values{{"username": {""}}, {"username": {strings.Repeat("a", 257)}}, {"password": {""}}, {"password": {strings.Repeat("x", 5000)}}} {
			form := url.Values{"csrf": {b.token(b.get("/login"))}, "username": {"anna"}, "password": {testPassword}}
			maps.Copy(form, change)
			if answer := b.post("/login", form); answer.Code != http.StatusUnauthorized {
				t.Fatalf("status %d", answer.Code)
			}
		}
	}
	if answer := b.signInAs("anna"); answer.Code != http.StatusSeeOther || len(f.checks()) != 1 {
		t.Fatalf("status %d, %d checks", answer.Code, len(f.checks()))
	}
}

func TestRefusalTime(t *testing.T) {
	type check struct {
		outcome authcheck.Outcome
		takes   time.Duration
	}
	for _, tt := range []struct {
		name     string
		check    check
		username string
		want     time.Duration
	}{
		{"missing group", check{authcheck.OutcomeRefused, 0}, "anna", 5 * time.Second},
		{"wrong password", check{authcheck.OutcomeRefused, 2 * time.Second}, "anna", 5 * time.Second},
		{"slow refusal", check{authcheck.OutcomeRefused, 7 * time.Second}, "anna", 7 * time.Second},
		{"empty name", check{authcheck.OutcomeAccepted, 0}, "", 0}, // It reveals nothing.
		{"accepted", check{authcheck.OutcomeAccepted, time.Second}, "anna", time.Second},
		{"unavailable", check{authcheck.OutcomeUnavailable, time.Second}, "anna", time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				f.handler.refusalTime = refusalTime
				f.answerWith(func(context.Context, authcheck.Request) (authcheck.Response, error) {
					<-time.After(tt.check.takes)
					return authcheck.Response{Outcome: tt.check.outcome, Username: "anna", Generation: "g1"}, nil
				})
				start := time.Now()
				f.browser().signInAs(tt.username)
				if got := time.Since(start); got != tt.want {
					t.Fatalf("answered after %v, want %v", got, tt.want)
				}
			})
		})
	}

	t.Run("while waiting", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFixture(t)
			f.handler.refusalTime = refusalTime
			f.answer(authcheck.OutcomeRefused, nil)
			b := f.browser()
			form := url.Values{"csrf": {b.token(b.get("/login"))}, "username": {"anna"}, "password": {"wrong"}}
			ctx, leave := context.WithCancel(t.Context())
			start, done := time.Now(), make(chan struct{})
			go func() {
				defer close(done)
				b.send(b.request(http.MethodPost, "/login", form).WithContext(ctx))
			}()
			synctest.Wait()
			// The failure is counted and logged, and the slot is free.
			other := f.browser()
			other.remote = "198.51.100.9:50000"
			f.handler.refusalTime = 0
			for range 4 {
				other.signInAs("anna")
			}
			if answer := other.signInAs("anna"); answer.Code != http.StatusTooManyRequests || !strings.Contains(f.logged(), "Sign-in refused") || len(f.handler.signInSlots) != 0 {
				t.Errorf("slots = %d, log = %s", len(f.handler.signInSlots), f.logged())
			}
			leave()
			<-done
			if waited := time.Since(start); waited != 0 {
				t.Errorf("the wait went on for %v after the browser left", waited)
			}
		})
	})
}

// TestRefusalHidesTheCheckTime compares everything that a browser can see of a wrong
// password, which PAM delays, and of a right one without the group.
func TestRefusalHidesTheCheckTime(t *testing.T) {
	type answer struct {
		code       int
		retryAfter string
		body       string
		after      time.Duration
	}
	observe := func(t *testing.T, takes time.Duration) (seen []answer) {
		synctest.Test(t, func(t *testing.T) {
			f := newFixture(t)
			f.realTime = true // That of the bubble, so it passes during a check.
			f.handler.refusalTime = refusalTime
			f.answerWith(func(context.Context, authcheck.Request) (authcheck.Response, error) {
				<-time.After(takes)
				return authcheck.Response{Outcome: authcheck.OutcomeRefused}, nil
			})
			signIn := func(b *browser) answer {
				token := b.token(b.get("/login"))
				start := time.Now()
				got := b.post("/login", url.Values{"csrf": {token}, "username": {"anna"}, "password": {testPassword}})
				return answer{got.Code, got.Header().Get("Retry-After"), strings.ReplaceAll(got.Body.String(), token, "TOKEN"), time.Since(start)}
			}
			b, other := f.browser(), f.browser()
			other.remote = "198.51.100.9:50000"
			for range 12 {
				during := make(chan answer)
				go func() {
					<-time.After(500 * time.Millisecond) // The slow check is still running.
					during <- signIn(other)
				}()
				refused := signIn(b)
				seen = append(seen, refused, <-during, signIn(b))
				<-time.After(time.Minute)
			}
		})
		return seen
	}
	slow, fast := observe(t, 2*time.Second), observe(t, 10*time.Millisecond)
	throttled := 0
	for i := range slow {
		if slow[i] != fast[i] {
			t.Errorf("answer %d: slow check %d, %q, %v; fast check %d, %q, %v; same body = %v", i, slow[i].code, slow[i].retryAfter, slow[i].after,
				fast[i].code, fast[i].retryAfter, fast[i].after, slow[i].body == fast[i].body)
		}
		if slow[i].code == http.StatusTooManyRequests {
			throttled++
		}
	}
	if throttled < 10 {
		t.Errorf("only %d answers were throttled", throttled)
	}
}

func TestRunningCheckCounts(t *testing.T) {
	for _, tt := range []struct {
		name    string
		outcome authcheck.Outcome
		code    int
		next    int // Status of the next refusal, then of the attempt after it.
		after   int
	}{
		{"refused", authcheck.OutcomeRefused, http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusTooManyRequests},
		{"unavailable", authcheck.OutcomeUnavailable, http.StatusServiceUnavailable, http.StatusUnauthorized, http.StatusTooManyRequests},
		{"accepted", authcheck.OutcomeAccepted, http.StatusSeeOther, http.StatusUnauthorized, http.StatusUnauthorized},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.answer(authcheck.OutcomeRefused, nil)
			b := f.browser()
			for range 4 {
				b.signInAs("anna")
			}
			started, release := make(chan struct{}), make(chan struct{})
			f.answerWith(func(context.Context, authcheck.Request) (authcheck.Response, error) {
				if len(f.checks()) > 5 {
					return authcheck.Response{Outcome: authcheck.OutcomeRefused}, nil // It should have waited.
				}
				started <- struct{}{}
				<-release
				return authcheck.Response{Outcome: tt.outcome, Username: "anna", Generation: "g1"}, nil
			})
			finished := make(chan int)
			go func() { finished <- f.browser().signInAs("anna").Code }()
			<-started
			// Without the running check this would be the fifth guess, not the sixth.
			if answer := b.signInAs("anna"); answer.Code != http.StatusTooManyRequests || len(f.checks()) != 5 {
				t.Errorf("parallel guess: status %d, %d checks", answer.Code, len(f.checks()))
			}
			close(release)
			if code := <-finished; code != tt.code {
				t.Errorf("status %d, want %d", code, tt.code)
			}
			f.answer(authcheck.OutcomeRefused, nil)
			for i, want := range []int{tt.next, tt.after} {
				if answer := b.signInAs("anna"); answer.Code != want {
					t.Errorf("attempt %d after the check: status %d, want %d", i+1, answer.Code, want)
				}
			}
		})
	}
}

func TestEvictionIsLogged(t *testing.T) {
	f := newFixture(t)
	first := f.signedIn()
	for range 8 {
		f.signedIn()
	}
	if answer := first.get("/"); answer.Code != http.StatusSeeOther {
		t.Fatalf("status %d", answer.Code)
	}
	if log := f.logged(); strings.Count(log, `level=WARN msg="Session ended" account=anna remote=192.0.2.7 reason="too many sessions"`) != 1 {
		t.Fatalf("log = %s", log)
	}
}

func TestSignInConcurrency(t *testing.T) {
	f := newFixture(t)
	signedIn := f.signedIn()
	started, release := make(chan struct{}, signInSlots), make(chan struct{})
	f.answerWith(func(_ context.Context, request authcheck.Request) (authcheck.Response, error) {
		if request.Operation == authcheck.OperationLogin {
			started <- struct{}{}
			<-release
		}
		return authcheck.Response{Outcome: authcheck.OutcomeAccepted, Username: "anna", Generation: "g1"}, nil
	})
	finished := make(chan int)
	for range signInSlots {
		go func() { finished <- f.browser().signInAs("anna").Code }()
	}
	for range signInSlots {
		<-started
	}
	before := len(f.checks())
	if answer := f.browser().signInAs("anna"); answer.Code != http.StatusServiceUnavailable || len(f.checks()) != before {
		t.Errorf("sign-in above the limit: status %d", answer.Code)
	}
	f.advance(5 * time.Minute)
	if answer := signedIn.get("/"); answer.Code != http.StatusOK || len(f.checks()) != before+1 {
		t.Errorf("recheck during the sign-ins: status %d", answer.Code)
	}
	close(release)
	for range signInSlots {
		if code := <-finished; code != http.StatusSeeOther {
			t.Errorf("sign-in: status %d", code)
		}
	}
	if signInSlots+recheckSlots >= 8 {
		t.Errorf("%d concurrent checks reach MaxConnections=8 of the authentication socket", signInSlots+recheckSlots)
	}
}

func TestLoggedNames(t *testing.T) {
	f := newFixture(t)
	f.answer(authcheck.OutcomeRefused, nil)
	f.secrets = append(f.secrets, "Summer2026!")
	f.browser().signInAs("Summer2026!")
	// Canonical names come from PAM and may hold any printable text.
	f.answerWith(func(context.Context, authcheck.Request) (authcheck.Response, error) {
		return authcheck.Response{Outcome: authcheck.OutcomeAccepted, Username: "anna\x1b[2J\nlevel=forged", Generation: "g1"}, nil
	})
	f.browser().signInAs("anna")
	log := f.logged()
	if !strings.Contains(log, `account="anna\x1b[2J\nlevel=forged"`) || strings.Count(log, "\n") != 2 {
		t.Fatalf("log = %s", log)
	}
}
