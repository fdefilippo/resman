package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

var errUnknownUser = errors.New("the user was never recorded and has no process now")

// userSeries are the metrics of a user over time, in the order of the CSV columns.
var userSeries = []struct {
	metric reportapi.SeriesMetric
	name   string  // In a chart.
	column string  // In the CSV file.
	factor float64 // To the unit of that column.
}{
	{reportapi.MetricCPUPercent, "CPU", "cpu_average_cores", 0.01},
	{reportapi.MetricMemoryBytes, "Memory", "memory_average_bytes", 1},
	{reportapi.MetricProcesses, "Processes", "processes_average", 1},
	{reportapi.MetricCPULimited, "CPU limit", "cpu_limit_active_percent", 100},
	{reportapi.MetricRAMLimited, "Memory limit", "memory_limit_active_percent", 100},
	{reportapi.MetricIOLimited, "I/O limit", "io_limit_active_percent", 100},
}

// userReport is what the daemon knows about one user.
type userReport struct {
	uid        int
	current    *reportapi.CurrentUser // Nil when no process of the user is observed now.
	currentErr error                  // Why the current state is unknown.
	historyErr error                  // Why there is no history. The rest is then unset.
	covered    reportapi.Range
	bucket     time.Duration
	points     [][]reportapi.Point // By index in userSeries.
}

// recorded reports whether the user has samples in the period.
func (u userReport) recorded() bool {
	return slices.ContainsFunc(u.points, func(points []reportapi.Point) bool { return len(points) > 0 })
}

// readUser asks for one user, one request after another. It fails with errUnknownUser if
// the daemon has neither a process of the UID now nor a sample in the longest period.
func (s *server) readUser(ctx context.Context, q inquiry, uid int) (userReport, error) {
	report := userReport{uid: uid}
	if q.latest.err != nil {
		return report, q.latest.err
	}
	users, err := s.API.CurrentUsers(ctx)
	report.currentErr = err
	if i := slices.IndexFunc(users, func(user reportapi.CurrentUser) bool { return user.UID == uid }); i >= 0 {
		report.current = &users[i]
	}
	if report.historyErr = q.latest.historyError(); report.historyErr == nil {
		report.historyErr = s.readUserSeries(ctx, q.period, &report)
	}
	switch {
	case report.current != nil || report.currentErr != nil || report.recorded():
	case errors.Is(report.historyErr, reportapi.ErrHistoryDisabled):
		return report, errUnknownUser
	case report.historyErr == nil:
		// The longest period tells a user without samples in this one from no user.
		ever, err := s.API.UserSeries(ctx, []int{uid}, reportapi.MetricProcesses, q.now.Add(-reportapi.MaxHistoryRange), q.now)
		if err != nil {
			report.historyErr = err
		} else if len(ever.Users[uid].Points) == 0 {
			return report, errUnknownUser
		}
	}
	return report, nil
}

func (s *server) readUserSeries(ctx context.Context, period Period, report *userReport) error {
	points := make([][]reportapi.Point, len(userSeries))
	for i, series := range userSeries {
		answer, err := s.API.UserSeries(ctx, []int{report.uid}, series.metric, period.Start, period.End)
		if err != nil {
			return err
		}
		one := answer.Users[report.uid]
		if i > 0 && one.Bucket != report.bucket {
			return fmt.Errorf("%w: old samples were compacted between two requests", reportapi.ErrHistoryUnavailable)
		}
		points[i], report.bucket, report.covered = one.Points, one.Bucket, answer.Range
	}
	report.points = points
	return nil
}

// total adds up the points of one metric.
func total(points []reportapi.Point) reportapi.Aggregate {
	var sum reportapi.Aggregate
	for _, point := range points {
		value := point.Value
		sum.Samples += value.Samples
		sum.Known += value.Known
		sum.Sum = combined(sum.Sum, value.Sum, func(a, b float64) float64 { return a + b })
		sum.Min = combined(sum.Min, value.Min, func(a, b float64) float64 { return min(a, b) })
		sum.Max = combined(sum.Max, value.Max, func(a, b float64) float64 { return max(a, b) })
	}
	return sum
}

