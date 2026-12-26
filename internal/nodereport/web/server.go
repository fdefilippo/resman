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
	"html/template"
	stdlog "log"
	"log/slog"
	"net/http"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

const (
	// headerTimeout and idleTimeout are short because the program accepts few
	// connections: one that is not in use must soon leave its place to the next.
	// headerTimeout bounds the TLS handshake too. A browser that finds its connection
	// closed, as after a pause on a page, opens another.
	headerTimeout = 5 * time.Second
	idleTimeout   = 5 * time.Second
	// readTimeout bounds the arrival of a request with its body. It does not end the
	// answer that follows.
	readTimeout = 10 * time.Second
	// answerTimeout bounds one request from its headers to the end of its answer.
	// The slowest one waits for the daemon's status (10 s), for a turn to check the
	// account (queueTime), for that check (30 s) and for all the history of its page
	// (reportapi.HistoryTimeout).
	answerTimeout  = 2 * time.Minute
	maxHeaderBytes = 16 << 10
	// maxStreams bounds the requests that one connection has in progress. Each can hold a
	// socket to the daemon or to an access check, so all 16 connections together stay below
	// LimitNOFILE of the unit. A page with its assets needs fewer than ten.
	maxStreams = 24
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
	assets    *assets
	templates map[string]*template.Template // By file name of the page.
	status    *statusCache

	// Each slot is one check in progress.
	signInSlots  chan struct{}
	recheckSlots chan struct{}
	queueTime    time.Duration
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
	files, err := embeddedAssets()
	if err != nil {
		return nil, err
	}
	templates, err := parseTemplates(templateFiles, files.url)
	if err != nil {
		return nil, err
	}
	s := &server{
		Options:      options,
		now:          now,
		mux:          http.NewServeMux(),
		assets:       files,
		templates:    templates,
		status:       &statusCache{api: options.API, log: options.Log, now: now},
		signInSlots:  make(chan struct{}, signInSlots),
		recheckSlots: make(chan struct{}, recheckSlots),
		queueTime:    queueTime,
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

// routes lists the whole site. Every page goes through signedIn, and only the assets
// and the sign-in page do without a session; signing in and out are the only routes
// that accept POST.
func (s *server) routes() []route {
	return []route{
		{"GET /login", s.loginPage},
		{"POST /login", s.signIn},
		{"POST /logout", s.signOut},
		{"GET /assets/{checksum}/{name}", s.assets.serve},
		{"GET /{$}", s.signedIn(s.overview)},
		{"GET /overview/live", s.signedIn(s.overviewLive)},
		{"GET /overview/history", s.signedIn(s.overviewHistory)},
		{"GET /users", s.signedIn(s.users)},
		{"GET /users.csv", s.signedIn(s.usersCSV)},
		{"GET /users/{uid}", s.signedIn(s.user)}, // And /users/{uid}.csv.
		{"GET /decisions", s.signedIn(s.decisions)},
		{"GET /decisions.csv", s.signedIn(s.decisionsCSV)},
		{"GET /processes", s.signedIn(s.processes)},
		{"GET /processes.csv", s.signedIn(s.processesCSV)},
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
		ReadTimeout:       readTimeout,
		WriteTimeout:      answerTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		HTTP2:             &http.HTTP2Config{MaxConcurrentStreams: maxStreams},
		ErrorLog:          stdlog.New(&serverErrors{log: log, now: time.Now}, "", 0),
		// Otherwise net/http answers "OPTIONS *" itself, without our headers.
		DisableGeneralOptionsHandler: true,
	}
}

// render writes a template of a page's set: "layout" for the whole page, or the name of
// a part of it. It renders to memory first, so a failure is a clean error.
func (s *server) render(w http.ResponseWriter, code int, page, name string, data any) {
	var content bytes.Buffer
	if err := s.templates[page].ExecuteTemplate(&content, name, data); err != nil {
		s.internalError(w, "Render a page", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(content.Bytes()) // It fails only when the browser has left.
}

func (s *server) internalError(w http.ResponseWriter, action string, err error) {
	s.Log.Error("Report request failed", "action", action, "error", err)
	http.Error(w, "Internal error. The log of resman-report has the reason.", http.StatusInternalServerError)
}
