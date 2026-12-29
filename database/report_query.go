package database

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fdefilippo/resman/internal/controlhistory"
	"github.com/fdefilippo/resman/internal/metricrollup"
	"github.com/fdefilippo/resman/internal/processactivity"
)

const (
	maxReportRange  = 366*24*time.Hour + time.Hour // One of the days can have 25 hours.
	maxReportPoints = 300
	// maxDecisionCycles bounds the control cycles that one request for decisions reads. It
	// covers thirty days, the default retention, at the default interval of 30 seconds.
	maxDecisionCycles = 100_000
)

// Aggregate summarises samples of one metric. Samples counts recorded rows and Known
// those with a value; Sum, Min and Max are nil when no value is known. It is weighted
// by sample and does not measure time coverage.
type Aggregate struct {
	Samples, Known int64
	Sum, Min, Max  *float64
}

// Average returns the mean of the known samples, or nil when none is known.
func (a Aggregate) Average() *float64 {
	if a.Known == 0 || a.Sum == nil {
		return nil
	}
	average := *a.Sum / float64(a.Known)
	return &average
}

func (a *Aggregate) add(b Aggregate) {
	a.Samples += b.Samples
	a.Known += b.Known
	a.Sum = combineKnown(a.Sum, b.Sum, func(x, y float64) float64 { return x + y })
	a.Min = combineKnown(a.Min, b.Min, func(x, y float64) float64 { return min(x, y) })
	a.Max = combineKnown(a.Max, b.Max, func(x, y float64) float64 { return max(x, y) })
}

func combineKnown(a, b *float64, combine func(x, y float64) float64) *float64 {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	value := combine(*a, *b)
	return &value
}

// scanTargets lists the destinations of the columns samples, known, sum, min and max.
func (a *Aggregate) scanTargets() []any {
	return []any{&a.Samples, &a.Known, &a.Sum, &a.Min, &a.Max}
}

// UserUsage summarises one UID over a range under its most recent name.
type UserUsage struct {
	UID                                                                   int
	Username                                                              string
	lastSample                                                            time.Time // It decides the name.
	CPUPercent, MemoryBytes, Processes, CPULimited, RAMLimited, IOLimited Aggregate
}

// SeriesMetric names a User metric of metricrollup that UserUsage lists.
type SeriesMetric string

// Point is the aggregate of one non-empty bucket.
type Point struct {
	Start time.Time
	Value Aggregate
}

// Series holds points in time order. A bucket without samples has no point.
type Series struct {
	Bucket time.Duration
	Points []Point
}

// reportUserMetrics is the metric inventory of UserUsage, and so of UserSeries.
var reportUserMetrics = []struct {
	metric metricrollup.Metric
	field  func(*UserUsage) *Aggregate
}{
	{metricrollup.CPUUsagePercent, func(u *UserUsage) *Aggregate { return &u.CPUPercent }},
	{metricrollup.MemoryUsageBytes, func(u *UserUsage) *Aggregate { return &u.MemoryBytes }},
	{metricrollup.ProcessCount, func(u *UserUsage) *Aggregate { return &u.Processes }},
	{metricrollup.CPULimitActive, func(u *UserUsage) *Aggregate { return &u.CPULimited }},
	{metricrollup.RAMLimitActive, func(u *UserUsage) *Aggregate { return &u.RAMLimited }},
	{metricrollup.IOLimitActive, func(u *UserUsage) *Aggregate { return &u.IOLimited }},
}

func isReportUserMetric(metric metricrollup.Metric) bool {
	for _, candidate := range reportUserMetrics {
		if candidate.metric == metric {
			return true
		}
	}
	return false
}

// rawAggregate returns the aggregate columns of a raw user metric, computed as
// compaction computes them. The column comes from a fixed inventory, never from input.
func rawAggregate(metric metricrollup.Metric) (string, error) {
	for _, candidate := range userRollupMetrics {
		if candidate.metric == metric {
			return fmt.Sprintf("COUNT(*),COUNT(%[1]s),SUM(CAST(%[1]s AS REAL)),MIN(%[1]s),MAX(%[1]s)", candidate.column), nil
		}
	}
	return "", fmt.Errorf("metric %q has no raw column", metric)
}

const rollupAggregate = "SUM(samples),SUM(known_samples),SUM(value_sum),MIN(value_min),MAX(value_max)"

func validateReportRange(start, end time.Time) error {
	if start.IsZero() || end.IsZero() || !start.Before(end) {
		return fmt.Errorf("report time range must be increasing and explicit")
	}
	if end.Sub(start) > maxReportRange {
		return fmt.Errorf("report time range exceeds %d days", maxReportRange/(24*time.Hour))
	}
	return nil
}

