package reportsocket

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fdefilippo/resman/internal/readiness"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// stubHistory answers with fixed values. A set query function replaces the
// answer of Usage, and a set wait function delays HostCPU.
type stubHistory struct {
	wait       func(context.Context) error
	query      func(context.Context, reportapi.Range) (reportapi.Usage, error)
	usage      reportapi.Usage
	series     reportapi.UserSeries
	hostCPU    reportapi.HostCPU
	decisions  reportapi.Decisions
	processes  reportapi.Processes
	historyErr error
	called     []any // The arguments of the last query, except its context.
}

func (s *stubHistory) Usage(ctx context.Context, period reportapi.Range) (reportapi.Usage, error) {
	if s.query != nil {
		return s.query(ctx, period)
	}
	s.called = []any{period}
	return s.usage, s.historyErr
}

func (s *stubHistory) UserSeries(_ context.Context, uids []int, metric reportapi.SeriesMetric, period reportapi.Range) (reportapi.UserSeries, error) {
	s.called = []any{uids, metric, period}
	return s.series, s.historyErr
}

func (s *stubHistory) HostCPU(ctx context.Context, period reportapi.Range) (reportapi.HostCPU, error) {
	if s.wait != nil {
		return s.hostCPU, s.wait(ctx)
	}
	s.called = []any{period}
	return s.hostCPU, s.historyErr
}

func (s *stubHistory) Decisions(_ context.Context, period reportapi.Range, limit int) (reportapi.Decisions, error) {
	s.called = []any{period, limit}
	return s.decisions, s.historyErr
}

func (s *stubHistory) Processes(_ context.Context, query reportapi.ProcessQuery) (reportapi.Processes, error) {
	s.called = []any{query}
	return s.processes, s.historyErr
}

func pointer[T any](value T) *T { return &value }

