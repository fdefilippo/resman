package reportapi

import (
	"slices"
	"time"
)

// Routes that read the metrics database. Times are RFC 3339 in UTC. The daemon
// rounds start and end down to the minute, except for decisions, and answers with
// the range it used. A parameter that a route does not name is refused.
const (
	PathUsage     = "/v1/usage"     // start, end
	PathSeries    = "/v1/series"    // uid (one to MaxSeriesUsers times), metric, start, end
	PathHostCPU   = "/v1/host-cpu"  // start, end
	PathDecisions = "/v1/decisions" // start, end, limit
	PathProcesses = "/v1/processes" // min_runtime (optional Go duration), limit
)

const (
	// MaxHistoryRange bounds the time between start and end: 366 days, of which one can
	// have 25 hours.
	MaxHistoryRange = 366*24*time.Hour + time.Hour
	// MaxRows bounds the users, decisions or processes of one response.
	MaxRows = 1000
	// MaxRankedUsers bounds the highest CPU averages in a usage response.
	MaxRankedUsers = 3
	// MaxSeriesUsers bounds the users of one series request.
	MaxSeriesUsers = 10
	// HistoryTimeout bounds one history request on both sides. It exceeds the
	// longest database query.
	HistoryTimeout = 40 * time.Second
)

// HistoryState tells why history can or cannot be read.
type HistoryState string

const (
	// HistoryDisabled means that METRICS_DB_ENABLED was false when the daemon started.
	HistoryDisabled HistoryState = "disabled"
	// HistoryAvailable means that the metrics database is open for reading.
	HistoryAvailable HistoryState = "available"
	// HistoryUnavailable means that METRICS_DB_ENABLED was true but the metrics
	// database could not be opened.
	HistoryUnavailable HistoryState = "unavailable"
)

// SeriesMetric names a per-user metric that UserSeries can return.
type SeriesMetric string

const (
	MetricCPUPercent  SeriesMetric = "cpu_usage_percent" // Relative to one core.
	MetricMemoryBytes SeriesMetric = "memory_usage_bytes"
	MetricProcesses   SeriesMetric = "process_count"
	// The limit metrics are 1 in a sample with the limit in force and 0 otherwise.
	MetricCPULimited SeriesMetric = "cpu_limit_active"
	MetricRAMLimited SeriesMetric = "ram_limit_active"
	MetricIOLimited  SeriesMetric = "io_limit_active"
)

// SeriesMetrics returns every metric that UserSeries accepts.
func SeriesMetrics() []SeriesMetric {
	return []SeriesMetric{MetricCPUPercent, MetricMemoryBytes, MetricProcesses, MetricCPULimited, MetricRAMLimited, MetricIOLimited}
}

// Range is the time range that a response covers. It excludes End.
type Range struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// Aggregate summarises samples of one metric. Samples counts recorded rows and
// Known those with a value; Sum, Min and Max are null when no value is known. It
// is weighted by sample and does not measure time coverage.
type Aggregate struct {
	Samples int64    `json:"samples"`
	Known   int64    `json:"known"`
	Sum     *float64 `json:"sum"`
	Min     *float64 `json:"min"`
	Max     *float64 `json:"max"`
}

// Average returns the mean of the known samples, or nil when none is known.
func (a Aggregate) Average() *float64 {
	if a.Known == 0 || a.Sum == nil {
		return nil
	}
	average := *a.Sum / float64(a.Known)
	return &average
}

// Usage lists the users recorded in a range, largest CPU sum first.
type Usage struct {
	Range
	// TotalUsers counts the users recorded. Truncated is true when it exceeds
	// MaxRows, and Users then holds only the first MaxRows.
	TotalUsers int         `json:"total_users"`
	Truncated  bool        `json:"truncated"`
	Users      []UserUsage `json:"users"`
	// When truncated, include the highest averages from the entire range.
	TopCPU CPURanking `json:"top_cpu,omitempty"`
}

// CPUAverage identifies a user with a known mean CPU percentage.
type CPUAverage struct {
	UID      int     `json:"uid"`
	Username string  `json:"username"`
	Percent  float64 `json:"percent"`
}

// CPURanking holds the three highest sample-weighted averages, ties by UID.
type CPURanking []CPUAverage

// Consider adds one aggregate per UID without retaining the whole population.
func (r *CPURanking) Consider(uid int, username string, cpu Aggregate) {
	mean := cpu.Average()
	if mean == nil {
		return
	}
	i := 0
	for i < len(*r) {
		other := (*r)[i]
		if *mean > other.Percent || (*mean == other.Percent && uid < other.UID) {
			break
		}
		i++
	}
	if i < MaxRankedUsers {
		ranked := slices.Insert(*r, i, CPUAverage{UID: uid, Username: username, Percent: *mean})
		*r = ranked[:min(MaxRankedUsers, len(ranked))]
	}
}

// HighestCPU uses the daemon's full-population ranking for a truncated list.
func (u Usage) HighestCPU() CPURanking {
	if u.Truncated {
		return u.TopCPU
	}
	var ranked CPURanking
	for _, user := range u.Users {
		ranked.Consider(user.UID, user.Username, user.CPUPercent)
	}
	return ranked
}

