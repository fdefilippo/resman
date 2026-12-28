package reportsocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/internal/readiness"
	"github.com/fdefilippo/resman/internal/reportapi"
)

const (
	testServiceUser = "resman"
	testServiceUID  = 991
	testOtherUID    = 1000
)

type stubSource struct {
	stubHistory
	status reportapi.Status
	users  []reportapi.CurrentUser
	err    error
	block  chan struct{} // When set, Status announces itself and waits for it.
	begun  chan struct{}
}

func (s *stubSource) Status(context.Context) (reportapi.Status, error) {
	if s.block != nil {
		s.begun <- struct{}{}
		<-s.block
	}
	return s.status, s.err
}

func (s *stubSource) CurrentUsers(context.Context) ([]reportapi.CurrentUser, error) {
	return s.users, s.err
}

type recordingLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *recordingLogger) record(level, message string, fields []interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, level+" "+message+" "+fmt.Sprint(fields...))
}
func (l *recordingLogger) Warn(message string, fields ...interface{}) {
	l.record("WARN", message, fields)
}
func (l *recordingLogger) Error(message string, fields ...interface{}) {
	l.record("ERROR", message, fields)
}
func (l *recordingLogger) count(fragment string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for _, line := range l.lines {
		if strings.Contains(line, fragment) {
			total++
		}
	}
	return total
}

// socketPath returns a path whose directory does not exist yet. Test names can
// exceed the socket address limit, so t.TempDir is not used.
func socketPath(t *testing.T) string {
	t.Helper()
	base, err := os.MkdirTemp("", "rsock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	return filepath.Join(base, "run", "daemon.sock")
}

// newTestServer returns a server that sees every peer as uid.
func newTestServer(t *testing.T, path string, uid int, source Source) (*Server, *recordingLogger) {
	t.Helper()
	logger := &recordingLogger{}
	server := New(Options{SocketPath: path, ServiceUser: testServiceUser, Source: source, Logger: logger})
	server.peerUID = func(*net.UnixConn) (int, error) { return uid, nil }
	server.options.LookupUID = func(name string) (int, error) {
		if name != testServiceUser {
			return 0, fmt.Errorf("unexpected user %q", name)
		}
		return testServiceUID, nil
	}
	t.Cleanup(func() {
		if err := server.Stop(context.Background()); err != nil {
			t.Errorf("Stop() error = %v", err)
		}
	})
	return server, logger
}

func reportSettings(groups ...string) config.ReportConfig {
	return config.ReportConfig{AllowedGroups: groups, BindHost: "127.0.0.1", BindPort: 1975, CertFile: "/c", KeyFile: "/k"}
}

func mustApply(t *testing.T, server *Server, settings config.ReportConfig) {
	t.Helper()
	if err := server.Apply(settings); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
}

// request performs one HTTP request on its own connection.
func request(t *testing.T, path, method, route string, header http.Header) (*http.Response, []byte, error) {
	t.Helper()
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", path)
	}}
	req, err := http.NewRequestWithContext(t.Context(), method, "http://resman"+route, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	response, err := transport.RoundTrip(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	return response, body, err
}

const testPeriod = "start=2026-12-01T00:00:00Z&end=2026-12-02T00:00:00Z"

var allRoutes = []string{
	reportapi.PathAccessPolicy, reportapi.PathListener, reportapi.PathStatus, reportapi.PathCurrentUsers,
	reportapi.PathUsage + "?" + testPeriod,
	reportapi.PathSeries + "?uid=1000&metric=process_count&" + testPeriod,
	reportapi.PathHostCPU + "?" + testPeriod,
	reportapi.PathDecisions + "?limit=10&" + testPeriod,
	reportapi.PathProcesses + "?limit=10",
}

func TestServerPeerAuthorization(t *testing.T) {
	missing := func(string) (int, error) { return 0, errors.New("no such user") }
	tests := []struct {
		name       string
		uid        int
		lookup     func(string) (int, error)
		wantPolicy int // Expected status of /v1/access-policy; 0 means a silent close.
		wantOther  int
	}{
		{name: "root", uid: 0, wantPolicy: 200, wantOther: 200},
		{name: "service", uid: testServiceUID, wantPolicy: 403, wantOther: 200},
		{name: "other", uid: testOtherUID},
		{name: "root without a service user", uid: 0, lookup: missing, wantPolicy: 200, wantOther: 200},
		{name: "service UID without a service user", uid: testServiceUID, lookup: missing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := socketPath(t)
			server, _ := newTestServer(t, path, tt.uid, &stubSource{})
			if tt.lookup != nil {
				server.options.LookupUID = tt.lookup
			}
			mustApply(t, server, reportSettings("wheel"))
			for _, route := range allRoutes {
				want := tt.wantOther
				if route == reportapi.PathAccessPolicy {
					want = tt.wantPolicy
				}
				if want == 0 {
					assertSilentClose(t, path, route)
					continue
				}
				response, body, err := request(t, path, http.MethodGet, route, nil)
				if err != nil || response.StatusCode != want {
					t.Fatalf("GET %s = %+v, %v; want status %d", route, response, err, want)
				}
				if got := response.Header.Get(reportapi.ProtocolHeader); got != "1" {
					t.Errorf("GET %s protocol header = %q", route, got)
				}
				if want == http.StatusForbidden && strings.Contains(string(body), "wheel") {
					t.Errorf("GET %s disclosed the groups: %s", route, body)
				}
			}
		})
	}
}

