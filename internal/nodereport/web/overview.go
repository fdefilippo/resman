package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

const (
	// The live state is read again every liveInterval, or sooner if the daemon needs
	// that to measure CPU use.
	liveInterval    = 30 // Seconds, like the next two.
	minLiveInterval = 5
	// historyInterval is slower because the history needs long queries. Only a page
	// about the last 24 hours reads it again: in the others little changes in the 15
	// minutes that a session without activity lasts.
	historyInterval = 300

	maxLatestDecisions = 10
)

type overviewView struct {
	layoutView
	Period  periodView
	Live    liveView
	History historyView
}

// overview is the first page: the state now, and the history of a period.
func (s *server) overview(w http.ResponseWriter, r *http.Request, current session.Session) {
	latest := s.status.get(r.Context())
	now, zone := s.now(), hostZone(latest.status.TimeZone)
	period, periodErr := ParsePeriod(r.URL.Query(), now, zone)
	view := overviewView{
		layoutView: newLayoutView("/", "Overview", latest, current),
		Period:     newPeriodView("/", period, periodErr, r.URL.Query(), now.In(zone)),
		Live:       newLiveView(latest, now, zone),
	}
	code := http.StatusOK
	if periodErr == nil {
		view.History = s.readHistory(r.Context(), latest, period, now, zone)
	} else {
		code = http.StatusBadRequest
	}
	s.render(w, code, "overview.html", "layout", view)
}

// overviewLive answers the automatic refresh of the live state.
func (s *server) overviewLive(w http.ResponseWriter, r *http.Request, _ session.Session) {
	latest := s.status.get(r.Context())
	s.render(w, http.StatusOK, "overview.html", "live", newLiveView(latest, s.now(), hostZone(latest.status.TimeZone)))
}

// overviewHistory answers the automatic refresh of the history.
func (s *server) overviewHistory(w http.ResponseWriter, r *http.Request, _ session.Session) {
	latest := s.status.get(r.Context())
	now, zone := s.now(), hostZone(latest.status.TimeZone)
	period, err := ParsePeriod(r.URL.Query(), now, zone)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.render(w, http.StatusOK, "overview.html", "history", s.readHistory(r.Context(), latest, period, now, zone))
}

// liveView is the state of the host now.
type liveView struct {
	Refresh int      // Seconds.
	Message *message // If set, nothing else is known.

	Limits []string // One line for each kind of limits in force.
	Mode   string
	Reason string // Why no limits are applied. Empty when they are.
	Sample string
	Zone   string

	CPU, Cores              string
	Memory, MemoryShare     string
	ObservedUsers           string
	LimitedUsers, LimitedBy string
}

// liveRefresh returns the seconds between two looks at the live state. The daemon
// derives CPU use from two observations that are not further apart than maxGap; a
// slower refresh would show it as unknown for ever.
func liveRefresh(maxGap int) int {
	if maxGap <= 0 { // An older daemon does not say it.
		return liveInterval
	}
	return max(minLiveInterval, min(liveInterval, maxGap/2))
}

func newLiveView(latest snapshot, now time.Time, zone *time.Location) liveView {
	status := latest.status
	view := liveView{Refresh: liveRefresh(status.ObservationMaxGapSeconds)}
	if latest.err != nil {
		view.Message = errorMessage(latest.err)
		return view
	}
	limits := func(active bool, since *time.Time, name string) {
		switch {
		case active && since != nil:
			view.Limits = append(view.Limits, name+" active since "+formatRecent(*since, now, zone))
		case active:
			view.Limits = append(view.Limits, name+" active")
		}
	}
	limits(status.CPULimitsActive, status.CPULimitsSince, "CPU limits")
	limits(status.ResourceLimitsActive, status.ResourceLimitsSince, "Memory and I/O limits")

	view.Mode, view.Zone = status.EnforcementMode, zone.String()
	if status.EnforcementMode == "observation_only" {
		view.Reason = status.EnforcementReason
	}
	view.Sample = "no sample yet"
	if !status.SampledAt.IsZero() {
		view.Sample = "sample " + formatAge(now.Sub(status.SampledAt)) + " ago"
	}

	view.CPU = formatUnknown(status.HostCPUPercent, func(v float64) string { return fmt.Sprintf("%.0f %%", v) })
	view.Cores = "cores unknown"
	if status.TotalCores > 0 {
		view.Cores = fmt.Sprintf("%d cores", status.TotalCores)
	}
	view.Memory, view.MemoryShare = formatMemory(status.MemoryUsedMB, status.MemoryTotalMB)
	view.ObservedUsers, view.LimitedUsers = formatCount(status.ObservedUsers), formatCount(status.LimitedUsers)
	view.LimitedBy = fmt.Sprintf("CPU %d · memory %d · I/O %d", status.CPULimitedUsers, status.RAMLimitedUsers, status.IOLimitedUsers)
	return view
}