// eachRow scans every row of a query with scan.
func eachRow(ctx context.Context, q rowQuerier, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// UserUsage aggregates every user recorded in [start, end), largest CPU sum first, then
// by UID. Rollup hours that overlap the range are included whole. Its cost grows with the
// number of users, so on a file database it has a longer deadline than other queries.
func (r *ReportReader) UserUsage(ctx context.Context, start, end time.Time) ([]UserUsage, error) {
	if err := validateReportRange(start, end); err != nil {
		return nil, err
	}
	users := make(usageByUID)
	err := r.snapshot(ctx, r.usageTimeout, func(ctx context.Context, q rowQuerier) error {
		if err := users.addRaw(ctx, q, start, end); err != nil {
			return err
		}
		return users.addRollups(ctx, q, start, end)
	})
	if err != nil {
		return nil, fmt.Errorf("query user usage: %w", err)
	}
	usage := make([]UserUsage, 0, len(users))
	for _, user := range users {
		usage = append(usage, *user)
	}
	slices.SortFunc(usage, func(a, b UserUsage) int {
		return cmp.Or(compareKnownDescending(a.CPUPercent.Sum, b.CPUPercent.Sum), cmp.Compare(a.UID, b.UID))
	})
	return usage, nil
}

// compareKnownDescending orders larger values first and unknown values last.
func compareKnownDescending(a, b *float64) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	return cmp.Compare(*b, *a)
}

type usageByUID map[int]*UserUsage

// user returns the record of a UID. The name with the latest sample wins.
func (u usageByUID) user(uid int, username, last string) (*UserUsage, error) {
	lastSample, err := parseSampleTimestamp(last)
	if err != nil {
		return nil, err
	}
	user, ok := u[uid]
	if !ok {
		user = &UserUsage{UID: uid, Username: username, lastSample: lastSample}
		u[uid] = user
		return user, nil
	}
	if lastSample.After(user.lastSample) {
		user.lastSample, user.Username = lastSample, username
	}
	return user, nil
}

