package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/fdefilippo/resman/database"
	"github.com/fdefilippo/resman/internal/controlhistory"
	"github.com/fdefilippo/resman/internal/processactivity"
	"github.com/fdefilippo/resman/internal/reportapi"
)

func reportDatabase(t *testing.T) (*database.DatabaseManager, string) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "metrics.db")
	manager, err := database.NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	return manager, path
}

// reportHistoryApp serves the report of an application with this database.
func reportHistoryApp(t *testing.T, manager *database.DatabaseManager, requested bool) (*App, *reportErrorLogger, *reportapi.Client) {
	t.Helper()
	application, logger, path := reportApp(t, reportConfig())
	application.dbManager, application.databaseRequested = manager, requested
	if err := application.applyReloadedConfig(reportConfig("wheel")); err != nil {
		t.Fatal(err)
	}
	return application, logger, reportapi.NewClient(path)
}

func assertHistory(t *testing.T, client *reportapi.Client, state reportapi.HistoryState, want error) {
	t.Helper()
	status, err := client.Status(t.Context())
	if err != nil || status.History != state {
		t.Errorf("Status() history = %q, %v; want %q", status.History, err, state)
	}
	end := time.Now()
	if _, err := client.HostCPU(t.Context(), end.Add(-time.Hour), end); !errors.Is(err, want) {
		t.Errorf("HostCPU() error = %v, want %v", err, want)
	}
}

func TestHistoryAvailability(t *testing.T) {
	t.Run("disabled by configuration", func(t *testing.T) {
		_, logger, client := reportHistoryApp(t, nil, false)
		assertHistory(t, client, reportapi.HistoryDisabled, reportapi.ErrHistoryDisabled)
		if got := logger.recorded(); len(got) != 0 {
			t.Errorf("errors = %q; a disabled database is not a failure", got)
		}
	})

	t.Run("requested database failed to open", func(t *testing.T) {
		_, _, client := reportHistoryApp(t, nil, true)
		assertHistory(t, client, reportapi.HistoryUnavailable, reportapi.ErrHistoryUnavailable)
	})

	t.Run("reader cannot be opened, then recovers", func(t *testing.T) {
		manager, path := reportDatabase(t)
		if err := os.Rename(path, path+".away"); err != nil {
			t.Fatal(err)
		}
		application, logger, client := reportHistoryApp(t, manager, true)
		if got := logger.recorded(); len(got) != 1 {
			t.Errorf("errors = %q, want the failed reader", got)
		}
		assertHistory(t, client, reportapi.HistoryUnavailable, reportapi.ErrHistoryUnavailable)
		if err := application.stateManager.RunControlCycle(application.ctx); err != nil {
			t.Errorf("RunControlCycle() error = %v", err)
		}
		if err := errors.Join(os.Rename(path+".away", path), application.applyReloadedConfig(reportConfig("wheel"))); err != nil {
			t.Fatal(err)
		}
		assertHistory(t, client, reportapi.HistoryAvailable, nil)
	})

	t.Run("reader follows the report and closes before the database", func(t *testing.T) {
		manager, path := reportDatabase(t)
		application, _, client := reportHistoryApp(t, manager, true)
		assertHistory(t, client, reportapi.HistoryAvailable, nil)
		first := application.reportReader.Load()
		if err := application.applyReloadedConfig(reportConfig("wheel", "staff")); err != nil || application.reportReader.Load() != first {
			t.Fatalf("changing the groups replaced the reader: %v", err)
		}
		if err := application.applyReloadedConfig(reportConfig()); err != nil {
			t.Fatal(err)
		}
		end := time.Now()
		if _, err := first.HostCPU(t.Context(), end.Add(-time.Hour), end); err == nil || application.reportReader.Load() != nil {
			t.Errorf("disabling the report left the reader open: %v", err)
		}
		if err := application.applyReloadedConfig(reportConfig("wheel")); err != nil {
			t.Fatal(err)
		}
		assertHistory(t, client, reportapi.HistoryAvailable, nil)
		if err := application.shutdown(); err != nil {
			t.Fatalf("shutdown() error = %v", err)
		}
		// SQLite removes the WAL only when a writable connection closes last.
		if _, err := os.Lstat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the database closed before its reader: %v", err)
		}
	})
}

