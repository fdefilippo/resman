package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

type decisionsView struct {
	layoutView
	Period  periodView
	History decisionsHistory
}

type decisionsHistory struct {
	historyPart
	Title         string
	Rows          []cycleRow
	Notes         []string
	Download      download
	Latest, Older string // Links to other cycles of the period. Empty if there are none.
}

// cycleRow is one control cycle in the table of all.
type cycleRow struct {
	decisionRow
	Date        string // Time holds only the time of day.
	Outcome     string
	Stage       string // Where the cycle ended. Empty after a success.
	Colour      string // Of the outcome.
	Block       string // "none" when nothing was blocked.
	HostCPU     string
	EligibleCPU string
}

const errBound = periodError("The address of older cycles does not have a valid time in this period.")

// olderThan reads the parameter "before", which selects a page of older cycles: those that
// finished before it. Without the parameter, the result is zero. It is the start of the
// period when nothing older is left in it, as the last 24 hours move on. The page that has
// the link takes the bound from its oldest cycle, with all its digits.
//
// Cycles that finished in the same nanosecond as that one, but did not fit in the answer,
// are on neither page. The daemon has no order within a nanosecond to continue from, and
// its cycles run one after another.
func (q *inquiry) olderThan() (time.Time, error) {
	text := q.query.Get("before")
	if q.periodErr != nil || text == "" {
		return time.Time{}, nil // An invalid period has its own message.
	}
	before, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || before.After(q.period.End) {
		return time.Time{}, errBound
	}
	q.keep = url.Values{"before": {before.UTC().Format(time.RFC3339Nano)}}
	if before.Before(q.period.Start) {
		return q.period.Start, nil
	}
	return before, nil
}

func (s *server) decisions(w http.ResponseWriter, r *http.Request, current session.Session) {
	q := s.inquire(r)
	before, err := q.olderThan()
	if err != nil {
		s.render(w, http.StatusBadRequest, "notice.html", "layout", noticeView{
			layoutView: newLayoutView("/decisions", "Decisions", q.latest, current), Message: &message{Problem: true, Text: err.Error()}, Back: q.address("/decisions"),
		})
		return
	}
	view := decisionsView{layoutView: newLayoutView("/decisions", "Decisions", q.latest, current), Period: q.periodView("/decisions", nil)}
	if q.periodErr == nil {
		view.History = s.readDecisions(r.Context(), q, before)
	}
	s.renderSection(w, r, q, "decisions.html", view, view.History)
}

// readDecisions reads the latest cycles of the period, or those before a bound that is not
// zero.
func (s *server) readDecisions(ctx context.Context, q inquiry, before time.Time) decisionsHistory {
	covered, title, latest, bound := q.period, q.period.title(), "", ""
	if !before.IsZero() {
		// Without the key of the last 24 hours, the part does not refresh itself: newer
		// cycles do not change it.
		covered.Key, covered.End = "", before
		bound = before.In(q.zone).Format("2 Jan 2006 15:04:05")
		title += ", before " + bound
		latest = address("/decisions", q.period.query())
	}
	view := decisionsHistory{historyPart: newHistoryPart(q.address("/decisions"), q.latest, covered, q.now, q.zone), Title: title, Latest: latest}
	if view.Message != nil {
		return view
	}
	answer, err := s.readCycles(ctx, q, before)
	if err != nil {
		view.fail(s.historyMessage("decisions", err), err)
		return view
	}
	if note := q.retentionNote(q.latest.status.RawRetentionDays, decisionsRetention); note != "" {
		view.Notes = append(view.Notes, note)
	}
	if len(answer.Decisions) == 0 && !before.IsZero() {
		view.Range = ""
		view.Message = &message{Title: "No older cycles in this period", Text: "The page with newer cycles had the oldest one, or the older ones are no longer kept."}
		return view
	}
	if len(answer.Decisions) == 0 {
		view.Message = &message{Title: "No control cycle was recorded in this period", Text: "Perhaps ResMan was not running, or the records are no longer kept."}
		return view
	}
	view.Download = download{URL: q.address("/decisions.csv"), Incomplete: answer.LimitReached}
	if answer.LimitReached {
		oldest, limit := answer.Decisions[0].FinishedAt, decisionsLimit(answer, q.zone)
		if bound != "" {
			limit = fmt.Sprintf("Only the last %s control cycles before %s were read, back to %s.", formatCount(len(answer.Decisions)), bound, formatTime(oldest, q.zone))
		}
		view.Notes = append(view.Notes, limit+incompleteNote)
		view.Older = address("/decisions", q.period.query(), url.Values{"before": {oldest.UTC().Format(time.RFC3339Nano)}})
	}
	for _, cycle := range slices.Backward(answer.Decisions) { // The latest first.
		row := cycleRow{
			decisionRow: newDecisionRow(cycle, q.now, q.zone), Outcome: cycle.Outcome, Stage: cycle.FailedStage, Block: cycle.BlockReason,
			HostCPU:     formatUnknown(cycle.HostCPUPercent, func(v float64) string { return fmt.Sprintf("%.1f %%", v) }),
			EligibleCPU: formatCores(cycle.EligibleCPUPercent),
		}
		finished := cycle.FinishedAt.In(q.zone)
		row.Date, row.Time = finished.Format("2 Jan 2006"), finished.Format("15:04:05")
		switch cycle.Outcome {
		case "success":
			row.Colour = "green"
		case "degraded":
			row.Colour = "yellow"
		case "failed":
			row.Colour = "red"
		case "suspended":
			row.Colour = "blue"
		default: // Cancelled, or an outcome of a newer daemon.
			row.Colour = "secondary"
		}
		view.Rows = append(view.Rows, row)
	}
	return view
}