func TestHistoryRoundTrip(t *testing.T) {
	// The request ends "now", in another zone and inside a minute.
	start := time.Date(2026, 12, 1, 1, 0, 59, 999, time.FixedZone("", 3600))
	end := start.Add(24 * time.Hour)
	rounded := reportapi.Range{Start: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}
	exact := reportapi.Range{Start: start.UTC(), End: end.UTC()}
	at := rounded.Start.Add(time.Hour)

	known := reportapi.Aggregate{Samples: 3, Known: 2, Sum: pointer(0.5), Min: pointer(0.0), Max: pointer(0.5)}
	unknown := reportapi.Aggregate{Samples: 3}
	series := reportapi.Series{Bucket: 5 * time.Minute, Points: []reportapi.Point{{Start: at, Value: known}, {Start: at.Add(time.Hour), Value: unknown}}}
	usage := reportapi.Usage{Range: rounded, TotalUsers: 1001, Truncated: true, Users: []reportapi.UserUsage{
		{UID: 1000, Username: "anna", FirstSample: at, LastSample: at, CPUPercent: known, MemoryBytes: unknown, Processes: known, CPULimited: known, RAMLimited: unknown, IOLimited: unknown}}}
	users := reportapi.UserSeries{Range: rounded, Users: map[int]reportapi.Series{1000: series, 4294967294: {Bucket: series.Bucket, Points: []reportapi.Point{}}}}
	host := reportapi.HostCPU{Range: rounded, Series: series}
	decisions := reportapi.Decisions{Range: exact, LimitReached: true, Decisions: []reportapi.Decision{
		{SessionID: "s", CycleID: 1, StartedAt: at, FinishedAt: at, DurationMs: 3, Outcome: "success", Decision: "ACTIVATE", Reason: "r", RequestedIntent: "activate", AppliedAction: "none", BlockReason: "b",
			HostCPUPercent: pointer(0.0), EligibleCPUPercent: pointer(250.0), ObservedUsers: pointer(0)},
		{SessionID: "s", CycleID: 2, StartedAt: at, FinishedAt: at, Outcome: "failed", FailedStage: "collect"}}}
	processes := reportapi.Processes{Processes: []reportapi.Process{
		{BootID: "b", PID: 7, StartTicks: "9", UID: 1000, Executable: pointer("make"), RuntimeSeconds: pointer(9.5), FirstObservedAt: at, ActivitySince: at, LastSeenAt: at,
			Samples: 2, GapCount: 1, AverageCPUPercent: pointer(0.0), MemorySource: "pss", MemoryBytes: pointer(uint64(4096)), AverageMemoryBytes: pointer(1.5)},
		{BootID: "b", PID: 8, StartTicks: "9", MemorySource: "unknown", FirstObservedAt: at, ActivitySince: at, LastSeenAt: at}}}

	path := socketPath(t)
	source := &stubSource{stubHistory: stubHistory{usage: usage, series: users, hostCPU: host, decisions: decisions, processes: processes}}
	server, _ := newTestServer(t, path, testServiceUID, source)
	mustApply(t, server, reportSettings("wheel"))
	client := reportapi.NewClient(path)
	query := reportapi.ProcessQuery{UID: pointer(0), MinRuntime: 90 * time.Second, Limit: 1000}
	tests := []struct {
		name      string
		call      func() (any, error)
		want      any
		arguments []any
	}{
		{"usage", func() (any, error) { return client.Usage(t.Context(), start, end) }, usage, []any{rounded}},
		{"series", func() (any, error) {
			return client.UserSeries(t.Context(), []int{1000, 4294967294}, reportapi.MetricProcesses, start, end)
		}, users, []any{[]int{1000, 4294967294}, reportapi.MetricProcesses, rounded}},
		{"host CPU", func() (any, error) { return client.HostCPU(t.Context(), start, end) }, host, []any{rounded}},
		{"decisions", func() (any, error) { return client.Decisions(t.Context(), start, end, 2) }, decisions, []any{exact, 2}},
		{"processes", func() (any, error) { return client.Processes(t.Context(), query) }, processes, []any{query}},
		{"all processes", func() (any, error) { return client.Processes(t.Context(), reportapi.ProcessQuery{Limit: 1}) }, processes, []any{reportapi.ProcessQuery{Limit: 1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.call()
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("answer = %+v, %v; want %+v", got, err, tt.want)
			}
			if !reflect.DeepEqual(source.called, tt.arguments) {
				t.Errorf("query = %+v, want %+v", source.called, tt.arguments)
			}
		})
	}

	// Unknown values are null on the wire, not absent and not zero.
	for route, fragments := range map[string][]string{
		allRoutes[4]: {`"memory_bytes":{"samples":3,"known":0,"sum":null,"min":null,"max":null}`},
		allRoutes[7]: {`"host_cpu_percent":null`, `"eligible_cpu_percent":null`, `"observed_users":null`},
		allRoutes[8]: {`"executable":null`, `"runtime_seconds":null`, `"average_cpu_percent":null`, `"memory_bytes":null`, `"average_memory_bytes":null`},
	} {
		_, body, err := request(t, path, http.MethodGet, route, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range fragments {
			if !strings.Contains(string(body), fragment) {
				t.Errorf("GET %s lacks %s: %s", route, fragment, body)
			}
		}
	}
}

func TestHistoryErrors(t *testing.T) {
	secret := errors.New("SELECT uid FROM user_metrics: disk I/O error")
	huge := reportapi.Usage{Users: []reportapi.UserUsage{{Username: strings.Repeat("a", reportapi.MaxResponseBytes)}}}
	tests := []struct {
		name   string
		source stubHistory
		status int
		want   error
		logged string // Empty: nothing is logged.
		level  string
	}{
		{"disabled", stubHistory{historyErr: reportapi.ErrHistoryDisabled}, 409, reportapi.ErrHistoryDisabled, "", ""},
		{"query failure", stubHistory{historyErr: secret}, 503, reportapi.ErrHistoryUnavailable, "disk I/O error", "ERROR"},
		{"no free connection", stubHistory{historyErr: errors.Join(reportapi.ErrHistoryUnavailable, secret)}, 503, reportapi.ErrHistoryUnavailable, "disk I/O error", "WARN"},
		{"reader deadline", stubHistory{historyErr: errors.Join(reportapi.ErrHistoryTooLarge, secret)}, 504, reportapi.ErrHistoryTooLarge, "disk I/O error", "WARN"},
		{"oversized response", stubHistory{usage: huge}, 504, reportapi.ErrHistoryTooLarge, "exceeds", "WARN"},
		{"panic in the shared query", stubHistory{query: func(context.Context, reportapi.Range) (reportapi.Usage, error) { panic(secret) }}, 503, reportapi.ErrHistoryUnavailable, "panicked", "ERROR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := socketPath(t)
			server, logger := newTestServer(t, path, 0, &stubSource{stubHistory: tt.source})
			mustApply(t, server, reportSettings("wheel"))
			routes := allRoutes[4:]
			if tt.source.historyErr == nil {
				routes = routes[:1]
			}
			for _, route := range routes {
				response, body, err := request(t, path, http.MethodGet, route, nil)
				if err != nil || response.StatusCode != tt.status || strings.Contains(string(body), "SELECT") || len(body) > 200 {
					t.Errorf("GET %s = %+v %q, %v; want a short %d without the cause", route, response, body, err, tt.status)
				}
			}
			want := len(routes)
			if tt.logged == "" {
				want = 0
			}
			if len(logger.lines) != want || logger.count(tt.logged) != want || logger.count(tt.level+" ") != want {
				t.Errorf("log = %q, want %s %q for each of %d requests", logger.lines, tt.level, tt.logged, want)
			}
			end := time.Now()
			if _, err := reportapi.NewClient(path).Usage(t.Context(), end.Add(-time.Hour), end); !errors.Is(err, tt.want) {
				t.Errorf("Usage() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestHistoryRefusesInvalidParameters(t *testing.T) {
	const day = "start=2026-12-01T00:00:00Z&end=2026-12-02T00:00:00Z"
	usage, series, decisions, processes := reportapi.PathUsage, reportapi.PathSeries+"?metric=process_count&"+day, reportapi.PathDecisions+"?"+day, reportapi.PathProcesses
	tests := []struct {
		name, route string
		status      int
	}{
		{"no range", usage, 400},
		{"no end", usage + "?start=2026-12-01T00:00:00Z", 400},
		{"empty start", usage + "?start=&end=2026-12-02T00:00:00Z", 400},
		{"date only", usage + "?start=2026-12-01&end=2026-12-02", 400},
		{"repeated start", usage + "?start=2026-12-01T00:00:00Z&" + day, 400},
		{"reversed", usage + "?start=2026-12-02T00:00:00Z&end=2026-12-01T00:00:00Z", 400},
		{"within one minute", usage + "?start=2026-12-01T00:00:01Z&end=2026-12-01T00:00:59Z", 400},
		{"366 days", usage + "?start=2025-12-01T00:00:30Z&end=2026-12-02T00:00:30Z", 200},
		{"366 days with a 25th hour", usage + "?start=2025-12-01T00:00:00Z&end=2026-12-02T01:00:00Z", 200},
		{"more than 366 days", usage + "?start=2025-12-01T00:00:00Z&end=2026-12-02T01:01:00Z", 400},
		{"unknown parameter", usage + "?limit=1&" + day, 400},
		{"malformed query string", usage + "?" + day + "&%zz", 400},
		{"host CPU without a range", reportapi.PathHostCPU, 400},
		{"no UID", series, 400},
		{"10 UIDs", series + strings.Repeat("&uid=1", 10), 200},
		{"11 UIDs", series + strings.Repeat("&uid=1", 11), 400},
		{"negative UID", series + "&uid=-1", 400},
		{"UID above 32 bits", series + "&uid=4294967296", 400},
		{"unknown metric", reportapi.PathSeries + "?uid=1&metric=cgroup_path&" + day, 400},
		{"no metric", reportapi.PathSeries + "?uid=1&" + day, 400},
		{"no limit", decisions, 400},
		{"zero limit", decisions + "&limit=0", 400},
		{"1000 decisions", decisions + "&limit=1000", 200},
		{"1001 decisions", decisions + "&limit=1001", 400},
		{"decisions within one minute", reportapi.PathDecisions + "?limit=1&start=2026-12-01T00:00:01Z&end=2026-12-01T00:00:59Z", 200},
		{"processes without a limit", processes, 400},
		{"1001 processes", processes + "?limit=1001", 400},
		{"two process UIDs", processes + "?limit=1&uid=1&uid=2", 400},
		{"negative runtime", processes + "?limit=1&min_runtime=-1s", 400},
		{"runtime without a unit", processes + "?limit=1&min_runtime=60", 400},
		{"active processes", processes + "?limit=1&active_only=true", 400},
	}
	path := socketPath(t)
	server, _ := newTestServer(t, path, 0, &stubSource{})
	mustApply(t, server, reportSettings("wheel"))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response, body, err := request(t, path, http.MethodGet, tt.route, nil)
			if err != nil || response.StatusCode != tt.status {
				t.Fatalf("GET %s = %+v %q, %v; want %d", tt.route, response, body, err, tt.status)
			}
		})
	}
}

func TestHistoryDeadlines(t *testing.T) {
	end := time.Now()
	usage := func(t *testing.T, limits timeouts, source *stubSource) (reportapi.Usage, error) {
		path := socketPath(t)
		server, _ := newTestServer(t, path, 0, source)
		if want := (timeouts{io: 10 * time.Second, history: 40 * time.Second, historyAnswer: 35 * time.Second}); server.timeouts != want {
			t.Errorf("timeouts = %+v, want %+v", server.timeouts, want)
		}
		server.timeouts = limits
		mustApply(t, server, reportSettings("wheel"))
		return reportapi.NewClient(path).Usage(t.Context(), end.Add(-time.Hour), end)
	}

	t.Run("a query outlasts the deadline of other routes", func(t *testing.T) {
		got, err := usage(t, timeouts{io: 100 * time.Millisecond, history: 30 * time.Second, historyAnswer: 30 * time.Second},
			&stubSource{stubHistory: stubHistory{query: func(context.Context, reportapi.Range) (reportapi.Usage, error) {
				<-time.After(300 * time.Millisecond)
				return reportapi.Usage{TotalUsers: 1}, nil
			}}})
		if err != nil || got.TotalUsers != 1 {
			t.Errorf("slow query = %+v, %v; want its result", got, err)
		}
	})

	t.Run("a late query is answered with its cause", func(t *testing.T) {
		_, err := usage(t, timeouts{io: 30 * time.Second, history: 30 * time.Second, historyAnswer: 50 * time.Millisecond},
			&stubSource{stubHistory: stubHistory{query: func(ctx context.Context, _ reportapi.Range) (reportapi.Usage, error) {
				<-ctx.Done()
				return reportapi.Usage{}, ctx.Err()
			}}})
		if !errors.Is(err, reportapi.ErrHistoryUnavailable) {
			t.Errorf("Usage() error = %v, want %v", err, reportapi.ErrHistoryUnavailable)
		}
	})
}

// blockedHistory returns a source whose HostCPU queries announce themselves and
// then wait for a value on release, for its closing or for their cancellation.
func blockedHistory() (source *stubSource, begun chan struct{}, release chan error) {
	begun, release = make(chan struct{}, 100), make(chan error)
	return &stubSource{stubHistory: stubHistory{wait: func(ctx context.Context) error {
		begun <- struct{}{}
		select {
		case err := <-release:
			if err != nil {
				panic(err)
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}}, begun, release
}

func askHostCPU(ctx context.Context, path string) chan error {
	result := make(chan error, 1)
	go func() {
		end := time.Now()
		_, err := reportapi.NewClient(path).HostCPU(ctx, end.Add(-time.Hour), end)
		result <- err
	}()
	return result
}

func TestHistoryLeavesConnectionsForOtherRoutes(t *testing.T) {
	const limit = 8 // Of the 16 connections.
	path := socketPath(t)
	source, begun, release := blockedHistory()
	server, logger := newTestServer(t, path, 0, source)
	mustApply(t, server, reportSettings("wheel"))
	client := reportapi.NewClient(path)

	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	leaving := askHostCPU(ctx, path)
	<-begun
	var running []chan error
	for range limit - 1 {
		running = append(running, askHostCPU(t.Context(), path))
		<-begun
	}

	// Sooner than the idle timeout: a refused client must not keep its connection.
	soon := func() context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		t.Cleanup(cancel)
		return ctx
	}
	assertFull := func(when string) {
		t.Helper()
		for range 10 { // More than the connections left.
			select {
			case err := <-askHostCPU(soon(), path):
				if !errors.Is(err, reportapi.ErrHistoryUnavailable) {
					t.Errorf("%s: excess request error = %v", when, err)
				}
			case <-begun:
				t.Fatalf("%s: a query above the limit was started", when)
			}
		}
	}
	assertFull("8 running")
	if got := logger.count("WARN"); got != 1 || len(logger.lines) != 1 {
		t.Errorf("log = %q, want one warning for the excess requests", logger.lines)
	}
	if _, err := client.Status(soon()); err != nil {
		t.Errorf("Status() error = %v", err)
	}
	if _, err := client.AccessPolicy(soon()); err != nil {
		t.Errorf("AccessPolicy() error = %v", err)
	}
	if response, _, err := request(t, path, http.MethodGet, reportapi.PathHostCPU, nil); err != nil || response.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid request = %+v, %v; want 400 even without a free slot", response, err)
	}

	// Each kind of ending gives back exactly one slot. The slot is free only when
	// the handler returns, which its client cannot see, so the refusal can repeat.
	take := func(when string) {
		t.Helper()
		for {
			result := askHostCPU(t.Context(), path)
			select {
			case <-begun:
				running = append(running, result)
				assertFull(when)
				return
			case err := <-result:
				if !errors.Is(err, reportapi.ErrHistoryUnavailable) || t.Context().Err() != nil {
					t.Fatalf("%s: request for the free slot error = %v", when, err)
				}
			}
		}
	}
	disconnect()
	<-leaving
	take("after a disconnect")
	release <- nil
	take("after a success")
	release <- errors.New("fault")
	take("after a panic")

	close(release)
	for _, result := range running {
		<-result
	}
}

func TestExcessWarningIsRepeatedEveryMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var limiter warningLimiter
		for _, step := range []struct {
			after   time.Duration
			refused int64
			warn    bool
		}{{0, 1, true}, {0, 0, false}, {time.Minute - 1, 0, false}, {1, 3, true}, {0, 0, false}} {
			<-time.After(step.after)
			if refused, warn := limiter.count(); refused != step.refused || warn != step.warn {
				t.Errorf("after %s: count() = %d, %v; want %d, %v", step.after, refused, warn, step.refused, step.warn)
			}
		}
	})
}