func assertSilentClose(t *testing.T, path, route string) {
	t.Helper()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// The peer may already be closed, so only the read result matters.
	_, _ = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: resman\r\n\r\n", route)
	answer, err := io.ReadAll(conn)
	if len(answer) != 0 || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("unauthorized peer read %q, %v; want an immediate close without a byte", answer, err)
	}
}

func TestServerWarnsOncePerServiceUserOutage(t *testing.T) {
	path := socketPath(t)
	server, logger := newTestServer(t, path, testOtherUID, &stubSource{})
	server.options.LookupUID = func(string) (int, error) { return 0, errors.New("no such user") }
	mustApply(t, server, reportSettings("wheel"))
	for range 3 {
		assertSilentClose(t, path, reportapi.PathStatus)
	}
	if got := logger.count("no such user"); got != 1 {
		t.Fatalf("warnings = %d, want 1: a local user must not be able to fill the log", got)
	}
}

func TestServerReadsKernelPeerCredentials(t *testing.T) {
	uid := os.Getuid()
	for _, admitted := range []bool{true, false} {
		if !admitted && uid == 0 {
			continue // UID 0 is always admitted.
		}
		t.Run(fmt.Sprintf("admitted=%v", admitted), func(t *testing.T) {
			path := socketPath(t)
			server, _ := newTestServer(t, path, -1, &stubSource{status: reportapi.Status{Host: "host01"}})
			server.peerUID = socketPeerUID
			server.options.LookupUID = func(string) (int, error) {
				if admitted {
					return uid, nil
				}
				return uid + 1, nil
			}
			mustApply(t, server, reportSettings("wheel"))
			if !admitted {
				assertSilentClose(t, path, reportapi.PathStatus)
				return
			}
			if status, err := reportapi.NewClient(path).Status(t.Context()); err != nil || status.Host != "host01" {
				t.Fatalf("Status() = %+v, %v", status, err)
			}
		})
	}
}

