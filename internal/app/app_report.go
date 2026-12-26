package app

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
	"github.com/fdefilippo/resman/internal/reportsocket"
	"github.com/fdefilippo/resman/metrics"
	"github.com/fdefilippo/resman/state"
)

const (
	// reportServiceUser is the system user created by the node report package.
	reportServiceUser = "resman-report"
	reportStopTimeout = 5 * time.Second
	localtimeLink     = "/etc/localtime"
	// maxHostCPUCycles is the age, in intervals between control cycles, up to which
	// the host CPU of the latest cycle still describes the host now.
	maxHostCPUCycles = 2
)

// WithReportSocket offers read-only data to the separately packaged node report
// while REPORT_ALLOWED_GROUPS names a group. The report is optional, so a
// failure is logged and reported by readiness without stopping the daemon.
func (a *App) WithReportSocket(version string) *App {
	if a.err != nil {
		return a
	}
	a.startReportServer(reportsocket.New(reportsocket.Options{
		SocketPath:  reportapi.SocketPath,
		ServiceUser: reportServiceUser,
		Source:      a.newReportSource(version, a.metricsCollector),
		Logger:      a.logger,
	}))
	return a
}

// startReportServer publishes the server under the gate because the
// configuration watcher may already be applying a reload.
func (a *App) startReportServer(server *reportsocket.Server) {
	leave := a.reportGate.Enter()
	a.reportServer = server
	leave()
	a.applyReportConfig()
}

// applyReportConfig applies the configuration in force. The gate keeps the read
// and its application together, so an older configuration never wins.
func (a *App) applyReportConfig() {
	leave := a.reportGate.Enter()
	defer leave()
	if a.reportServer == nil {
		return
	}
	settings := a.currentConfig().ReportConfig()
	enabled := len(settings.AllowedGroups) > 0
	if enabled {
		a.openReportReader()
	}
	if err := a.reportServer.Apply(settings); err != nil {
		a.logger.Error("Report socket is unavailable; the node report cannot read this daemon", "error", err)
	}
	if !enabled {
		if err := a.closeReportReader(); err != nil {
			a.logger.Error("Error closing report history", "error", err)
		}
	}
}

func (a *App) stopReportServer() error {
	leave := a.reportGate.Enter()
	defer leave()
	if a.reportServer == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), reportStopTimeout)
	defer cancel()
	// The requests end before their reader, and the reader before the database.
	return errors.Join(a.reportServer.Stop(ctx), a.closeReportReader())
}

// reportCollectorSource is the observation side of the metrics collector. It
// deliberately offers no decision sample.
type reportCollectorSource interface {
	GetObservationMetrics() metrics.ObservationMetrics
	GetAllUserMetrics() map[int]*metrics.UserMetrics
	ObservationMaxGap() time.Duration
}

type reportStateSource interface {
	GetStatus() state.RuntimeStatus
	GetUserLimitState(uid int, username string) state.UserLimitState
	GetControlHistory(limit int) []state.ControlCycleEntry
}

// reportSource translates in-memory daemon state for the report socket.
type reportSource struct {
	app       *App
	collector reportCollectorSource
	state     reportStateSource
	version   string
	host      string
	timeZone  string
	now       func() time.Time
}

func (a *App) newReportSource(version string, collector reportCollectorSource) *reportSource {
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}
	return &reportSource{app: a, collector: collector, state: a.stateManager, version: version, host: host, timeZone: zoneName(time.Local, localtimeLink), now: time.Now}
}

func (s *reportSource) Status(ctx context.Context) (reportapi.Status, error) {
	if err := ctx.Err(); err != nil {
		return reportapi.Status{}, err
	}
	observed := s.collector.GetObservationMetrics()
	enforcement := s.state.GetStatus()
	cfg := s.app.currentConfig()
	now := s.now()
	hostCPU, hostCPUSampledAt := s.hostCPU(observed, now)
	status := reportapi.Status{
		Host:          s.host,
		DaemonVersion: s.version,
		TimeZone:      s.timeZone,
		Now:           now,
		SampledAt:     observed.SampledAt,

		ObservationMaxGapSeconds: int(s.collector.ObservationMaxGap() / time.Second),

		EnforcementMode:   string(enforcement.EnforcementMode),
		EnforcementReason: enforcement.EnforcementReason,
		BlockReason:       string(enforcement.EnforcementBlockReason),

		CPULimitsActive:      enforcement.CPULimitsActive,
		ResourceLimitsActive: enforcement.ResourceLimitsActive,
		CPULimitsSince:       knownIf(enforcement.CPULimitsActive && !enforcement.CPULimitsAppliedTime.IsZero(), enforcement.CPULimitsAppliedTime),
		ResourceLimitsSince:  knownIf(enforcement.ResourceLimitsActive && !enforcement.ResourceLimitsAppliedTime.IsZero(), enforcement.ResourceLimitsAppliedTime),

		HostCPUPercent:   hostCPU,
		HostCPUSampledAt: hostCPUSampledAt,
		TotalCores:       observed.TotalCores,
		// The collector returns zero when it cannot read the host memory.
		MemoryUsedMB:  knownIf(observed.MemoryUsageMB > 0, observed.MemoryUsageMB),
		MemoryTotalMB: knownIf(observed.TotalMemoryMB > 0, observed.TotalMemoryMB),

		ObservedUsers:   observed.ObservedUsersCount,
		LimitedUsers:    enforcement.ActivelyLimitedUsersCount,
		CPULimitedUsers: enforcement.CPUActivelyLimitedUsersCount,

		History:             s.app.reportHistoryState(),
		RawRetentionDays:    cfg.MetricsDBRetentionDays,
		RollupRetentionDays: cfg.GetMetricsDBRollupRetentionDays(),
	}
	for _, uid := range enforcement.ActivelyLimitedUsers {
		// Observed limits depend on the UID alone; the name selects eligibility.
		limits := s.state.GetUserLimitState(uid, "")
		if limits.RAMLimitActive {
			status.RAMLimitedUsers++
		}
		if limits.IOLimitActive {
			status.IOLimitedUsers++
		}
	}
	return status, nil
}