func TestReopenedSocketForgetsUsage(t *testing.T) {
	path := socketPath(t)
	source := &stubSource{}
	server, _ := newTestServer(t, path, 0, source)
	mustApply(t, server, reportSettings("wheel"))
	client := reportapi.NewClient(path)
	start, end := time.Now().Add(-time.Hour), time.Now()
	if _, err := client.Usage(t.Context(), start, end); err != nil {
		t.Fatal(err)
	}
	mustApply(t, server, reportSettings())
	source.historyErr = reportapi.ErrHistoryUnavailable // The database did not open again.
	mustApply(t, server, reportSettings("wheel"))
	if _, err := client.Usage(t.Context(), start, end); !errors.Is(err, reportapi.ErrHistoryUnavailable) {
		t.Fatalf("Usage() error = %v, want the current state and not an old result", err)
	}
}

func TestReopenedSocketStillRunsOneUsageQuery(t *testing.T) {
	path := socketPath(t)
	begun, unwound := make(chan struct{}, 2), make(chan struct{})
	source := &stubSource{stubHistory: stubHistory{query: func(context.Context, reportapi.Range) (reportapi.Usage, error) {
		begun <- struct{}{}
		<-unwound // Slow to notice a cancellation.
		return reportapi.Usage{}, nil
	}}}
	server, _ := newTestServer(t, path, 0, source)
	results := make(chan error, 2)
	ask := func() {
		end := time.Now()
		_, err := reportapi.NewClient(path).Usage(context.Background(), end.Add(-time.Hour), end)
		results <- err
	}
	mustApply(t, server, reportSettings("wheel"))
	go ask()
	<-begun
	mustApply(t, server, reportSettings())
	mustApply(t, server, reportSettings("wheel"))
	if err := <-results; err == nil {
		t.Error("the interrupted request succeeded")
	}
	go ask()
	select {
	case <-begun:
		t.Error("two usage queries run at once")
	case <-time.After(50 * time.Millisecond):
	}
	close(unwound)
	if err := <-results; err != nil {
		t.Errorf("request after reopening error = %v", err)
	}
}