func TestSystemUID(t *testing.T) {
	for _, tt := range []struct {
		name, entry string
		want        int
	}{
		{"local service", "resman:x:997:997:service:/:/usr/sbin/nologin", 997},
		{"regular user", "resman:x:1000:1000::/:/sbin/nologin", 0},
		{"privileged", "resman:x:0:1::/:/sbin/nologin", 0},
		{"interactive", "resman:x:997:997::/:/bin/bash", 0},
		{"old service", "resman-report:x:998:998::/:/sbin/nologin", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			uid, err := localServiceUID("resman", tt.entry+"\n")
			if uid != tt.want || (err != nil) != (tt.want == 0) {
				t.Fatalf("got %d, %v", uid, err)
			}
		})
	}
	if _, err := systemUID("no-such-user-here"); err == nil {
		t.Fatal("systemUID() resolved an unknown user")
	}
}

func TestServerLifecycle(t *testing.T) {
	path := socketPath(t)
	server, _ := newTestServer(t, path, 0, &stubSource{})
	client := reportapi.NewClient(path)

	mustApply(t, server, reportSettings())
	if _, err := os.Lstat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a disabled report created %s: %v", filepath.Dir(path), err)
	}
	if got := server.State(); got != readiness.Disabled {
		t.Fatalf("State() = %s, want disabled", got)
	}

	mustApply(t, server, reportSettings("wheel"))
	assertMode(t, filepath.Dir(path), os.ModeDir|0755)
	assertMode(t, path, os.ModeSocket|0666)
	if got := server.State(); got != readiness.Active {
		t.Fatalf("State() = %s, want active", got)
	}
	first, err := client.AccessPolicy(t.Context())
	if err != nil || !slices.Equal(first.Groups, []string{"wheel"}) {
		t.Fatalf("AccessPolicy() = %+v, %v", first, err)
	}
	if listener, err := client.Listener(t.Context()); err != nil || listener != (reportapi.Listener{Host: "127.0.0.1", Port: 1975, CertFile: "/c", KeyFile: "/k"}) {
		t.Fatalf("Listener() = %+v, %v", listener, err)
	}

	before := inode(t, path)
	mustApply(t, server, reportSettings("staff", "wheel"))
	if !os.SameFile(before, inode(t, path)) {
		t.Fatal("changing the groups replaced the socket")
	}
	second, err := client.AccessPolicy(t.Context())
	if err != nil || !slices.Equal(second.Groups, []string{"staff", "wheel"}) || second.Generation == first.Generation {
		t.Fatalf("AccessPolicy() after a change = %+v, %v", second, err)
	}
	if status, err := client.Status(t.Context()); err != nil || status.PolicyGeneration != second.Generation {
		t.Fatalf("Status() = %+v, %v; want generation %s", status, err, second.Generation)
	}

	mustApply(t, server, reportSettings())
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clearing the groups left the socket: %v", err)
	}
	if _, err := client.Status(t.Context()); !errors.Is(err, reportapi.ErrUnreachable) {
		t.Fatalf("Status() after clearing error = %v", err)
	}
	if got := server.State(); got != readiness.Disabled {
		t.Fatalf("State() = %s, want disabled", got)
	}

	mustApply(t, server, reportSettings("wheel"))
	if err := server.Stop(t.Context()); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Stop() left the socket: %v", err)
	}
	if err := server.Apply(reportSettings("wheel")); err == nil {
		t.Fatal("Apply() reopened a stopped server")
	}
}

func inode(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if got := inode(t, path).Mode(); got != want {
		t.Fatalf("%s mode = %v, want %v", path, got, want)
	}
}

