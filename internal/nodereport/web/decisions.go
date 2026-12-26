package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"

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
	Title    string
	Rows     []cycleRow
	Notes    []string
	Download download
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

func (s *server) decisions(w http.ResponseWriter, r *http.Request, current session.Session) {
	q := s.inquire(r)
	view := decisionsView{layoutView: newLayoutView("/decisions", "Decisions", q.latest, current), Period: q.periodView("/decisions", nil)}
	if q.periodErr == nil {
		view.History = s.readDecisions(r.Context(), q)
	}
	s.renderSection(w, r, q, "decisions.html", view, view.History)
}

func (s *server) readDecisions(ctx context.Context, q inquiry) decisionsHistory {
	view := decisionsHistory{
		historyPart: newHistoryPart(address("/decisions", q.period.query()), q.latest, q.period, q.now, q.zone),
		Title:       q.period.title(),
	}
	if view.Message != nil {
		return view
	}
	answer, err := s.API.Decisions(ctx, q.period.Start, q.period.End, reportapi.MaxRows)
	if err != nil {
		view.fail(s.historyMessage("decisions", err), err)
		return view
	}
	if note := q.retentionNote(q.latest.status.RawRetentionDays, decisionsRetention); note != "" {
		view.Notes = append(view.Notes, note)
	}
	if len(answer.Decisions) == 0 {
		view.Message = &message{Title: "No control cycle was recorded in this period", Text: "Perhaps ResMan was not running, or the records are no longer kept."}
		return view
	}
	view.Download = download{URL: address("/decisions.csv", q.period.query()), Incomplete: answer.LimitReached}
	if answer.LimitReached {
		view.Notes = append(view.Notes, decisionsLimit(answer, q.zone)+" The CSV file has the same cycles, and \"incomplete\" in its name.")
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

func (s *server) decisionsCSV(w http.ResponseWriter, r *http.Request, current session.Session) {
	q := s.inquire(r)
	if err := q.err(); err != nil {
		s.refuseCSV(w, q, current, "/decisions", "", err)
		return
	}
	answer, err := s.API.Decisions(r.Context(), q.period.Start, q.period.End, reportapi.MaxRows)
	if err != nil {
		s.refuseCSV(w, q, current, "/decisions", "decisions", err)
		return
	}
	file := csvFile{page: "decisions", incomplete: answer.LimitReached, header: []string{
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
