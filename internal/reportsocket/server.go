// Package reportsocket serves the daemon's read-only state to the separately
// packaged node report over a local Unix socket.
package reportsocket

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/internal/operationgate"
	"github.com/fdefilippo/resman/internal/readiness"
	"github.com/fdefilippo/resman/internal/reportapi"
)

const (
	maxConnections = 16
	// maxHistoryRequests leaves connections to the routes that sign-ins need, because
	// a history request can wait for the database.
	maxHistoryRequests = 8
	maxHeaderBytes     = 8 << 10
	// net/http reads this much beyond Server.MaxHeaderBytes.
	httpHeaderSlack = 4 << 10
	ioTimeout       = 10 * time.Second
	// historyAnswerTimeout ends a history request early enough to tell its client
	// why, before reportapi.HistoryTimeout cuts the connection on both sides.
	historyAnswerTimeout = reportapi.HistoryTimeout - 5*time.Second
	// requestPoll is how often Stop looks whether the last request ended.
	requestPoll = 5 * time.Millisecond
)

// Source supplies the observations that the socket serves. Implementations must
// only read: a report never advances decision state. They leave
// Status.PolicyGeneration empty, because the server owns the access policy.
type Source interface {
	Status(context.Context) (reportapi.Status, error)
	CurrentUsers(context.Context) ([]reportapi.CurrentUser, error)
	History
}

// History reads the metrics database. The server passes validated parameters. An
// error that matches neither reportapi.ErrHistoryDisabled nor ErrHistoryTooLarge
// is answered as ErrHistoryUnavailable; an expected one matches it already.
type History interface {
	Usage(context.Context, reportapi.Range) (reportapi.Usage, error)
	UserSeries(ctx context.Context, uids []int, metric reportapi.SeriesMetric, period reportapi.Range) (reportapi.UserSeries, error)
	HostCPU(context.Context, reportapi.Range) (reportapi.HostCPU, error)
	Decisions(ctx context.Context, period reportapi.Range, limit int) (reportapi.Decisions, error)
	Processes(context.Context, reportapi.ProcessQuery) (reportapi.Processes, error)
}

// Logger receives the failures that no caller of the server can see.
type Logger interface {
	Warn(string, ...interface{})
	Error(string, ...interface{})
}

// Options configures a Server.
type Options struct {
	SocketPath  string
	ServiceUser string                    // System user of the web service, resolved per connection.
	LookupUID   func(string) (int, error) // Defaults to the local system account check.
	Source      Source
	Logger      Logger
}

// Server owns the report socket. It listens only while the settings name at
// least one group.
type Server struct {
	options  Options
	peerUID  func(*net.UnixConn) (int, error)
	timeouts timeouts

	// These outlive an opened socket, whose last requests can overlap the next one.
	historySlots chan struct{}      // One element for each history request with a query.
	usageGate    operationgate.Gate // Held by the running usage query.
	excess       warningLimiter

	// lifecycle orders Apply and Stop across socket and filesystem I/O. It also
	// guards running and stopped.
	lifecycle operationgate.Gate
	running   *endpoint
	stopped   bool

	mu       sync.RWMutex // Guards the fields below; never held during I/O.
	state    readiness.Status
	policy   reportapi.AccessPolicy
	listener reportapi.Listener

	requests          atomic.Int64
	serviceUserFailed atomic.Bool
}

// timeouts bounds the I/O of a live request, the I/O of a history request and the
// time in which the latter must have its answer.
type timeouts struct {
	io, history, historyAnswer time.Duration
}

// endpoint is one opened socket and the HTTP server that owns it.
type endpoint struct {
	listener *peerListener
	http     *http.Server
	socket   os.FileInfo
	closing  atomic.Bool
	// endHistory cancels the history requests, which can outlast a shutdown.
	endHistory context.CancelFunc
	done       chan struct{} // Closed when the server stops accepting.
}

// New returns a disabled server. Apply opens the socket.
func New(options Options) *Server {
	if options.LookupUID == nil {
		options.LookupUID = systemUID
	}
	return &Server{
		options:  options,
		peerUID:  socketPeerUID,
		timeouts: timeouts{io: ioTimeout, history: reportapi.HistoryTimeout, historyAnswer: historyAnswerTimeout},
		state:    readiness.Disabled,

		historySlots: make(chan struct{}, maxHistoryRequests),
	}
}

// State reports whether the socket is disabled, active or degraded.
func (s *Server) State() readiness.Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state
}

func (s *Server) setState(state readiness.Status) {
	s.mu.Lock()
	s.state = state
	s.mu.Unlock()
}