// readCycles asks the daemon for one page of cycles, unless the period has none before the
// bound.
func (s *server) readCycles(ctx context.Context, q inquiry, before time.Time) (reportapi.Decisions, error) {
	end := q.period.End
	if !before.IsZero() {
		end = before
	}
	if !end.After(q.period.Start) {
		return reportapi.Decisions{}, nil
	}
	return s.API.Decisions(ctx, q.period.Start, end, reportapi.MaxRows)
}

func (s *server) decisionsCSV(w http.ResponseWriter, r *http.Request, current session.Session) {
	q := s.inquire(r)
	before, err := q.olderThan()
	if err != nil {
		s.noCSV(w, q, current, "/decisions", http.StatusBadRequest, &message{Problem: true, Text: err.Error()})
		return
	}
	if err := q.err(); err != nil {
		s.refuseCSV(w, q, current, "/decisions", "", err)
		return
	}
	answer, err := s.readCycles(r.Context(), q, before)
	if err != nil {
		s.refuseCSV(w, q, current, "/decisions", "decisions", err)
		return
	}
	file := csvFile{page: "decisions", incomplete: answer.LimitReached, before: before, header: []string{
		"finished_at", "started_at", "duration_ms", "trigger", "outcome", "failed_stage", "failure_kind", "decision", "reason",
		"enforcement_mode", "requested", "applied", "block_reason", "host_cpu_percent", "eligible_cpu_cores", "observed_users",
		"cpu_limited_users", "cpu_limits_active", "session_id", "cycle_id",
	}}
	for _, cycle := range slices.Backward(answer.Decisions) {
		file.rows = append(file.rows, []string{
			csvTime(cycle.FinishedAt, q.zone), csvTime(cycle.StartedAt, q.zone), csvInteger(&cycle.DurationMs), cycle.Trigger,
			cycle.Outcome, cycle.FailedStage, cycle.FailureKind, cycle.Decision, cycle.Reason,
			cycle.EnforcementMode, cycle.RequestedIntent, cycle.AppliedAction, cycle.BlockReason,
			csvNumber(cycle.HostCPUPercent, 1, 3), csvNumber(cycle.EligibleCPUPercent, 0.01, 3), csvInteger(cycle.ObservedUsers),
			csvInteger(&cycle.CPULimitedUsers), strconv.FormatBool(cycle.CPULimitsActive), cycle.SessionID, csvInteger(&cycle.CycleID),
		})
	}
	s.sendCSV(w, r, q, current, file)
}