// hostCPU returns the live value, or the one that the latest control cycle recorded,
// with its time. Only readers of the live state observe the host for it, so a first
// look has no live value. The cycle is read as it was recorded: a new decision sample
// here would shorten the interval that the next cycle decides on.
func (s *reportSource) hostCPU(observed metrics.ObservationMetrics, now time.Time) (*float64, *time.Time) {
	if observed.TotalCPUUsageAvailable {
		return &observed.TotalCPUUsage, nil
	}
	cycles := s.state.GetControlHistory(1)
	if len(cycles) == 0 || !cycles[0].HostCPUUsageAvailable {
		return nil, nil
	}
	// Both times have a monotonic reading, so the age survives a change of the clock.
	// Subtracting it from now gives a time that the reader can compare with Now.
	age := now.Sub(cycles[0].StartedAt)
	if age < 0 || age > maxHostCPUCycles*time.Duration(s.app.controlCycleInterval())*time.Second {
		return nil, nil
	}
	sampledAt := now.Add(-age)
	return &cycles[0].TotalCPUUsage, &sampledAt
}

func (s *reportSource) CurrentUsers(ctx context.Context) ([]reportapi.CurrentUser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	samples := s.collector.GetAllUserMetrics()
	classes := make(map[int]string)
	for _, user := range s.state.GetStatus().CPUPointUsers {
		classes[user.UID] = user.ConfiguredClass
	}
	users := make([]reportapi.CurrentUser, 0, len(samples))
	for uid, sample := range samples {
		if sample == nil {
			continue
		}
		limits := s.state.GetUserLimitState(uid, sample.Username)
		ioKnown := sample.IOUnavailableProcesses == 0
		users = append(users, reportapi.CurrentUser{
			UID:      uid,
			Username: sample.Username,
			// A new process has no CPU interval yet, but the others still measure
			// the user. Usage is unknown when no process has a current interval, as
			// on the first read after the report was left closed.
			CPUPercent:   knownIf(sample.CPUUnavailableProcesses < sample.ProcessCount, sample.CPUUsage),
			MemoryBytes:  knownIf(sample.MemoryUnavailableProcesses == 0, sample.MemoryUsage),
			Processes:    &sample.ProcessCount,
			IOReadBytes:  knownIf(ioKnown, sample.IOReadBytes),
			IOWriteBytes: knownIf(ioKnown, sample.IOWriteBytes),
			IOReadCalls:  knownIf(ioKnown, sample.IOReadOps),
			IOWriteCalls: knownIf(ioKnown, sample.IOWriteOps),

			CPU:            reportapi.LimitState{Eligible: limits.EligibleForCPU, Requested: limits.CPULimitRequested, Active: limits.CPULimitActive},
			RAM:            reportapi.LimitState{Eligible: limits.EligibleForRAM, Requested: limits.RAMLimitRequested, Active: limits.RAMLimitActive},
			IO:             reportapi.LimitState{Eligible: limits.EligibleForIO, Requested: limits.IOLimitRequested, Active: limits.IOLimitActive},
			CPUPointsClass: classes[uid],
		})
	}
	slices.SortFunc(users, func(left, right reportapi.CurrentUser) int { return cmp.Compare(left.UID, right.UID) })
	return users, nil
}

// knownIf returns nil, the report's unknown value, unless known.
func knownIf[T any](known bool, value T) *T {
	if !known {
		return nil
	}
	return &value
}

// zoneName names the zone for a process on the same host. Go calls the zone
// that it read from the host link "Local", so the link supplies the real name.
func zoneName(zone *time.Location, link string) string {
	if name := zone.String(); name != "Local" {
		return name
	}
	if target, err := os.Readlink(link); err == nil {
		if _, name, found := strings.Cut(target, "/zoneinfo/"); found && name != "" {
			return name
		}
	}
	return "UTC" + time.Now().In(zone).Format("-07:00")
}