// Apply publishes the settings, then opens the socket when they name a group
// and closes it when they do not. After an error a later Apply tries again.
func (s *Server) Apply(settings config.ReportConfig) error {
	leave := s.lifecycle.Enter()
	defer leave()
	if s.stopped {
		return errors.New("the report socket is stopped")
	}

	policy := reportapi.NewAccessPolicy(settings.AllowedGroups)
	s.mu.Lock()
	s.policy = policy
	s.listener = reportapi.Listener{Host: settings.BindHost, Port: settings.BindPort, CertFile: settings.CertFile, KeyFile: settings.KeyFile}
	s.mu.Unlock()

	enabled := len(policy.Groups) > 0
	if enabled && s.running != nil && !s.running.finished() {
		return nil
	}
	// Apply runs inside a configuration reload, which must not wait for readers:
	// clearing the groups disconnects them at once.
	immediately, cancel := context.WithCancel(context.Background())
	cancel()
	err := s.close(immediately)
	if err == nil && enabled {
		err = s.open()
	}
	switch {
	case err != nil:
		s.setState(readiness.Degraded)
	case !enabled:
		s.setState(readiness.Disabled)
	}
	return err
}

// Stop closes the socket for the rest of the process lifetime. It returns an
// error when a request is still running after ctx expires.
func (s *Server) Stop(ctx context.Context) error {
	leave, err := s.lifecycle.EnterContext(ctx)
	if err != nil {
		return fmt.Errorf("wait for the report socket: %w", err)
	}
	defer leave()
	s.stopped = true
	err = s.close(ctx)
	if count := s.waitForRequests(ctx); count > 0 {
		err = errors.Join(err, fmt.Errorf("%d report requests are still running", count))
	}
	if err != nil {
		s.setState(readiness.Degraded)
		return err
	}
	s.setState(readiness.Disabled)
	return nil
}

// waitForRequests waits until no request runs, on this socket or an earlier one,
// and returns how many still run when ctx expires. It looks at the counter first:
// close may have used up ctx while the last request ended.
func (s *Server) waitForRequests(ctx context.Context) int64 {
	ticker := time.NewTicker(requestPoll)
	defer ticker.Stop()
	for {
		count := s.requests.Load()
		if count == 0 {
			return 0
		}
		select {
		case <-ctx.Done():
			return count
		case <-ticker.C:
		}
	}
}

func (s *Server) open() error {
	listener, socket, err := listenPrivateSocket(s.options.SocketPath)
	if err != nil {
		return err
	}
	lifetime, endHistory := context.WithCancel(context.Background())
	opened := &endpoint{
		listener:   newPeerListener(listener, s),
		socket:     socket,
		endHistory: endHistory,
		done:       make(chan struct{}),
		http: &http.Server{
			Handler:           s.handler(lifetime),
			ReadHeaderTimeout: s.timeouts.io,
			ReadTimeout:       s.timeouts.io,
			WriteTimeout:      s.timeouts.io,
			IdleTimeout:       s.timeouts.io,
			MaxHeaderBytes:    maxHeaderBytes - httpHeaderSlack,
			ConnContext:       withPeerUID,
			ErrorLog:          log.New(httpErrorLog{s.options.Logger}, "", 0),
		},
	}
	s.running = opened
	s.setState(readiness.Active)
	go s.serve(opened)
	return nil
}

func (s *Server) serve(opened *endpoint) {
	defer close(opened.done)
	err := opened.http.Serve(opened.listener)
	if opened.closing.Load() {
		return
	}
	s.setState(readiness.Degraded)
	s.options.Logger.Error("Report socket stopped unexpectedly; it reopens at the next configuration reload",
		"path", s.options.SocketPath, "error", err)
}

func (e *endpoint) finished() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

// close stops accepting, cancels the history requests, lets the others finish
// until ctx expires, then disconnects their clients. A handler still running after
// that only reads; Stop waits for it while its own ctx lasts, then reports it. The
// caller holds the lifecycle gate.
func (s *Server) close(ctx context.Context) error {
	closed := s.running
	if closed == nil {
		return nil
	}
	s.running = nil
	closed.closing.Store(true)
	closed.endHistory()

	var errs []error
	if err := closed.http.Shutdown(ctx); err != nil {
		if err := closed.http.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, fmt.Errorf("disconnect report clients: %w", err))
		}
	}
	<-closed.done
	if err := removeOwnSocket(s.options.SocketPath, closed.socket); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// httpErrorLog forwards net/http diagnostics, including handler panics.
type httpErrorLog struct{ logger Logger }

func (l httpErrorLog) Write(message []byte) (int, error) {
	l.logger.Warn("Report socket HTTP server", "message", strings.TrimSpace(string(message)))
	return len(message), nil
}