// UserUsage summarises one user under the most recent name. Old samples are kept
// as whole hours, so it can include some from less than an hour outside the range.
type UserUsage struct {
	UID         int       `json:"uid"`
	Username    string    `json:"username"`
	CPUPercent  Aggregate `json:"cpu_percent"` // Relative to one core.
	MemoryBytes Aggregate `json:"memory_bytes"`
	Processes   Aggregate `json:"processes"`
	// The average of a limit is the share of samples with the limit in force.
	CPULimited Aggregate `json:"cpu_limited"`
	RAMLimited Aggregate `json:"ram_limited"`
	IOLimited  Aggregate `json:"io_limited"`
}

// Point is the aggregate of one bucket that contains samples.
type Point struct {
	Start time.Time `json:"start"`
	Value Aggregate `json:"value"`
}

// Series holds points in time order. A bucket without samples has no point.
type Series struct {
	Bucket time.Duration `json:"bucket_ns"`
	Points []Point       `json:"points"`
}

// UserSeries holds one series for each requested UID. It is empty for a user who
// was not recorded.
type UserSeries struct {
	Range
	Users map[int]Series `json:"users"`
}

// HostCPU holds the share of all cores in use, 0 to 100.
type HostCPU struct {
	Range
	Series Series `json:"series"`
}

// Decisions lists the latest decisions of the control cycles that finished in a range,
// oldest first.
type Decisions struct {
	Range
	// LimitReached is true when the range has older cycles that the response leaves out.
	LimitReached bool       `json:"limit_reached"`
	Decisions    []Decision `json:"decisions"`
}

// Decision is a series of consecutive terminal control cycles of one session with the same
// decision, reason and result. Figures within a reason can differ. Cycles and
// FirstFinishedAt describe the series, all other fields its latest cycle.
type Decision struct {
	Cycles          int       `json:"cycles"`
	FirstFinishedAt time.Time `json:"first_finished_at"` // Within the range.

	SessionID  string    `json:"session_id"` // With CycleID, identifies the cycle across restarts.
	CycleID    int64     `json:"cycle_id"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	DurationMs int64     `json:"duration_ms"`
	Trigger    string    `json:"trigger"`

	Outcome     string `json:"outcome"` // success, degraded, failed, cancelled or suspended
	FailedStage string `json:"failed_stage"`
	FailureKind string `json:"failure_kind"`
	// FailureCause has the codes of what went wrong, separated by commas. It is empty for
	// other outcomes and for cycles of a ResMan that did not record it.
	FailureCause string `json:"failure_cause"`
	Decision     string `json:"decision"`
	Reason       string `json:"reason"`

	// What the cycle asked for, what was applied, and why they differ.
	EnforcementMode string `json:"enforcement_mode"`
	RequestedIntent string `json:"requested_intent"`
	AppliedAction   string `json:"applied_action"`
	BlockReason     string `json:"block_reason"`

	HostCPUPercent *float64 `json:"host_cpu_percent"` // Share of all cores, 0 to 100.
	// EligibleCPUPercent sums the users whom policy may limit, relative to one core.
	EligibleCPUPercent *float64 `json:"eligible_cpu_percent"`
	ObservedUsers      *int     `json:"observed_users"`
	CPULimitedUsers    int      `json:"cpu_limited_users"`
	CPULimitsActive    bool     `json:"cpu_limits_active"`
}

// ProcessQuery selects sampled processes.
type ProcessQuery struct {
	MinRuntime time.Duration // Zero includes processes of unknown runtime.
	Limit      int           // 1 to MaxRows.
}

// Processes lists sampled processes, last seen first.
type Processes struct {
	// LimitReached is true when the response holds as many rows as requested, so
	// further processes can exist.
	LimitReached bool      `json:"limit_reached"`
	Processes    []Process `json:"processes"`
}

// Process summarises the sampled activity of one process. It never states that the
// process is still running. Averages cover only the sampled intervals; GapCount
// counts the interruptions between them.
type Process struct {
	BootID            string    `json:"boot_id"` // With PID and StartTicks, survives PID reuse.
	PID               int       `json:"pid"`
	StartTicks        string    `json:"start_ticks"`
	UID               int       `json:"uid"`
	Executable        *string   `json:"executable"`
	ExecutableChanges uint64    `json:"executable_changes"`
	FirstObservedAt   time.Time `json:"first_observed_at"`
	ActivitySince     time.Time `json:"activity_since"` // Start of the averages.
	LastSeenAt        time.Time `json:"last_seen_at"`
	RuntimeSeconds    *float64  `json:"runtime_seconds"`
	Samples           uint64    `json:"samples"`
	GapCount          uint64    `json:"gap_count"`

	AverageCPUPercent    *float64 `json:"average_cpu_percent"` // Relative to one core.
	CPUCoveredSeconds    float64  `json:"cpu_covered_seconds"`
	MemorySource         string   `json:"memory_source"` // pss, rss or unknown
	MemoryBytes          *uint64  `json:"memory_bytes"`
	AverageMemoryBytes   *float64 `json:"average_memory_bytes"`
	MemoryCoveredSeconds float64  `json:"memory_covered_seconds"`
}