func TestReportHistoryReadsDatabase(t *testing.T) {
	manager, _ := reportDatabase(t)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Hour).Add(10 * time.Second)
	const users = reportapi.MaxRows + 1
	class := database.UserMetricsRecord{SampleEpochID: 1, IntervalEnd: at, Timestamp: at, ConfiguredCPUClass: "best_effort", CPUPointsLifecycleState: "eligible_inactive"}
	records := make([]*database.UserMetricsRecord, 0, users)
	for i := range users {
		record := class
		record.UID, record.Username, record.CPUUsagePercent, record.MemoryUsageBytes, record.ProcessCount = 1000+i, "user", float64(i), 4096, 2
		record.CPULimitActive = true
		record.ProcessObservationUnavailable = i == 0
		records = append(records, &record)
	}
	system := &database.SystemMetricsRecord{SampleEpochID: 1, IntervalEnd: at, Timestamp: at, IODeviceWeightState: "disabled", IODeviceWeightMechanism: "none",
		IODeviceWeightProgrammedState: "not_attempted", IODeviceWeightReadBackState: "not_attempted", IODeviceWeightAuthorityCoverage: "unavailable",
		IODeviceWeightEffectQualificationProvenance: "none", IODeviceWeightValuesJSON: "[]", IODeviceWeightObservedDelivery: "not_measured"}
	cycle := func(id int64, sampled bool) controlhistory.Entry {
		return controlhistory.Entry{
			Details: controlhistory.Details{SessionID: "s", CycleID: id, StartedAt: at, Trigger: "ticker", Outcome: controlhistory.Failed, FailedStage: "stage", FailureKind: "stage_error", FailureCause: "timeout",
				HostCPUUsageAvailable: sampled, SampleAvailable: sampled, EnforcementMode: "mode", RequestedIntent: "activate", AppliedAction: "none", BlockReason: "block"},
			Timestamp: at.Add(time.Duration(id) * time.Second), Decision: "decision", Reason: "reason", DurationMs: 3, CPUActivelyLimitedUsersCount: 4, CPULimitsActive: true,
		}
	}
	// The first cycle after a start has a sample, but no earlier one to measure CPU use
	// from. It stores zero, which is not an idle host.
	first := cycle(3, true)
	first.HostCPUUsageAvailable = false
	// The cycle in the middle repeats an earlier one, so both are one decision.
	earliest, repeated := cycle(1, true), cycle(4, false)
	earliest.Decision, first.Decision = "earlier", "later"
	repeated.Timestamp = at.Add(1500 * time.Millisecond)
	process := func(pid int, known bool) processactivity.Entry {
		entry := processactivity.Entry{Identity: processactivity.Identity{BootID: "boot", PID: pid, StartTicks: "9"}, UID: 1000,
			FirstObservedAt: at, ActivitySince: at, LastSeenAt: at.Add(time.Duration(-pid) * time.Second), MemorySource: processactivity.MemoryUnknown, Samples: 2, GapCount: 1, ExecutableChanges: 3}
		if known {
			entry.Executable, entry.ExecutableAvailable = "make", true
			entry.RuntimeSeconds, entry.RuntimeAvailable = 60, true
			entry.CPUAverageAvailable, entry.CPUCoveredWallSeconds = true, 30
			entry.MemorySource, entry.MemoryAvailable, entry.MemoryBytes = processactivity.MemoryPSS, true, 4096
			entry.MemoryAverageAvailable, entry.AverageMemoryBytes, entry.MemoryCoveredSeconds = true, 1.5, 20
		}
		return entry
	}
	if err := errors.Join(
		manager.WriteMetricsBatch(system, records),
		manager.WriteControlHistory(t.Context(), []controlhistory.Entry{earliest, repeated, cycle(2, false), first}),
		manager.UpsertProcessActivity(t.Context(), []processactivity.Entry{process(1, true), process(2, false)}),
	); err != nil {
		t.Fatal(err)
	}
	_, _, client := reportHistoryApp(t, manager, true)
	start, end := at.Truncate(time.Hour), at.Truncate(time.Hour).Add(time.Hour+time.Second)

	usage, err := client.Usage(t.Context(), start, end)
	if err != nil || usage.TotalUsers != users || !usage.Truncated || len(usage.Users) != reportapi.MaxRows || !usage.End.Equal(end.Truncate(time.Minute)) {
		t.Fatalf("Usage() = %d of %d users, truncated %v, %v; want an explicit truncation", len(usage.Users), usage.TotalUsers, usage.Truncated, err)
	}
	top := usage.Users[0]
	if top.UID != 1000+users-1 || top.Username != "user" || *top.CPUPercent.Average() != users-1 ||
		*top.MemoryBytes.Max != 4096 || *top.Processes.Min != 2 || *top.CPULimited.Average() != 1 || *top.RAMLimited.Average() != 0 || *top.IOLimited.Average() != 0 {
		t.Errorf("top user = %+v", top)
	}

	for _, metric := range reportapi.SeriesMetrics() {
		series, err := client.UserSeries(t.Context(), []int{1000, 1001, 9}, metric, start, end)
		if err != nil || len(series.Users) != 3 || len(series.Users[1001].Points) != 1 || series.Users[1001].Bucket != time.Minute || series.Users[9].Points == nil || len(series.Users[9].Points) != 0 {
			t.Fatalf("UserSeries(%s) = %+v, %v", metric, series, err)
		}
		if point := series.Users[1001].Points[0]; !point.Start.Equal(start) || point.Value.Known != 1 {
			t.Errorf("UserSeries(%s) point = %+v", metric, point)
		}
		if value := series.Users[1000].Points[0].Value; metric == reportapi.MetricCPUPercent && (value.Samples != 1 || value.Known != 0 || value.Sum != nil) {
			t.Errorf("unmeasured CPU = %+v, want unknown", value)
		}
	}

	host, err := client.HostCPU(t.Context(), start, end)
	if err != nil || len(host.Series.Points) != 1 || host.Series.Points[0].Value.Samples != 4 || host.Series.Points[0].Value.Known != 1 {
		t.Errorf("HostCPU() = %+v, %v; want one known of four samples", host, err)
	}

	decisions, err := client.Decisions(t.Context(), start, end, 4)
	if err != nil || decisions.LimitReached || len(decisions.Decisions) != 3 {
		t.Fatalf("Decisions() = %+v, %v", decisions, err)
	}
	sampled, blind, started := decisions.Decisions[0], decisions.Decisions[1], decisions.Decisions[2]
	if started.HostCPUPercent != nil || started.EligibleCPUPercent != nil || started.ObservedUsers == nil {
		t.Errorf("cycle without a CPU measurement = %+v, want unknown CPU and known users", started)
	}
	if sampled.HostCPUPercent == nil || *sampled.HostCPUPercent != 0 || sampled.EligibleCPUPercent == nil || sampled.ObservedUsers == nil {
		t.Errorf("a measured zero was reported as unknown: %+v", sampled)
	}
	want := reportapi.Decision{Cycles: 2, FirstFinishedAt: at.Add(1500 * time.Millisecond), SessionID: "s", CycleID: 2, StartedAt: at, FinishedAt: at.Add(2 * time.Second), DurationMs: 3, Trigger: "ticker", Outcome: "failed", FailedStage: "stage", FailureKind: "stage_error", FailureCause: "timeout",
		Decision: "decision", Reason: "reason", EnforcementMode: "mode", RequestedIntent: "activate", AppliedAction: "none", BlockReason: "block", CPULimitedUsers: 4, CPULimitsActive: true}
	if blind != want {
		t.Errorf("decision without a sample = %+v, want %+v", blind, want)
	}
	if latest, err := client.Decisions(t.Context(), start, end, 1); err != nil || !latest.LimitReached || latest.Decisions[0].CycleID != 3 {
		t.Errorf("Decisions() with limit 1 = %+v, %v; want the latest and the limit reported", latest, err)
	}

	processes, err := client.Processes(t.Context(), reportapi.ProcessQuery{Limit: 2})
	if err != nil || !processes.LimitReached || len(processes.Processes) != 2 {
		t.Fatalf("Processes() = %+v, %v", processes, err)
	}
	known, unknown := processes.Processes[0], processes.Processes[1]
	if *known.Executable != "make" || *known.RuntimeSeconds != 60 || *known.AverageCPUPercent != 0 || known.CPUCoveredSeconds != 30 || *known.MemoryBytes != 4096 ||
		*known.AverageMemoryBytes != 1.5 || known.MemoryCoveredSeconds != 20 || known.MemorySource != "pss" {
		t.Errorf("measured process = %+v", known)
	}
	if want := (reportapi.Process{BootID: "boot", PID: 2, StartTicks: "9", UID: 1000, ExecutableChanges: 3, FirstObservedAt: at, ActivitySince: at, LastSeenAt: at.Add(-2 * time.Second), Samples: 2, GapCount: 1, MemorySource: "unknown"}); unknown != want {
		t.Errorf("unmeasured process = %+v, want %+v", unknown, want)
	}
	if long, err := client.Processes(t.Context(), reportapi.ProcessQuery{MinRuntime: time.Minute, Limit: 10}); err != nil || len(long.Processes) != 1 || long.LimitReached {
		t.Errorf("Processes() of one minute = %+v, %v; want one", long, err)
	}
}

