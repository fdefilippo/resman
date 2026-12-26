package app

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdefilippo/resman/cgroup"
	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/internal/readiness"
	"github.com/fdefilippo/resman/internal/reportapi"
	"github.com/fdefilippo/resman/internal/reportsocket"
	"github.com/fdefilippo/resman/metrics"
	"github.com/fdefilippo/resman/state"
)

// reportErrorLogger keeps error messages; everything else is discarded.
type reportErrorLogger struct {
	shutdownLogger
	mu     sync.Mutex
	errors []string
}

func (l *reportErrorLogger) Error(message string, _ ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, message)
}

func (l *reportErrorLogger) recorded() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.errors...)
}

// reportCollector separates the two sampling streams: only a decision call
// advances the values that the control cycle decides on.
type reportCollector struct {
	blackoutCollector
	observation metrics.ObservationMetrics
	users       map[int]*metrics.UserMetrics
}

func (c *reportCollector) GetObservationMetrics() metrics.ObservationMetrics { return c.observation }
func (c *reportCollector) GetAllUserMetrics() map[int]*metrics.UserMetrics   { return c.users }
func (*reportCollector) ObservationMaxGap() time.Duration                    { return 90 * time.Second }
func (c *reportCollector) GetDecisionHostCPUUsage() metrics.HostCPUUsageSample {
	c.decisions++
	return metrics.HostCPUUsageSample{Available: true, UsagePercent: float64(c.decisions)}
}
func (c *reportCollector) GetAllUserMetricsForDecision() map[int]*metrics.UserMetrics {
	c.decisions++
	return map[int]*metrics.UserMetrics{1006: {UID: 1006, Username: "alice", CPUUsage: float64(c.decisions), ProcessCount: 6}}
}
func (*reportCollector) DecisionProcessScanError() error                       { return nil }
func (*reportCollector) GetDBWriter() *metrics.DBWriter                        { return nil }
func (*reportCollector) WriteMetricsToDatabase(metrics.PersistenceBatch) error { return nil }