// formatMemory returns the use of the host memory and a second line.
func formatMemory(usedMB, totalMB *float64) (use, detail string) {
	switch {
	case usedMB != nil && totalMB != nil && *totalMB > 0:
		return fmt.Sprintf("%.1f / %.1f GiB", *usedMB/1024, *totalMB/1024), fmt.Sprintf("%.0f %% used", *usedMB / *totalMB * 100)
	case usedMB != nil:
		return fmt.Sprintf("%.1f GiB", *usedMB/1024), "total unknown"
	case totalMB != nil:
		return unknown, fmt.Sprintf("of %.1f GiB", *totalMB/1024)
	default:
		return unknown, ""
	}
}

// historyView is what the host recorded in a period.
type historyView struct {
	URL     string // Of this part alone.
	Refresh int    // Seconds. Zero for no automatic refresh.
	Message *message

	Title string // Names the period.
	Range string // What the answer covers.
	Read  string

	UsersMessage *message
	Users        []usageRow
	UserNotes    []string

	ChartMessage *message
	Chart        *chartView

	DecisionsMessage *message
	Decisions        []decisionRow
	DecisionNotes    []string
}

type usageRow struct {
	Name                                     string
	CPUAverage, CPUMaximum, Memory, CPULimit string
	Samples                                  string
}

type decisionRow struct {
	Time               string
	Decision, Reason   string
	Activates          bool
	Releases           bool
	Failure            string // Empty after a success.
	Requested, Applied string
	BlockReason        string // Empty when nothing was blocked.
}

// readHistory asks for the history of a period, one request after another: the daemon
// serves only a few at a time, to all browsers together.
func (s *server) readHistory(ctx context.Context, latest snapshot, period Period, now time.Time, zone *time.Location) historyView {
	view := historyView{URL: "/overview/history?" + period.query().Encode(), Title: period.title()}
	if latest.err != nil {
		// The live part explains it. Asking again costs little until ResMan answers.
		view.Refresh = liveInterval
		return view
	}
	switch latest.status.History {
	case reportapi.HistoryAvailable:
	case reportapi.HistoryUnavailable:
		view.Message = databaseClosed()
		return view
	default:
		view.Message = errorMessage(reportapi.ErrHistoryDisabled)
		return view
	}
	if period.Key == defaultPeriod {
		view.Refresh = historyInterval
	}
	view.Read = "Read at " + now.In(zone).Format("15:04") + "."
	if view.Refresh > 0 {
		view.Read = fmt.Sprintf("Read at %s, again every %d minutes.", now.In(zone).Format("15:04"), view.Refresh/60)
	}
	view.Range = formatRange(reportapi.Range{Start: period.Start, End: period.End}, zone)

	ctx, cancel := context.WithTimeout(ctx, reportapi.HistoryTimeout)
	defer cancel()
	usage, err := s.API.Usage(ctx, period.Start, period.End)
	switch {
	case errors.Is(err, reportapi.ErrHistoryDisabled):
		view.Message, view.Refresh = errorMessage(err), 0
		return view
	case errors.Is(err, reportapi.ErrUnreachable) && !errors.Is(err, context.DeadlineExceeded):
		view.Message, view.Refresh = s.historyMessage("usage", err), liveInterval
		return view
	case err != nil:
		view.UsersMessage = s.historyMessage("usage", err)
		if errors.Is(err, reportapi.ErrHistoryTooLarge) {
			view.Refresh = 0 // It would be too large again.
		}
	default:
		view.Range = formatRange(usage.Range, zone)
		s.addUsers(ctx, &view, usage, period, zone)
	}
	if err == nil && beyond(period, now, latest.status.RollupRetentionDays) {
		view.UserNotes = append(view.UserNotes, fmt.Sprintf("Samples older than %d days are not kept.", latest.status.RollupRetentionDays))
	}
	s.addDecisions(ctx, &view, period, now, zone)
	if beyond(period, now, latest.status.RawRetentionDays) {
		view.DecisionNotes = append(view.DecisionNotes, fmt.Sprintf("Decisions older than %d days are not kept.", latest.status.RawRetentionDays))
	}
	return view
}

// beyond reports whether a period begins before a retention of whole days.
func beyond(period Period, now time.Time, days int) bool {
	return now.Sub(period.Start) > time.Duration(days)*24*time.Hour
}

