// Package web is the HTTPS side of the node report. It runs without privileges:
// it reads the host only through the daemon's report socket and checks accounts
// only through the authentication service.
package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

const (
	headerTimeout = 10 * time.Second
	// answerTimeout bounds one request from its headers to the end of its answer.
	// The slowest one waits for the daemon's status (10 s), for a turn to check the
	// account (queueTime), for that check (30 s) and for the history of its page
	// (reportapi.HistoryTimeout).
	answerTimeout  = 2 * time.Minute
	idleTimeout    = time.Minute
	maxHeaderBytes = 16 << 10
)

// API reads the daemon. *reportapi.Client implements it.
type API interface {
	AccessPolicy(context.Context) (reportapi.AccessPolicy, error)
	Listener(context.Context) (reportapi.Listener, error)
	Status(context.Context) (reportapi.Status, error)
	CurrentUsers(context.Context) ([]reportapi.CurrentUser, error)
	Usage(ctx context.Context, start, end time.Time) (reportapi.Usage, error)
	UserSeries(ctx context.Context, uids []int, metric reportapi.SeriesMetric, start, end time.Time) (reportapi.UserSeries, error)
	HostCPU(ctx context.Context, start, end time.Time) (reportapi.HostCPU, error)
	Decisions(ctx context.Context, start, end time.Time, limit int) (reportapi.Decisions, error)
	Processes(context.Context, reportapi.ProcessQuery) (reportapi.Processes, error)
}

// Authenticator checks accounts. *authcheck.Client implements it. Check must
// return on its own: the handler does not end a check that has begun.
type Authenticator interface {
	Check(context.Context, authcheck.Request) (authcheck.Response, error)
}

var (
	_ API           = (*reportapi.Client)(nil)
	_ Authenticator = (*authcheck.Client)(nil)
)

// Options holds the parts of a handler. All are required.
type Options struct {
	API      API
	Auth     Authenticator
	Sessions *session.Store
	Throttle *session.Throttle
	Log      *slog.Logger
}

//go:embed templates/*.html
var templateFiles embed.FS

// server answers every request of the report.
type server struct {
	Options
	now       func() time.Time
	mux       *http.ServeMux
	templates *template.Template
	status    *statusCache

	// Each slot is one check in progress.
	signInSlots  chan struct{}
	recheckSlots chan struct{}
	queueTime    time.Duration
	formTime     time.Duration
	refusalTime  time.Duration
	rechecks     flights[string, struct{}] // By session identifier.
}

// NewHandler returns the handler of the whole site.
func NewHandler(options Options) (http.Handler, error) {
	handler, err := newServer(options, time.Now)
	if err != nil {
		return nil, err
	}
	return handler, nil
}

func newServer(options Options, now func() time.Time) (*server, error) {
	if options.API == nil || options.Auth == nil || options.Sessions == nil || options.Throttle == nil || options.Log == nil {
		return nil, errors.New("the report handler needs an API, an authenticator, sessions, a throttle and a log")
	}
	templates, err := template.ParseFS(templateFiles, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse the report templates: %w", err)
	}
	s := &server{
		Options:      options,
		now:          now,
		mux:          http.NewServeMux(),
		templates:    templates,
		status:       &statusCache{api: options.API, log: options.Log, now: now},
		signInSlots:  make(chan struct{}, signInSlots),
		recheckSlots: make(chan struct{}, recheckSlots),
		queueTime:    queueTime,
		formTime:     formTime,
		refusalTime:  refusalTime,
	}
	for _, route := range s.routes() {
		s.mux.HandleFunc(route.pattern, route.handler)
	}
	return s, nil
}

type route struct {
	pattern string
	handler http.HandlerFunc
}

// routes lists the whole site. Every page goes through signedIn; signing in and
// out are the only routes that accept POST.
func (s *server) routes() []route {
	return []route{
		{"GET /login", s.loginPage},
		{"POST /login", s.signIn},
		{"POST /logout", s.signOut},
		{"GET /{$}", s.signedIn(s.home)},
	}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	s.mux.ServeHTTP(w, r)
}

// NewServer returns the HTTPS server for a handler, ready for ServeTLS.
func NewServer(handler http.Handler, tlsConfig *tls.Config, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           handler,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: headerTimeout,
		ReadTimeout:       answerTimeout, // A form has less time: see formTime.
		WriteTimeout:      answerTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		// Otherwise net/http answers "OPTIONS *" itself, without our headers.
		DisableGeneralOptionsHandler: true,
	}
}

type homeView struct {
	Reachable           bool
	Host, Account, CSRF string
}

// home is a placeholder for the overview page.
func (s *server) home(w http.ResponseWriter, r *http.Request, current session.Session) {
	latest := s.status.get(r.Context())
	s.render(w, http.StatusOK, "home.html", homeView{
		Reachable: latest.err == nil, Host: latest.status.Host, Account: current.Username, CSRF: current.CSRF,
	})
}

// render writes a page. It renders to memory first, so a failure is a clean error.
func (s *server) render(w http.ResponseWriter, code int, name string, data any) {
	var page bytes.Buffer
	if err := s.templates.ExecuteTemplate(&page, name, data); err != nil {
		s.internalError(w, "Render a page", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(page.Bytes()) // It fails only when the browser has left.
}

func (s *server) internalError(w http.ResponseWriter, action string, err error) {
	s.Log.Error("Report request failed", "action", action, "error", err)
	http.Error(w, "Internal error. The log of resman-report has the reason.", http.StatusInternalServerError)
}