// combined joins two values, of which nil is unknown and does not count.
func combined(a, b *float64, join func(a, b float64) float64) *float64 {
	if a == nil || b == nil {
		return cmp.Or(a, b)
	}
	joined := join(*a, *b)
	return &joined
}

type userView struct {
	layoutView
	Name    string
	Named   bool // If not, the name is just the UID.
	UID     int
	Back    string // The list of all users.
	Period  periodView
	History userHistory
}

type userHistory struct {
	historyPart
	Name     string
	Now      *userNow // Nil when nothing is known about it.
	Totals   []totalView
	Charts   []*chartView
	Notes    []string
	Download download
}

// userNow is the current state of a user.
type userNow struct {
	Message  *message // Why it is unknown. The rest is then empty.
	Observed bool     // If not, the rest is empty.
	Class    string
	Limits   []limitView
	IO       []figure
}

type limitView struct {
	Name                        string
	Eligible, Requested, Active bool
}

type figure struct{ Name, Value string }

type totalView struct{ Name, Value, Detail, Samples string }

// user is the page of one user, and with the suffix .csv the file of its charts. A
// pattern of http.ServeMux cannot hold that suffix.
func (s *server) user(w http.ResponseWriter, r *http.Request, current session.Session) {
	text, file := strings.CutSuffix(r.PathValue("uid"), ".csv")
	q := s.inquire(r)
	uid, err := strconv.ParseUint(text, 10, 32)
	if err != nil || strconv.FormatUint(uid, 10) != text { // One user has one address.
		s.unknownUser(w, q, current, "This address does not contain a valid UID.")
		return
	}
	if file {
		s.userCSV(w, r, q, current, int(uid))
		return
	}
	s.userPage(w, r, q, current, int(uid))
}

func (s *server) unknownUser(w http.ResponseWriter, q inquiry, current session.Session, reason string) {
	back := "/users"
	if q.periodErr == nil {
		back = address(back, q.period.query())
	}
	s.render(w, http.StatusNotFound, "notice.html", "layout", noticeView{
		layoutView: newLayoutView("/users", "Unknown user", q.latest, current), Message: &message{Text: reason}, Back: back,
	})
}

// neverRecorded tells what was searched for an unknown user.
func neverRecorded(report userReport) string {
	if report.historyErr != nil {
		return fmt.Sprintf("ResMan records no history, and no process of UID %d is observed now.", report.uid)
	}
	return fmt.Sprintf("ResMan has no samples of UID %d in the last %d days, and no process of this user is observed now.", report.uid, reportapi.MaxHistoryRange/(24*time.Hour))
}

func (s *server) userPage(w http.ResponseWriter, r *http.Request, q inquiry, current session.Session, uid int) {
	path, name := "/users/"+strconv.Itoa(uid), "UID "+strconv.Itoa(uid)
	view := userView{UID: uid, Back: "/users", Period: q.periodView(path, nil)}
	if q.periodErr == nil {
		ctx, cancel := context.WithTimeout(r.Context(), reportapi.HistoryTimeout)
		defer cancel()
		report, err := s.readUser(ctx, q, uid)
		if errors.Is(err, errUnknownUser) {
			s.unknownUser(w, q, current, neverRecorded(report))
			return
		}
		if found := s.userName(ctx, q, report); found != "" {
			name, view.Named = found, true
		}
		view.Back = address("/users", q.period.query())
		view.History = s.newUserHistory(q, report, err, name)
	}
	view.layoutView, view.Name = newLayoutView("/users", name, q.latest, current), name
	s.renderSection(w, r, q, "user.html", view, view.History)
}

// nameTimeout bounds the search for a name. The usage of all users can take long, and the
// UID identifies the user as well.
const nameTimeout = 3 * time.Second