func reportManager(t *testing.T, cfg *config.Config, collector state.MetricsCollector) *state.Manager {
	t.Helper()
	manager, err := state.NewManager(cfg, collector, &blackoutCgroups{}, nil,
		state.WithEnforcementStatus(cgroup.EnforcementStatus{Mode: cgroup.EnforcementModeObservationOnly, Reason: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

// reportApp returns an application whose report socket admits the current user.
func reportApp(t *testing.T, cfg *config.Config) (*App, *reportErrorLogger, string) {
	t.Helper()
	base, err := os.MkdirTemp("", "rapp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	path := filepath.Join(base, "run", "daemon.sock")
	serviceUser := "root"
	if os.Getuid() != 0 {
		current, err := user.Current()
		if err != nil {
			t.Skipf("the current UID has no account: %v", err)
		}
		serviceUser = current.Username
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	logger := &reportErrorLogger{}
	collector := &reportCollector{}
	manager := reportManager(t, cfg, collector)
	application := &App{cfg: cfg, ctx: ctx, logger: logger, stateManager: manager, configReloaded: make(chan struct{}, 1)}
	application.startReportServer(reportsocket.New(reportsocket.Options{
		SocketPath:  path,
		ServiceUser: serviceUser,
		Source:      application.newReportSource("test", collector),
		Logger:      logger,
	}))
	t.Cleanup(func() {
		if err := application.stopReportServer(); err != nil {
			t.Errorf("stopReportServer() error = %v", err)
		}
	})
	return application, logger, path
}

func reportConfig(groups ...string) *config.Config {
	cfg := config.DefaultConfig()
	cfg.PSIEventDriven = false
	cfg.ReportAllowedGroups = groups
	return cfg
}

func TestReloadAppliesReportGroups(t *testing.T) {
	application, _, path := reportApp(t, reportConfig())
	client := reportapi.NewClient(path)
	for _, groups := range [][]string{{"wheel"}, {"staff", "wheel"}, nil, {"wheel"}} {
		if err := application.applyReloadedConfig(reportConfig(groups...)); err != nil {
			t.Fatal(err)
		}
		status, err := client.Status(t.Context())
		if len(groups) == 0 {
			if !errors.Is(err, reportapi.ErrUnreachable) {
				t.Fatalf("Status() without groups error = %v, want an absent socket", err)
			}
			continue
		}
		if want := reportapi.NewAccessPolicy(groups).Generation; err != nil || status.PolicyGeneration != want {
			t.Fatalf("groups %q: generation = %q, %v; want %q", groups, status.PolicyGeneration, err, want)
		}
	}
	if err := application.shutdown(); err != nil {
		t.Fatalf("shutdown() error = %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shutdown left the report socket: %v", err)
	}
}

func TestReportSocketFailureKeepsDaemonRunning(t *testing.T) {
	application, logger, path := reportApp(t, reportConfig())
	if err := errors.Join(os.Mkdir(filepath.Dir(path), 0755), os.WriteFile(path, nil, 0600)); err != nil {
		t.Fatal(err)
	}
	if err := application.applyReloadedConfig(reportConfig("wheel")); err != nil {
		t.Fatalf("applyReloadedConfig() error = %v; the report is optional", err)
	}
	if got := logger.recorded(); len(got) != 1 {
		t.Fatalf("errors = %q, want the socket failure", got)
	}
	if err := application.stateManager.RunControlCycle(application.ctx); err != nil {
		t.Fatalf("RunControlCycle() error = %v", err)
	}
	application.phase.Store(phaseRunning)
	if got := application.ReadinessSnapshot(); got.Report != readiness.Degraded || got.Status != readiness.Degraded || !got.IsReady() {
		t.Fatalf("ReadinessSnapshot() = %+v, want a ready daemon with a degraded report", got)
	}

	if err := errors.Join(os.Remove(path), application.applyReloadedConfig(reportConfig("wheel"))); err != nil {
		t.Fatal(err)
	}
	if got := application.ReadinessSnapshot(); got.Report != readiness.Active || got.Status != readiness.Ready {
		t.Fatalf("ReadinessSnapshot() after recovery = %+v", got)
	}
}

func TestReportReadsLeaveDecisionStateUnchanged(t *testing.T) {
	type cycle struct {
		decision, reason string
		hostCPU, userCPU float64
	}
	type outcome struct {
		calls  int
		status state.RuntimeStatus
		cycles []cycle
	}
	run := func(reads int) outcome {
		cfg := reportConfig("wheel")
		collector := &reportCollector{}
		manager := reportManager(t, cfg, collector)
		application := &App{cfg: cfg, stateManager: manager}
		source := application.newReportSource("test", collector)
		var result outcome
		for range 3 {
			if err := manager.RunControlCycle(t.Context()); err != nil {
				t.Fatal(err)
			}
			for range reads {
				if _, err := source.Status(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := source.CurrentUsers(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, entry := range manager.GetControlHistory(10) {
			result.cycles = append(result.cycles, cycle{entry.Decision, entry.Reason, entry.TotalCPUUsage, entry.CPUEligibleCPUUsage})
		}
		result.calls = collector.decisions
		result.status = manager.GetStatus()
		// These identify the run by wall-clock time.
		result.status.CPUPoints.SampleEpochID = 0
		result.status.CPUPoints.IntervalStart = nil
		result.status.CPUPoints.IntervalEnd = time.Time{}
		return result
	}

	want := run(0)
	if want.calls == 0 || len(want.cycles) != 3 {
		t.Fatalf("the control cycles took no decision sample: %+v", want)
	}
	for _, reads := range []int{1, 10} {
		if got := run(reads); !reflect.DeepEqual(got, want) {
			t.Errorf("%d reads per cycle changed the decisions: got %+v, want %+v", reads, got, want)
		}
	}
}

func TestReportSourceKeepsUnknownDistinctFromZero(t *testing.T) {
	sampledAt := time.Now().Add(-time.Second)
	collector := &reportCollector{
		observation: metrics.ObservationMetrics{TotalCores: 4, ObservedUsersCount: 2, SampledAt: sampledAt},
		users: map[int]*metrics.UserMetrics{
			1002: {UID: 1002, Username: "bob", ProcessCount: 2, CPUUnavailableProcesses: 2, IOUnavailableProcesses: 1, IOCountersUnavailable: true, IOReadBytes: 7, MemoryUnavailableProcesses: 1, MemoryUsage: 4096},
			1001: {UID: 1001, Username: "alice", ProcessCount: 2, CPUUnavailableProcesses: 1, IOUnavailableProcesses: 1, MemoryUsage: 4096},
		},
	}
	cfg := reportConfig("wheel")
	application := &App{cfg: cfg, stateManager: reportManager(t, cfg, collector)}
	source := application.newReportSource("1.2.3", collector)

	status, err := source.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if status.HostCPUPercent != nil || status.MemoryUsedMB != nil || status.MemoryTotalMB != nil || status.CPULimitsSince != nil || status.ResourceLimitsSince != nil {
		t.Errorf("unknown host values were reported as measured: %+v", status)
	}
	if status.DaemonVersion != "1.2.3" || status.Host == "" || status.TimeZone == "" || status.TotalCores != 4 || status.ObservedUsers != 2 ||
		!status.SampledAt.Equal(sampledAt) || status.History != reportapi.HistoryDisabled || status.EnforcementReason != "test" ||
		status.ObservationMaxGapSeconds != 90 ||
		status.RawRetentionDays != cfg.MetricsDBRetentionDays || status.RollupRetentionDays != cfg.GetMetricsDBRollupRetentionDays() {
		t.Errorf("Status() = %+v", status)
	}

	users, err := source.CurrentUsers(t.Context())
	if err != nil || len(users) != 2 || users[0].Username != "alice" || users[1].Username != "bob" {
		t.Fatalf("CurrentUsers() = %+v, %v; want alice then bob", users, err)
	}
	alice, bob := users[0], users[1]
	if alice.CPUPercent == nil || *alice.CPUPercent != 0 || alice.IOReadBytes == nil || *alice.IOReadBytes != 0 || *alice.MemoryBytes != 4096 || *alice.Processes != 2 {
		t.Errorf("a measured zero was reported as unknown: %+v", alice)
	}
	if bob.CPUPercent != nil || bob.MemoryBytes != nil || bob.IOReadBytes != nil || bob.IOWriteBytes != nil || bob.IOReadCalls != nil || bob.IOWriteCalls != nil {
		t.Errorf("unavailable samples were reported as measured: %+v", bob)
	}

	collector.observation.TotalCPUUsageAvailable = true
	collector.observation.MemoryUsageMB, collector.observation.TotalMemoryMB = 10, 100
	status, err = source.Status(t.Context())
	if err != nil || status.HostCPUPercent == nil || *status.HostCPUPercent != 0 || *status.MemoryUsedMB != 10 || *status.MemoryTotalMB != 100 {
		t.Errorf("Status() with measurements = %+v, %v", status, err)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := source.Status(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("Status() after cancellation error = %v", err)
	}
	if _, err := source.CurrentUsers(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("CurrentUsers() after cancellation error = %v", err)
	}
}

// reportCycles replaces the recorded control cycles of a manager.
type reportCycles struct {
	reportStateSource
	entries []state.ControlCycleEntry
}

func (s reportCycles) GetControlHistory(limit int) []state.ControlCycleEntry {
	return s.entries[max(0, len(s.entries)-limit):]
}

func TestReportHostCPUFallsBackToTheLastControlCycle(t *testing.T) {
	now := time.Now()
	cycle := func(age time.Duration, known bool, percent float64) state.ControlCycleEntry {
		entry := state.ControlCycleEntry{TotalCPUUsage: percent}
		entry.StartedAt, entry.HostCPUUsageAvailable = now.Add(-age), known
		return entry
	}
	reload := func(seconds int) func(*testing.T, *App) {
		return func(t *testing.T, application *App) {
			cfg := reportConfig("wheel")
			cfg.PollingInterval = seconds
			application.stateManager.UpdateConfig(cfg) // As the configuration watcher does.
			if err := application.applyReloadedConfig(cfg); err != nil {
				t.Fatal(err)
			}
		}
	}
	tests := []struct {
		name   string
		live   *float64
		cycles []state.ControlCycleEntry
		change func(*testing.T, *App)
		want   *float64
		age    time.Duration // Of a value from a cycle; zero for a live one.
	}{
		{name: "latest cycle", cycles: []state.ControlCycleEntry{cycle(42*time.Second, true, 70), cycle(12*time.Second, true, 31)}, want: knownIf(true, 31.0), age: 12 * time.Second},
		{name: "measured zero", cycles: []state.ControlCycleEntry{cycle(12*time.Second, true, 0)}, want: knownIf(true, 0.0), age: 12 * time.Second},
		{name: "live value wins", live: knownIf(true, 5.0), cycles: []state.ControlCycleEntry{cycle(time.Second, true, 31)}, want: knownIf(true, 5.0)},
		{name: "live zero wins", live: knownIf(true, 0.0), cycles: []state.ControlCycleEntry{cycle(time.Second, true, 31)}, want: knownIf(true, 0.0)},
		{name: "two intervals old", cycles: []state.ControlCycleEntry{cycle(time.Minute, true, 31)}, want: knownIf(true, 31.0), age: time.Minute},
		{name: "older", cycles: []state.ControlCycleEntry{cycle(time.Minute+time.Nanosecond, true, 31)}},
		{name: "unknown in the latest cycle", cycles: []state.ControlCycleEntry{cycle(42*time.Second, true, 70), cycle(12*time.Second, false, 0)}},
		{name: "no cycle yet"},
		{name: "after the clock went back", cycles: []state.ControlCycleEntry{cycle(-time.Hour, true, 31)}},
		{name: "longer interval after a reload", cycles: []state.ControlCycleEntry{cycle(100*time.Second, true, 31)}, change: reload(60), want: knownIf(true, 31.0), age: 100 * time.Second},
		{name: "shorter interval after a reload", cycles: []state.ControlCycleEntry{cycle(30*time.Second, true, 31)}, change: reload(10)},
		{
			name: "interval of the event-driven mode", cycles: []state.ControlCycleEntry{cycle(9*time.Minute, true, 31)}, want: knownIf(true, 31.0), age: 9 * time.Minute,
			change: func(_ *testing.T, application *App) {
				application.cfg.PSIEventDriven, application.psiEventDriven = true, true
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := reportConfig("wheel")
			cfg.PollingInterval, cfg.PSIFallbackInterval = 30, 300
			application, _, _ := reportApp(t, cfg)
			if tt.change != nil {
				tt.change(t, application)
			}
			collector := &reportCollector{}
			if tt.live != nil {
				collector.observation.TotalCPUUsageAvailable, collector.observation.TotalCPUUsage = true, *tt.live
			}
			source := application.newReportSource("test", collector)
			source.state = reportCycles{source.state, tt.cycles}
			source.now = func() time.Time { return now }

			status, err := source.Status(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(status.HostCPUPercent, tt.want) {
				t.Errorf("HostCPUPercent = %v, want %v", describe(status.HostCPUPercent), describe(tt.want))
			}
			if want := knownIf(tt.age != 0, now.Add(-tt.age)); !reflect.DeepEqual(status.HostCPUSampledAt, want) {
				t.Errorf("HostCPUSampledAt = %v, want %v", describe(status.HostCPUSampledAt), describe(want))
			}
			if collector.decisions != 0 {
				t.Errorf("the report took %d decision samples", collector.decisions)
			}
		})
	}
}

func describe[T any](value *T) any {
	if value == nil {
		return "unknown"
	}
	return *value
}

// A host whose metrics database is disabled shows the last cycle too, and the age
// does not depend on the clock of the host.
func TestReportHostCPUOfARealControlCycle(t *testing.T) {
	cfg := reportConfig("wheel")
	if cfg.MetricsDBEnabled {
		t.Fatal("the default configuration has a metrics database")
	}
	collector := &reportCollector{}
	manager := reportManager(t, cfg, collector)
	source := (&App{cfg: cfg, stateManager: manager}).newReportSource("test", collector)
	before := time.Now()
	if err := manager.RunControlCycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	status, err := source.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if status.HostCPUPercent == nil || *status.HostCPUPercent != 1 || status.HostCPUSampledAt == nil ||
		status.HostCPUSampledAt.Before(before) || status.HostCPUSampledAt.After(status.Now) {
		t.Fatalf("host CPU = %v at %v, want the sample of the cycle", describe(status.HostCPUPercent), describe(status.HostCPUSampledAt))
	}
	// Time.String shows the monotonic reading, which a change of the clock leaves alone.
	for name, at := range map[string]time.Time{"cycle": manager.GetControlHistory(1)[0].StartedAt, "report": source.now()} {
		if !strings.Contains(at.String(), " m=") {
			t.Errorf("the time of the %s has no monotonic reading: %s", name, at)
		}
	}
}

func TestZoneName(t *testing.T) {
	tests := []struct {
		name   string
		zone   *time.Location
		target string
		want   string
	}{
		{name: "named by TZ", zone: time.FixedZone("Europe/Rome", 3600), target: "/usr/share/zoneinfo/Asia/Tokyo", want: "Europe/Rome"},
		{name: "host link", target: "../usr/share/zoneinfo/Europe/Rome", want: "Europe/Rome"},
		{name: "unrecognized link", target: "/srv/zone"},
		{name: "no link"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			link := filepath.Join(t.TempDir(), "localtime")
			if tt.target != "" {
				if err := os.Symlink(tt.target, link); err != nil {
					t.Fatal(err)
				}
			}
			zone := tt.zone
			if zone == nil {
				zone = time.FixedZone("Local", 3600)
			}
			got := zoneName(zone, link)
			if tt.want == "" {
				tt.want = "UTC+01:00"
			}
			if got != tt.want {
				t.Fatalf("zoneName() = %q, want %q", got, tt.want)
			}
		})
	}
}
