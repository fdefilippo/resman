package web

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

func TestSecurityHeaders(t *testing.T) {
	f := newFixture(t)
	b := f.signedIn()
	stranger := f.browser()
	form := func(b *browser) url.Values {
		return url.Values{"csrf": {b.token(b.get("/login"))}, "username": {"anna"}, "password": {"x"}}
	}
	check := func(name string, want int, answer interface {
		Result() *http.Response
	}) {
		t.Helper()
		response := answer.Result()
		if response.StatusCode != want {
			t.Errorf("%s: status %d, want %d", name, response.StatusCode, want)
		}
		for header, value := range map[string]string{
			"Content-Security-Policy": "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'; form-action 'self'; base-uri 'none'",
			"Cache-Control":           "no-store",
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "no-referrer",
		} {
			if got := response.Header.Values(header); len(got) != 1 || got[0] != value {
				t.Errorf("%s: %s = %q", name, header, got)
			}
		}
	}
	check("page", 200, b.get("/"))
	check("sign-in page", 200, stranger.get("/login"))
	check("redirect to the sign-in page", 303, stranger.get("/"))
	check("cleaned path", 307, stranger.get("//login"))
	check("unknown path", 404, stranger.get("/absent"))
	check("wrong method", 405, stranger.send(stranger.request(http.MethodPut, "/login", nil)))
	check("forged form", 403, stranger.post("/login", url.Values{}, "Sec-Fetch-Site", "cross-site"))
	check("expired form", 403, stranger.post("/login", url.Values{}))
	check("unreadable form", 400, stranger.send(func() *http.Request {
		r := stranger.request(http.MethodPost, "/login", url.Values{})
		r.Body = io.NopCloser(strings.NewReader("%zz"))
		return r
	}()))
	f.answer(authcheck.OutcomeUnavailable, nil)
	check("unavailable", 503, stranger.post("/login", form(stranger)))
	f.answer(authcheck.OutcomeRefused, nil)
	for range 5 {
		check("refused", 401, stranger.post("/login", form(stranger)))
	}
	check("throttled", 429, stranger.post("/login", form(stranger)))
	check("sign-out", 303, b.post("/logout", url.Values{"csrf": {b.token(b.get("/"))}}))
}

func TestOnlySignInAndSignOutAcceptPost(t *testing.T) {
	f := newFixture(t)
	b := f.signedIn()
	paths := map[string]bool{}
	for _, route := range f.handler.routes() {
		method, path, found := strings.Cut(route.pattern, " ")
		if !found || (method != http.MethodGet && method != http.MethodPost) {
			t.Errorf("route %q accepts other methods than GET or POST", route.pattern)
		}
		paths[strings.TrimSuffix(path, "{$}")] = true
		if method == http.MethodPost && path != "/login" && path != "/logout" {
			t.Errorf("route %q accepts POST", route.pattern)
		}
	}
	for path := range paths {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodTrace} {
			if method == http.MethodPost && (path == "/login" || path == "/logout") {
				continue
			}
			if answer := b.send(b.request(method, path, nil)); answer.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: status %d", method, path, answer.Code)
			}
		}
	}
	if len(paths) < 3 {
		t.Fatalf("only %d paths were tested", len(paths))
	}
}

func TestSlowForms(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("HTTP/2=%v", http2), func(t *testing.T) {
			f := newFixture(t)
			const readTime = 250 * time.Millisecond
			site := httptest.NewUnstartedServer(f.handler)
			site.EnableHTTP2 = http2
			site.Config = NewServer(f.handler, nil, slog.New(slog.DiscardHandler))
			site.Config.ReadTimeout = readTime
			site.StartTLS()
			defer site.Close()
			post := func(body io.Reader) *http.Response {
				t.Helper()
				request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, site.URL+"/login", body)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				request.AddCookie(&http.Cookie{Name: loginCookie, Value: "token"})
				response, err := site.Client().Do(request)
				if err != nil {
					t.Fatal(err)
				}
				_ = response.Body.Close()
				if (response.ProtoMajor == 2) != http2 {
					t.Fatalf("protocol %s", response.Proto)
				}
				return response
			}

			body, writer := io.Pipe()
			defer func() { _ = writer.Close() }()
			go func() { _, _ = io.WriteString(writer, "csrf=token&username=anna") }()
			if response := post(body); response.StatusCode != http.StatusBadRequest {
				t.Errorf("unfinished form: status %d", response.StatusCode)
			}

			// The time to read a form must not end the answer that follows it.
			f.answer(authcheck.OutcomeRefused, nil)
			f.handler.refusalTime = 3 * readTime
			if response := post(strings.NewReader("csrf=token&username=anna&password=x")); response.StatusCode != http.StatusUnauthorized {
				t.Errorf("slow answer: status %d", response.StatusCode)
			}
		})
	}
}

func TestServerTimeouts(t *testing.T) {
	server := NewServer(http.NotFoundHandler(), nil, slog.New(slog.DiscardHandler))
	// The slowest answer: the daemon's status, the queue, one check, one report.
	const authenticationTimeout = 30 * time.Second
	slowest := 10*time.Second + queueTime + authenticationTimeout + reportapi.HistoryTimeout
	if server.WriteTimeout <= slowest {
		t.Errorf("write timeout %v, want more than %v", server.WriteTimeout, slowest)
	}
	if server.ReadTimeout <= 0 || server.ReadTimeout > 10*time.Second || server.ReadHeaderTimeout <= 0 || server.ReadHeaderTimeout > 10*time.Second || server.IdleTimeout <= 0 || server.MaxHeaderBytes <= 0 {
		t.Errorf("unbounded server: %+v", server)
	}
	if !server.DisableGeneralOptionsHandler {
		t.Error("net/http answers OPTIONS * without the security headers")
	}
}

func TestNewHandlerNeedsEveryPart(t *testing.T) {
	complete := Options{
		API: reportapi.NewClient("/absent"), Auth: authcheck.NewClient("/absent"),
		Sessions: session.NewStore(time.Now), Throttle: session.NewThrottle(time.Now), Log: slog.New(slog.DiscardHandler),
	}
	for name, remove := range map[string]func(*Options){
		"API": func(o *Options) { o.API = nil }, "Auth": func(o *Options) { o.Auth = nil },
		"Sessions": func(o *Options) { o.Sessions = nil }, "Throttle": func(o *Options) { o.Throttle = nil },
		"Log": func(o *Options) { o.Log = nil }, "": func(*Options) {},
	} {
		options := complete
		remove(&options)
		if handler, err := NewHandler(options); (err != nil) != (name != "") || (handler == nil) != (name != "") {
			t.Errorf("without %q: handler = %v, error = %v", name, handler != nil, err)
		}
	}
}