func TestDisablingEndsRunningHistoryQueries(t *testing.T) {
	tests := []struct {
		name string
		stub func(wait func(context.Context) error) stubHistory
		ask  func(*reportapi.Client, time.Time) error
	}{
		{"shared query", func(wait func(context.Context) error) stubHistory {
			return stubHistory{query: func(ctx context.Context, _ reportapi.Range) (reportapi.Usage, error) {
				return reportapi.Usage{}, wait(ctx)
			}}
		}, func(client *reportapi.Client, end time.Time) error {
			_, err := client.Usage(context.Background(), end.Add(-time.Hour), end)
			return err
		}},
		{"direct query", func(wait func(context.Context) error) stubHistory { return stubHistory{wait: wait} },
			func(client *reportapi.Client, end time.Time) error {
				_, err := client.HostCPU(context.Background(), end.Add(-time.Hour), end)
				return err
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := socketPath(t)
			begun, ended := make(chan struct{}, 1), make(chan struct{}, 1)
			server, logger := newTestServer(t, path, 0, &stubSource{stubHistory: tt.stub(func(ctx context.Context) error {
				begun <- struct{}{}
				<-ctx.Done()
				ended <- struct{}{}
				return ctx.Err()
			})})
			mustApply(t, server, reportSettings("wheel"))
			result := make(chan error, 1)
			go func() { result <- tt.ask(reportapi.NewClient(path), time.Now()) }()
			<-begun
			mustApply(t, server, reportSettings())
			// Only the cancellation can end the query.
			<-ended
			// The connection closes at once, so the refusal may not arrive.
			if err := <-result; !errors.Is(err, reportapi.ErrUnreachable) && !errors.Is(err, reportapi.ErrHistoryUnavailable) {
				t.Errorf("interrupted request error = %v", err)
			}
			if got := server.State(); got != readiness.Disabled {
				t.Errorf("State() = %s, want disabled", got)
			}
			for server.requests.Load() > 0 {
				runtime.Gosched()
			}
			if got := logger.count("ERROR"); got != 0 {
				t.Errorf("log = %q; disabling the report is not a query failure", logger.lines)
			}
		})
	}
}

func TestStopEndsRunningHistoryQueries(t *testing.T) {
	path := socketPath(t)
	begun := make(chan struct{})
	source := &stubSource{stubHistory: stubHistory{query: func(ctx context.Context, _ reportapi.Range) (reportapi.Usage, error) {
		close(begun)
		<-ctx.Done()
		return reportapi.Usage{}, ctx.Err()
	}}}
	server, logger := newTestServer(t, path, 0, source)
	mustApply(t, server, reportSettings("wheel"))
	result := make(chan error, 1)
	go func() {
		end := time.Now()
		_, err := reportapi.NewClient(path).Usage(context.Background(), end.Add(-time.Hour), end)
		result <- err
	}()
	<-begun
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := server.Stop(ctx); err != nil {
		t.Errorf("Stop() error = %v; a history query must not delay it", err)
	}
	if err := <-result; !errors.Is(err, reportapi.ErrHistoryUnavailable) {
		t.Errorf("interrupted query error = %v", err)
	}
	if len(logger.lines) != 0 {
		t.Errorf("log = %q; closing the socket is not a query failure", logger.lines)
	}
}