func TestServerOpensOnlySafePaths(t *testing.T) {
	listen := func(t *testing.T, path string) *net.UnixListener {
		t.Helper()
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		listener.SetUnlinkOnClose(false)
		return listener
	}
	tests := []struct {
		name    string
		prepare func(t *testing.T, directory, path string)
		wantErr string // Empty: the socket opens.
	}{
		{name: "stale socket is replaced", prepare: func(t *testing.T, _, path string) {
			if err := listen(t, path).Close(); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "live socket", wantErr: "another process", prepare: func(t *testing.T, _, path string) {
			listener := listen(t, path)
			t.Cleanup(func() { _ = listener.Close() })
		}},
		{name: "regular file", wantErr: "not a socket", prepare: func(t *testing.T, _, path string) {
			if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "symlink", wantErr: "not a socket", prepare: func(t *testing.T, directory, path string) {
			if err := os.Symlink(filepath.Join(directory, "target"), path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "group-writable directory", wantErr: "mode 0755", prepare: func(t *testing.T, directory, _ string) {
			if err := os.Chmod(directory, 0775); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "symlinked directory", wantErr: "not a directory", prepare: func(t *testing.T, directory, _ string) {
			real := directory + "-real"
			if err := errors.Join(os.Rename(directory, real), os.Symlink(real, directory)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "replaceable ancestor", wantErr: "untrusted", prepare: func(t *testing.T, directory, _ string) {
			if err := os.Chmod(filepath.Dir(directory), 0777); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := socketPath(t)
			directory := filepath.Dir(path)
			if err := errors.Join(os.Mkdir(directory, 0755), os.Chmod(directory, 0755)); err != nil {
				t.Fatal(err)
			}
			tt.prepare(t, directory, path)
			before, beforeErr := os.Lstat(path)

			server, _ := newTestServer(t, path, 0, &stubSource{})
			err := server.Apply(reportSettings("wheel"))
			if tt.wantErr == "" {
				if err != nil || server.State() != readiness.Active {
					t.Fatalf("Apply() error = %v, state = %s", err, server.State())
				}
				if _, err := reportapi.NewClient(path).Status(t.Context()); err != nil {
					t.Fatalf("Status() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Apply() error = %v, want %q", err, tt.wantErr)
			}
			if got := server.State(); got != readiness.Degraded {
				t.Fatalf("State() = %s, want degraded", got)
			}
			after, afterErr := os.Lstat(path)
			if (beforeErr == nil) != (afterErr == nil) || (beforeErr == nil && !os.SameFile(before, after)) {
				t.Fatalf("the refused path changed: %v, %v", after, afterErr)
			}
		})
	}
}

func TestServerRecoversAfterFailedOpen(t *testing.T) {
	path := socketPath(t)
	if err := errors.Join(os.Mkdir(filepath.Dir(path), 0755), os.WriteFile(path, nil, 0600)); err != nil {
		t.Fatal(err)
	}
	server, _ := newTestServer(t, path, 0, &stubSource{})
	if err := server.Apply(reportSettings("wheel")); err == nil {
		t.Fatal("Apply() accepted a regular file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	mustApply(t, server, reportSettings("wheel"))
	if got := server.State(); got != readiness.Active {
		t.Fatalf("State() = %s, want active", got)
	}
}

func TestServerReportsAnUnexpectedListenerFailure(t *testing.T) {
	path := socketPath(t)
	server, logger := newTestServer(t, path, 0, &stubSource{})
	mustApply(t, server, reportSettings("wheel"))
	failed := server.running
	if err := failed.listener.Close(); err != nil {
		t.Fatal(err)
	}
	<-failed.done
	if server.State() != readiness.Degraded || logger.count("ERROR") != 1 {
		t.Fatalf("state = %s, log = %q", server.State(), logger.lines)
	}
	mustApply(t, server, reportSettings("wheel"))
	if _, err := reportapi.NewClient(path).Status(t.Context()); err != nil {
		t.Fatalf("Status() after reopening error = %v", err)
	}
}

func TestServerRejectsMutation(t *testing.T) {
	path := socketPath(t)
	server, _ := newTestServer(t, path, 0, &stubSource{})
	mustApply(t, server, reportSettings("wheel"))
	for _, route := range allRoutes {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead} {
			response, _, err := request(t, path, method, route, nil)
			if err != nil || response.StatusCode != http.StatusMethodNotAllowed || response.Header.Get("Allow") != http.MethodGet {
				t.Errorf("%s %s = %+v, %v; want 405", method, route, response, err)
			}
		}
	}
}

func TestServerBoundsRequestsAndResponses(t *testing.T) {
	path := socketPath(t)
	source := &stubSource{users: []reportapi.CurrentUser{{Username: strings.Repeat("a", reportapi.MaxResponseBytes)}}}
	server, logger := newTestServer(t, path, 0, source)
	mustApply(t, server, reportSettings("wheel"))

	// The server stops reading, so the body may end with a connection reset.
	response, _, err := request(t, path, http.MethodGet, reportapi.PathStatus, http.Header{"X-Large": {strings.Repeat("a", 9<<10)}})
	if response == nil || response.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("9 KiB of headers = %+v, %v; want 431", response, err)
	}
	response, body, err := request(t, path, http.MethodGet, reportapi.PathCurrentUsers, nil)
	if err != nil || response.StatusCode != http.StatusInternalServerError || len(body) > 1024 {
		t.Errorf("oversized response = %+v, %v with %d bytes; want a short 500", response, err, len(body))
	}
	if logger.count("exceeds") != 1 {
		t.Errorf("log = %q, want the oversized response reported", logger.lines)
	}
	response, _, err = request(t, path, http.MethodGet, "/v1/unknown", nil)
	if err != nil || response.StatusCode != http.StatusNotFound {
		t.Errorf("unknown route = %+v, %v; want 404", response, err)
	}
}

func TestServerHidesSourceErrors(t *testing.T) {
	path := socketPath(t)
	server, logger := newTestServer(t, path, 0, &stubSource{err: errors.New("internal detail")})
	mustApply(t, server, reportSettings("wheel"))
	response, body, err := request(t, path, http.MethodGet, reportapi.PathStatus, nil)
	if err != nil || response.StatusCode != http.StatusInternalServerError || strings.Contains(string(body), "detail") {
		t.Fatalf("failed source = %+v %q, %v", response, body, err)
	}
	if logger.count("internal detail") != 1 {
		t.Fatalf("log = %q, want the cause", logger.lines)
	}
}

func TestServerBoundsConnections(t *testing.T) {
	path := socketPath(t)
	source := &stubSource{block: make(chan struct{}), begun: make(chan struct{}, maxConnections+1)}
	server, _ := newTestServer(t, path, 0, source)
	mustApply(t, server, reportSettings("wheel"))

	results := make(chan error, maxConnections+1)
	for range maxConnections + 1 {
		go func() {
			_, _, err := request(t, path, http.MethodGet, reportapi.PathStatus, nil)
			results <- err
		}()
	}
	for range maxConnections {
		<-source.begun
	}
	if got := len(server.running.listener.slots); got != maxConnections {
		t.Errorf("connections in use = %d, want %d", got, maxConnections)
	}
	select {
	case <-source.begun:
		t.Error("a connection above the bound was served")
	case <-time.After(50 * time.Millisecond):
	}
	close(source.block)
	for range maxConnections + 1 {
		if err := <-results; err != nil {
			t.Errorf("request error = %v; a waiting connection must be served later", err)
		}
	}
}

func TestStopReportsRequestsStillRunning(t *testing.T) {
	path := socketPath(t)
	source := &stubSource{block: make(chan struct{}), begun: make(chan struct{}, 1)}
	server, _ := newTestServer(t, path, 0, source)
	mustApply(t, server, reportSettings("wheel"))
	result := make(chan error, 1)
	go func() {
		_, err := reportapi.NewClient(path).Status(context.Background())
		result <- err
	}()
	<-source.begun
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := server.Stop(ctx); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("Stop() error = %v, want the running request reported", err)
	}
	close(source.block)
	if err := <-result; !errors.Is(err, reportapi.ErrUnreachable) {
		t.Fatalf("interrupted request error = %v", err)
	}
	for server.requests.Load() > 0 {
		runtime.Gosched()
	}
}

// A handler outlives the connection that Apply or Stop cuts. Stop must wait for
// one of an earlier socket too, and not report it while it still has time to end.
func TestStopWaitsForRequestsOfAnEarlierSocket(t *testing.T) {
	path := socketPath(t)
	source := &stubSource{block: make(chan struct{}), begun: make(chan struct{}, 1)}
	server, _ := newTestServer(t, path, 0, source)
	mustApply(t, server, reportSettings("wheel"))
	result := make(chan error, 1)
	go func() {
		_, err := reportapi.NewClient(path).Status(context.Background())
		result <- err
	}()
	<-source.begun
	mustApply(t, server, reportSettings())
	stopped := make(chan error, 1)
	go func() { stopped <- server.Stop(t.Context()) }()
	select {
	case err := <-stopped:
		t.Errorf("Stop() returned %v before the running request ended", err)
		close(source.block)
	case <-time.After(50 * time.Millisecond):
		close(source.block)
		if err := <-stopped; err != nil {
			t.Errorf("Stop() error = %v after the request ended", err)
		}
	}
	if err := <-result; !errors.Is(err, reportapi.ErrUnreachable) {
		t.Errorf("interrupted request error = %v", err)
	}
	for server.requests.Load() > 0 {
		runtime.Gosched()
	}
}

func TestDisablingDisconnectsRunningRequests(t *testing.T) {
	path := socketPath(t)
	source := &stubSource{block: make(chan struct{}), begun: make(chan struct{}, 1)}
	server, _ := newTestServer(t, path, 0, source)
	mustApply(t, server, reportSettings("wheel"))
	result := make(chan error, 1)
	go func() {
		_, err := reportapi.NewClient(path).Status(context.Background())
		result <- err
	}()
	<-source.begun
	mustApply(t, server, reportSettings())
	if got := server.State(); got != readiness.Disabled {
		t.Errorf("State() = %s, want disabled", got)
	}
	if err := <-result; !errors.Is(err, reportapi.ErrUnreachable) {
		t.Errorf("request running while the report was disabled: error = %v", err)
	}
	close(source.block)
	for server.requests.Load() > 0 {
		runtime.Gosched()
	}
}

func TestStopDoesNotWaitForSilentConnections(t *testing.T) {
	path := socketPath(t)
	server, _ := newTestServer(t, path, 0, &stubSource{})
	mustApply(t, server, reportSettings("wheel"))
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := server.Stop(ctx); err != nil {
		t.Fatalf("Stop() error = %v; a connection without a request is not unfinished work", err)
	}
}

func TestStatusPreservesUnknown(t *testing.T) {
	path := socketPath(t)
	server, _ := newTestServer(t, path, 0, &stubSource{users: []reportapi.CurrentUser{{UID: 1000}}})
	mustApply(t, server, reportSettings("wheel"))
	unknown := map[string][]string{
		reportapi.PathStatus:       {"host_cpu_percent", "host_cpu_sampled_at", "memory_used_mb", "memory_total_mb", "cpu_limits_since", "resource_limits_since"},
		reportapi.PathCurrentUsers: {"cpu_percent", "memory_bytes", "processes", "io_read_bytes", "io_write_bytes", "io_read_calls", "io_write_calls"},
	}
	for route, names := range unknown {
		_, body, err := request(t, path, http.MethodGet, route, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !json.Valid(body) {
			t.Fatalf("GET %s = %q", route, body)
		}
		for _, name := range names {
			if !strings.Contains(string(body), `"`+name+`":null`) {
				t.Errorf("GET %s does not encode %s as null: %s", route, name, body)
			}
		}
	}
}

func TestNoCurrentUsersIsAnEmptyList(t *testing.T) {
	path := socketPath(t)
	server, _ := newTestServer(t, path, 0, &stubSource{})
	mustApply(t, server, reportSettings("wheel"))
	if _, body, err := request(t, path, http.MethodGet, reportapi.PathCurrentUsers, nil); err != nil || string(body) != "[]" {
		t.Fatalf("no users = %q, %v; want []", body, err)
	}
}