// userName returns the name of a user, or "" if it cannot be found soon. Only the usage of
// a period has the names of users without a process.
func (s *server) userName(ctx context.Context, q inquiry, report userReport) string {
	if report.current != nil {
		return report.current.Username
	}
	if !report.recorded() {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, nameTimeout)
	defer cancel()
	usage, err := s.API.Usage(ctx, q.period.Start, q.period.End)
	if err != nil {
		s.historyMessage("user name", err) // It logs the error. The page shows the UID.
		return ""
	}
	for _, user := range usage.Users {
		if user.UID == report.uid {
			return user.Username
		}
	}
	return ""
}

func (s *server) newUserHistory(q inquiry, report userReport, err error, name string) userHistory {
	path := "/users/" + strconv.Itoa(report.uid)
	view := userHistory{historyPart: newHistoryPart(address(path, q.period.query()), q.latest, q.period, q.now, q.zone), Name: name}
	if err != nil { // From the status, so the part has its message.
		return view
	}
	view.Now = newUserNow(report.current)
	if report.currentErr != nil {
		s.historyMessage("current users", report.currentErr) // It logs the error.
		view.Now = &userNow{Message: &message{Problem: true, Title: "The current state cannot be read now", Text: "The limits and I/O counters of this user are unknown. The log of resman-report has the reason."}}
	}
	switch {
	case view.Message != nil: // There is no history at all.
		return view
	case report.historyErr != nil:
		view.fail(s.historyMessage("series", report.historyErr), report.historyErr)
		if report.currentErr != nil && daemonAway(report.historyErr) {
			view.Now = nil // One message is enough.
		}
		return view
	}
	raw, rollup := q.latest.status.RawRetentionDays, q.latest.status.RollupRetentionDays
	if note := q.retentionNote(raw, "Samples older than %d days are kept only as hourly figures: the CPU Points class and the limit values of that time are not available."); note != "" && rollup > raw {
		view.Notes = append(view.Notes, note)
	}
	if note := q.retentionNote(rollup, "Samples older than %d days are not kept."); note != "" {
		view.Notes = append(view.Notes, note)
	}
	if !report.recorded() {
		view.Message = &message{Title: "No samples of this user in this period", Text: "ResMan did not record this user then. That does not tell whether the user was absent or ResMan was not running."}
		return view
	}
	view.Range = formatRange(report.covered, q.zone)
	view.Totals = userTotals(report)
	charts, err := userCharts(report, q.zone)
	if err != nil {
		view.fail(s.historyMessage("chart", err), err)
		return view
	}
	view.Charts, view.Download = charts, download{URL: address(path+".csv", q.period.query())}
	return view
}

func newUserNow(user *reportapi.CurrentUser) *userNow {
	if user == nil {
		return &userNow{}
	}
	limit := func(name string, state reportapi.LimitState) limitView {
		return limitView{Name: name, Eligible: state.Eligible, Requested: state.Requested, Active: state.Active}
	}
	size := func(bytes *uint64) string {
		if bytes == nil {
			return unknown
		}
		value := float64(*bytes)
		return formatBytes(&value)
	}
	calls := func(count *uint64) string {
		if count == nil {
			return unknown
		}
		return formatCount(*count)
	}
	return &userNow{
		Observed: true,
		Class:    cmp.Or(strings.ReplaceAll(user.CPUPointsClass, "_", " "), unknown),
		Limits:   []limitView{limit("CPU", user.CPU), limit("Memory", user.RAM), limit("I/O", user.IO)},
		IO: []figure{
			{"Read", size(user.IOReadBytes)}, {"Written", size(user.IOWriteBytes)},
			{"Read calls", calls(user.IOReadCalls)}, {"Write calls", calls(user.IOWriteCalls)},
		},
	}
}