// addRaw reads the raw rows of every user in one statement. Grouping sorts every row of
// the range, so the sorted rows carry only numbers: the latest name of each user
// and its time come from the (uid, timestamp) index.
func (u usageByUID) addRaw(ctx context.Context, q rowQuerier, start, end time.Time) error {
	const latest = "(SELECT %s FROM user_metrics AS latest WHERE latest.uid=user_metrics.uid AND latest.timestamp>=?1 AND latest.timestamp<?2 ORDER BY latest.timestamp DESC,latest.id DESC LIMIT 1)"
	columns := []string{
		"uid",
		fmt.Sprintf(latest, "username"),
		fmt.Sprintf(latest, "CAST(timestamp AS TEXT)"),
	}
	for _, metric := range reportUserMetrics {
		aggregate, err := rawAggregate(metric.metric)
		if err != nil {
			return err
		}
		columns = append(columns, aggregate)
	}
	query := "SELECT " + strings.Join(columns, ",") + " FROM user_metrics WHERE timestamp>=?1 AND timestamp<?2 GROUP BY uid"
	err := eachRow(ctx, q, query, []any{start.UTC(), end.UTC()}, func(rows *sql.Rows) error {
		var uid int
		var username, last string
		values := make([]Aggregate, len(reportUserMetrics))
		targets := []any{&uid, &username, &last}
		for i := range values {
			targets = append(targets, values[i].scanTargets()...)
		}
		if err := rows.Scan(targets...); err != nil {
			return err
		}
		user, err := u.user(uid, username, last)
		if err != nil {
			return err
		}
		for i, metric := range reportUserMetrics {
			metric.field(user).add(values[i])
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("aggregate raw rows: %w", err)
	}
	return nil
}

// addRollups adds the compacted hours of every user in one statement. Compaction deletes
// the raw rows it consumes in the same transaction, so the two sources never overlap,
// even inside the hour that contains the retention cutoff. The unary plus on scope keeps
// the planner on the hour index, so a short range does not read every rollup.
func (u usageByUID) addRollups(ctx context.Context, q rowQuerier, start, end time.Time) error {
	first, last := rollupHourBounds(start, end)
	args := []any{first, last}
	for _, metric := range reportUserMetrics {
		args = append(args, metric.metric)
	}
	query := "SELECT uid,username,metric,MAX(last_sample_at)," + rollupAggregate +
		" FROM metric_rollups WHERE +scope='user' AND hour_start>=? AND hour_start<? AND metric IN (" + placeholders(len(reportUserMetrics)) + ") GROUP BY uid,username,metric"
	err := eachRow(ctx, q, query, args, func(rows *sql.Rows) error {
		var uid int
		var username, last string
		var name metricrollup.Metric
		var value Aggregate
		if err := rows.Scan(append([]any{&uid, &username, &name, &last}, value.scanTargets()...)...); err != nil {
			return err
		}
		user, err := u.user(uid, username, last)
		if err != nil {
			return err
		}
		for _, metric := range reportUserMetrics {
			if metric.metric == name {
				metric.field(user).add(value)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("aggregate rollups: %w", err)
	}
	return nil
}

func placeholders(count int) string {
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}

// buckets divides a range into at most maxReportPoints intervals of equal width.
type buckets struct {
	origin time.Time
	width  time.Duration
}

// newBuckets aligns the first bucket to a whole unit at or before start, and rounds the
// width up to a multiple of unit.
func newBuckets(start, end time.Time, unit time.Duration) buckets {
	origin := start.UTC().Truncate(unit)
	step := maxReportPoints * unit
	return buckets{origin: origin, width: (end.Sub(origin) + step - 1) / step * unit}
}

// index returns the SQL expression of a row's bucket number and its arguments. SQLite
// truncates fractional seconds here, so a row never moves to the next bucket.
func (b buckets) index(column string) (string, []any) {
	return "(unixepoch(" + column + ")-?)/?", []any{b.origin.Unix(), int64(b.width / time.Second)}
}

func (b buckets) start(index int64) time.Time {
	return b.origin.Add(time.Duration(index) * b.width)
}

// UserSeries aggregates one metric of each UID over [start, end). Every requested UID has
// a series, which is empty when the user was not recorded.
func (r *ReportReader) UserSeries(ctx context.Context, uids []int, metric SeriesMetric, start, end time.Time) (map[int]Series, error) {
	if err := validateReportRange(start, end); err != nil {
		return nil, err
	}
	if !isReportUserMetric(metricrollup.Metric(metric)) {
		return nil, fmt.Errorf("unknown report metric %q", metric)
	}
	aggregate, err := rawAggregate(metricrollup.Metric(metric))
	if err != nil {
		return nil, err
	}
	result := make(map[int]Series, len(uids))
	if len(uids) == 0 {
		return result, nil
	}
	err = r.snapshot(ctx, r.timeout, func(ctx context.Context, q rowQuerier) error {
		unit, err := seriesUnit(ctx, q, start, end)
		if err != nil {
			return err
		}
		b := newBuckets(start, end, unit)
		var args []any
		users := func() string {
			for _, uid := range uids {
				args = append(args, uid)
			}
			return "uid IN (" + placeholders(len(uids)) + ")"
		}
		index, indexArgs := b.index("timestamp")
		args = append(args, indexArgs...)
		query := "SELECT uid," + index + " AS bucket," + aggregate + " FROM user_metrics WHERE " + users() + " AND timestamp>=? AND timestamp<? GROUP BY uid,bucket"
		args = append(args, start.UTC(), end.UTC())

		index, indexArgs = b.index("hour_start")
		args = append(args, indexArgs...)
		query += " UNION ALL SELECT uid," + index + " AS bucket," + rollupAggregate + " FROM metric_rollups WHERE scope='user' AND " + users() + " AND hour_start>=? AND hour_start<? AND metric=? GROUP BY uid,bucket ORDER BY uid,bucket"
		first, last := rollupHourBounds(start, end)
		args = append(args, first, last, metric)

		for _, uid := range uids {
			result[uid] = Series{Bucket: b.width, Points: []Point{}}
		}
		return b.collect(ctx, q, query, args, result)
	})
	if err != nil {
		return nil, fmt.Errorf("query user series: %w", err)
	}
	return result, nil
}

// seriesUnit returns the finest bucket unit the stored data supports: one hour when a
// rollup overlaps the range, one minute otherwise.
func seriesUnit(ctx context.Context, q rowQuerier, start, end time.Time) (time.Duration, error) {
	first, last := rollupHourBounds(start, end)
	var compacted bool
	// The unary plus keeps the planner on the hour index instead of the scope prefix.
	err := eachRow(ctx, q, "SELECT EXISTS(SELECT 1 FROM metric_rollups WHERE +scope='user' AND hour_start>=? AND hour_start<?)",
		[]any{first, last}, func(rows *sql.Rows) error { return rows.Scan(&compacted) })
	if err != nil {
		return 0, fmt.Errorf("find overlapping rollups: %w", err)
	}
	if compacted {
		return time.Hour, nil
	}
	return time.Minute, nil
}

// collect appends rows of the form key, bucket, aggregate to their series. Rows must be
// ordered by key and bucket; those of one bucket are merged.
func (b buckets) collect(ctx context.Context, q rowQuerier, query string, args []any, result map[int]Series) error {
	return eachRow(ctx, q, query, args, func(rows *sql.Rows) error {
		var key int
		var bucket int64
		var value Aggregate
		if err := rows.Scan(append([]any{&key, &bucket}, value.scanTargets()...)...); err != nil {
			return err
		}
		series := result[key]
		at := b.start(bucket)
		if last := len(series.Points) - 1; last >= 0 && series.Points[last].Start.Equal(at) {
			series.Points[last].Value.add(value)
			return nil
		}
		series.Points = append(series.Points, Point{Start: at, Value: value})
		result[key] = series
		return nil
	})
}

// HostCPU aggregates the host CPU use recorded with the control cycles of [start, end).
// A cycle without a host CPU measurement counts as an unknown sample. Control history is
// never compacted, so buckets are whole minutes and end with raw retention.
func (r *ReportReader) HostCPU(ctx context.Context, start, end time.Time) (Series, error) {
	if err := validateReportRange(start, end); err != nil {
		return Series{}, err
	}
	b := newBuckets(start, end, time.Minute)
	index, args := b.index("finished_at")
	first, last := historyBounds(start, end)
	args = append(args, first, last)
	query := `SELECT 0,bucket,COUNT(*),COUNT(cpu),SUM(cpu),MIN(cpu),MAX(cpu) FROM (
		SELECT ` + index + ` AS bucket,
		  CASE WHEN json_extract(payload,'$.host_cpu_usage_available') THEN CAST(json_extract(payload,'$.total_cpu_usage') AS REAL) END AS cpu
		FROM control_history WHERE finished_at>=? AND finished_at<?) GROUP BY bucket ORDER BY bucket`
	result := map[int]Series{0: {Bucket: b.width, Points: []Point{}}}
	err := r.snapshot(ctx, r.timeout, func(ctx context.Context, q rowQuerier) error {
		return b.collect(ctx, q, query, args, result)
	})
	if err != nil {
		return Series{}, fmt.Errorf("query host CPU: %w", err)
	}
	return result[0], nil
}

// Decisions returns the latest runs of control cycles that finished in [start, end), in
// chronological order and bounded by controlhistory.QueryLimit. The result is incomplete
// when the range has older cycles that are in none of the runs.
func (r *ReportReader) Decisions(ctx context.Context, start, end time.Time, limit int) (runs []controlhistory.Run, incomplete bool, err error) {
	return r.decisions(ctx, start, end, limit, maxDecisionCycles)
}

func (r *ReportReader) decisions(ctx context.Context, start, end time.Time, limit, maxCycles int) ([]controlhistory.Run, bool, error) {
	if err := validateReportRange(start, end); err != nil {
		return nil, false, err
	}
	limit = controlhistory.QueryLimit(limit)
	first, last := historyBounds(start, end)
	runs, incomplete := []controlhistory.Run{}, false
	err := r.snapshot(ctx, r.timeout, func(ctx context.Context, q rowQuerier) error {
		cycles := 0
		// One cycle more than allowed tells whether any is left out.
		return scanControlHistory(ctx, q, "WHERE finished_at>=? AND finished_at<?", []any{first, last}, maxCycles+1, func(e controlhistory.Entry) bool {
			cycles++
			repeated := len(runs) > 0 && e.SameState(runs[len(runs)-1].Entry)
			if cycles > maxCycles || !repeated && len(runs) == limit {
				incomplete = true
				return false
			}
			if !repeated {
				runs = append(runs, controlhistory.Run{Entry: e})
			}
			run := &runs[len(runs)-1]
			run.FirstTimestamp = e.Timestamp
			run.Cycles++
			return true
		})
	})
	if err != nil {
		return nil, false, fmt.Errorf("query decisions: %w", err)
	}
	slices.Reverse(runs)
	return runs, incomplete, nil
}

// historyBounds formats a range for columns stored in historyTimeLayout, whose fixed
// width makes text order equal time order.
func historyBounds(start, end time.Time) (string, string) {
	return start.UTC().Format(historyTimeLayout), end.UTC().Format(historyTimeLayout)
}

// Processes returns stored process summaries, last seen first. It refuses ActiveOnly,
// because a stored summary never proves that a process is still running.
func (r *ReportReader) Processes(ctx context.Context, q processactivity.Query) ([]processactivity.Entry, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	if q.ActiveOnly {
		return nil, errors.New("stored process activity cannot select active processes")
	}
	var entries []processactivity.Entry
	err := r.snapshot(ctx, r.timeout, func(ctx context.Context, querier rowQuerier) (err error) {
		entries, err = queryProcessActivity(ctx, querier, q, q.BoundedLimit())
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("query processes: %w", err)
	}
	return entries, nil
}