// historyMessage explains a failed history request and logs it, except when only the
// browser has left.
func (s *server) historyMessage(name string, err error) *message {
	if !errors.Is(err, context.Canceled) {
		s.Log.Warn("Report history request failed", "request", name, "error", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		// The daemon has answered its status, so only the history is slow.
		err = reportapi.ErrHistoryUnavailable
	}
	return errorMessage(err)
}

// addUsers fills the table with every user of the answer, and the chart with the first
// ones, which use most CPU.
func (s *server) addUsers(ctx context.Context, view *historyView, usage reportapi.Usage, period Period, zone *time.Location) {
	if len(usage.Users) == 0 {
		view.UsersMessage = &message{Title: "No user was recorded in this period", Text: "Perhaps ResMan was not running, no user that it observes had a process, or the samples are no longer kept."}
		return
	}
	names := displayNames(usage.Users)
	for i, user := range usage.Users {
		view.Users = append(view.Users, usageRow{
			Name:       names[i],
			CPUAverage: formatCores(user.CPUPercent.Average()),
			CPUMaximum: formatCores(user.CPUPercent.Max),
			Memory:     formatBytes(user.MemoryBytes.Average()),
			CPULimit:   formatShare(user.CPULimited.Average()),
			Samples:    formatCount(user.CPUPercent.Known) + " of " + formatCount(user.CPUPercent.Samples),
		})
	}
	if usage.Truncated {
		view.UserNotes = append(view.UserNotes, fmt.Sprintf("Only the first %s of %s users are listed.", formatCount(len(usage.Users)), formatCount(usage.TotalUsers)))
	}

	charted := min(len(usage.Users), maxSeries)
	uids := make([]int, charted)
	for i := range uids {
		uids[i] = usage.Users[i].UID
	}
	answer, err := s.API.UserSeries(ctx, uids, reportapi.MetricCPUPercent, period.Start, period.End)
	if err != nil {
		view.ChartMessage = s.historyMessage("series", err)
		return
	}
	series := make([]ChartSeries, charted)
	var bucket time.Duration
	for i, uid := range uids {
		one := answer.Users[uid]
		bucket = max(bucket, one.Bucket)
		series[i] = ChartSeries{Name: names[i], Key: uid, Points: scalePoints(one.Points, 0.01)}
	}
	if _, _, found := pointBounds(series); !found {
		return // The samples were removed since the first answer.
	}
	chart, err := newChartView("cpu-by-user", "CPU by user", "cores", spanSeries(series, bucket, answer.Range), bucket, zone, formatNumber)
	if err != nil {
		view.ChartMessage = s.historyMessage("chart", err)
		return
	}
	view.Chart = chart
	if len(usage.Users) > charted {
		view.UserNotes = append(view.UserNotes, fmt.Sprintf("The chart shows the %d users with the highest average.", charted))
	}
}

func (s *server) addDecisions(ctx context.Context, view *historyView, period Period, now time.Time, zone *time.Location) {
	answer, err := s.API.Decisions(ctx, period.Start, period.End, reportapi.MaxRows)
	if err != nil {
		view.DecisionsMessage = s.historyMessage("decisions", err)
		return
	}
	view.Decisions = latestDecisions(answer.Decisions, now, zone)
	if answer.LimitReached && len(answer.Decisions) > 0 {
		view.DecisionNotes = append(view.DecisionNotes, fmt.Sprintf("Only the latest %s control cycles were read, back to %s.",
			formatCount(len(answer.Decisions)), formatTime(answer.Decisions[0].FinishedAt, zone)))
	}
}

// latestDecisions returns the latest cycles that changed something or failed, latest
// first. Most cycles keep the limits as they are, and a cycle whose request is blocked
// repeats it, so neither says anything new.
func latestDecisions(cycles []reportapi.Decision, now time.Time, zone *time.Location) []decisionRow {
	var rows []decisionRow
	for i := len(cycles) - 1; i >= 0 && len(rows) < maxLatestDecisions; i-- {
		cycle := cycles[i]
		if cycle.Outcome == "success" && cycle.Decision == "MAINTAIN_CURRENT_STATE" || i > 0 && repeats(cycle, cycles[i-1]) {
			continue
		}
		rows = append(rows, newDecisionRow(cycle, now, zone))
	}
	return rows
}

func repeats(cycle, previous reportapi.Decision) bool {
	return cycle.Decision == previous.Decision && cycle.Outcome == previous.Outcome && cycle.FailedStage == previous.FailedStage &&
		cycle.RequestedIntent == previous.RequestedIntent && cycle.AppliedAction == previous.AppliedAction && cycle.BlockReason == previous.BlockReason
}

func newDecisionRow(cycle reportapi.Decision, now time.Time, zone *time.Location) decisionRow {
	row := decisionRow{
		Time: formatRecent(cycle.FinishedAt, now, zone), Decision: cycle.Decision, Reason: cycle.Reason,
		Requested: cycle.RequestedIntent, Applied: cycle.AppliedAction,
	}
	switch cycle.Decision {
	case "ACTIVATE_LIMITS":
		row.Decision, row.Activates = "activate", true
	case "DEACTIVATE_LIMITS":
		row.Decision, row.Releases = "release", true
	case "MAINTAIN_CURRENT_STATE":
		row.Decision = "maintain"
	case "":
		row.Decision = "no decision"
	}
	if cycle.BlockReason != "none" {
		row.BlockReason = cycle.BlockReason
	}
	if cycle.Outcome != "success" {
		row.Failure = cycle.Outcome
		if cycle.FailedStage != "" {
			row.Failure += " at " + cycle.FailedStage
		}
	}
	return row
}