// userTotals summarises the whole period.
func userTotals(report userReport) []totalView {
	views := make([]totalView, len(userSeries))
	for i, series := range userSeries {
		sum := total(report.points[i])
		view := totalView{Name: series.name + " active", Value: formatShare(sum.Average()), Detail: "of the known samples", Samples: formatKnown(sum) + " samples known"}
		switch series.metric {
		case reportapi.MetricCPUPercent:
			view.Name, view.Value, view.Detail = "CPU average, cores", formatCores(sum.Average()), "highest "+formatCores(sum.Max)
		case reportapi.MetricMemoryBytes:
			view.Name, view.Value, view.Detail = "Memory average", formatBytes(sum.Average()), "highest "+formatBytes(sum.Max)
		case reportapi.MetricProcesses:
			view.Name, view.Value, view.Detail = "Processes average", formatNumber(sum.Average()), "highest "+formatUnknown(sum.Max, func(v float64) string { return strconv.FormatFloat(v, 'f', 0, 64) })
		}
		views[i] = view
	}
	return views
}

// userCharts draws CPU, memory, processes and active limits apart, because they have
// different units.
func userCharts(report userReport, zone *time.Location) ([]*chartView, error) {
	memoryUnit, memoryFactor := "MiB", 1.0/(1<<20)
	if highest := total(report.points[1]).Max; highest != nil && *highest >= 1<<30 {
		memoryUnit, memoryFactor = "GiB", 1.0/(1<<30)
	}
	var views []*chartView
	for _, chart := range []struct {
		id, title, unit string
		first, last     int // Of userSeries.
		factor          float64
	}{
		{"user-cpu", "CPU", "cores", 0, 0, 0.01},
		{"user-memory", "Memory", memoryUnit, 1, 1, memoryFactor},
		{"user-processes", "Processes", "count", 2, 2, 1},
		{"user-limits", "Active limits", "% of known samples", 3, 5, 100},
	} {
		var series []ChartSeries
		for i := chart.first; i <= chart.last; i++ {
			// A user has the same colour as on the other pages. Limits are not users.
			key := i - chart.first
			if chart.first == chart.last {
				key = report.uid
			}
			series = append(series, ChartSeries{Name: userSeries[i].name, Key: key, Points: scalePoints(report.points[i], chart.factor)})
		}
		if _, _, found := pointBounds(series); !found {
			continue // Its samples were removed since the other requests.
		}
		view, err := newChartView(chart.id, chart.title, chart.unit, spanSeries(series, report.bucket, report.covered), report.bucket, zone, formatNumber)
		if err != nil {
			return nil, err
		}
		view.Nested = true
		views = append(views, view)
	}
	return views, nil
}

// userCSV sends the figures of all charts of a user, which share their intervals.
func (s *server) userCSV(w http.ResponseWriter, r *http.Request, q inquiry, current session.Session, uid int) {
	path := "/users/" + strconv.Itoa(uid)
	if err := q.err(); err != nil {
		s.refuseCSV(w, q, current, path, "", err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), reportapi.HistoryTimeout)
	defer cancel()
	report, err := s.readUser(ctx, q, uid)
	if errors.Is(err, errUnknownUser) {
		s.unknownUser(w, q, current, neverRecorded(report))
		return
	}
	if report.currentErr != nil {
		s.historyMessage("current users", report.currentErr) // It logs the error. The file has no current state.
	}
	if err == nil {
		err = report.historyErr
	}
	if err != nil {
		s.refuseCSV(w, q, current, path, "series", err)
		return
	}
	file := csvFile{page: "user-" + strconv.Itoa(uid), header: []string{"interval_start"}}
	series := make([]ChartSeries, len(userSeries))
	for i, one := range userSeries {
		file.header = append(file.header, one.column)
		series[i] = ChartSeries{Name: one.name, Key: i, Points: scalePoints(report.points[i], one.factor)}
	}
	if report.recorded() {
		grid, err := newChartGrid(spanSeries(series, report.bucket, report.covered), report.bucket)
		if err != nil {
			s.refuseCSV(w, q, current, path, "chart", err)
			return
		}
		for i, at := range grid.times {
			row := []string{csvTime(at, q.zone)}
			for j, one := range userSeries {
				decimals := 3
				if one.metric == reportapi.MetricMemoryBytes {
					decimals = 0
				}
				row = append(row, csvNumber(grid.values[j][i], 1, decimals))
			}
			file.rows = append(file.rows, row)
		}
	}
	s.sendCSV(w, r, q, current, file)
}