func TestReaderDeadlinesNameTheirRemedy(t *testing.T) {
	manager, _ := reportDatabase(t)
	application, _, _ := reportHistoryApp(t, manager, true)
	for _, tt := range []struct {
		name  string
		cause error
		want  error // nil: the server decides.
	}{
		{"statement deadline", database.ErrReportDeadline, reportapi.ErrHistoryTooLarge},
		{"no free connection", database.ErrReportBusy, reportapi.ErrHistoryUnavailable},
		{"other failure", errors.New("disk I/O error"), nil},
	} {
		_, err := queryHistory(application, func(*database.ReportReader) (int, error) { return 0, tt.cause })
		if !errors.Is(err, tt.cause) {
			t.Errorf("%s: error %v lost its cause", tt.name, err)
		}
		for _, target := range []error{reportapi.ErrHistoryTooLarge, reportapi.ErrHistoryUnavailable} {
			if errors.Is(err, target) != (target == tt.want) {
				t.Errorf("%s: error %v, want only %v", tt.name, err, tt.want)
			}
		}
	}
}

func TestReportUsageRanksAcrossTruncationAndRollups(t *testing.T) {
	manager, _ := reportDatabase(t)
	old := time.Now().UTC().Truncate(time.Hour).AddDate(0, 0, -35)
	recent := old.AddDate(0, 0, 25)
	// The first two samples share a rollup hour. A mean of hourly means
	// would give 75 instead of 60 for the users with three samples.
	for i, at := range []time.Time{old, old.Add(time.Minute), recent} {
		system := &database.SystemMetricsRecord{SampleEpochID: int64(i + 1), IntervalEnd: at, Timestamp: at, IODeviceWeightState: "disabled", IODeviceWeightMechanism: "none",
			IODeviceWeightProgrammedState: "not_attempted", IODeviceWeightReadBackState: "not_attempted", IODeviceWeightAuthorityCoverage: "unavailable",
			IODeviceWeightEffectQualificationProvenance: "none", IODeviceWeightValuesJSON: "[]", IODeviceWeightObservedDelivery: "not_measured"}
		record := database.UserMetricsRecord{SampleEpochID: system.SampleEpochID, IntervalEnd: at, Timestamp: at, ConfiguredCPUClass: "best_effort", CPUPointsLifecycleState: "eligible_inactive", Username: "worker", CPUUsagePercent: 30}
		if at.Equal(recent) {
			record.CPUUsagePercent = 120
		}
		records := make([]*database.UserMetricsRecord, 0, reportapi.MaxRows+1)
		for j := range reportapi.MaxRows {
			user := record
			user.UID = 1000 + j
			records = append(records, &user)
		}
		if at.Equal(recent) {
			record.UID, record.Username, record.CPUUsagePercent = 1000+reportapi.MaxRows, "outside", 100
			records = append(records, &record)
		}
		if err := manager.WriteMetricsBatch(system, records); err != nil {
			t.Fatal(err)
		}
	}
	if removed, err := manager.CleanupOldDataWithRollupRetention(30, 365); err != nil || removed == 0 {
		t.Fatalf("rollup removed %d rows: %v", removed, err)
	}
	_, _, client := reportHistoryApp(t, manager, true)
	usage, err := client.Usage(t.Context(), old, recent.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !usage.Truncated || usage.TotalUsers != reportapi.MaxRows+1 || len(usage.Users) != reportapi.MaxRows {
		t.Fatalf("usage size %d/%d, truncated %t", len(usage.Users), usage.TotalUsers, usage.Truncated)
	}
	for i, user := range usage.Users {
		if user.UID != 1000+i || user.CPUPercent.Known != 3 || user.CPUPercent.Sum == nil || *user.CPUPercent.Sum != 180 {
			t.Fatalf("sum order row %d = %+v", i, user)
		}
	}
	want := reportapi.CPURanking{
		{UID: 1000 + reportapi.MaxRows, Username: "outside", Percent: 100},
		{UID: 1000, Username: "worker", Percent: 60},
		{UID: 1001, Username: "worker", Percent: 60},
	}
	if got := usage.HighestCPU(); !slices.Equal(got, want) {
		t.Fatalf("highest averages = %+v, want %+v", got, want)
	}
}
