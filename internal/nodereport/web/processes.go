package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// longRuntime is the shortest runtime of a listed process. The daemon returns a bounded
// number of processes, and short ones would push the long ones out.
const longRuntime = time.Hour

type processesView struct {
	layoutView
	Period  periodView
	History processesHistory
}

type processesHistory struct {
	historyPart
	Title    string
	Rows     []processRow
	Notes    []string
	Download download
}

type processRow struct {
	Executable, PID      string
	User, UID, UserURL   string // User is empty when only the UID is known.
	Runtime              string
	CPU, CPUCovered      string
	Memory, MemorySource string // The source is empty when it is unknown.
	MemoryCovered        string
	Gaps                 string
	LastSeen             string
}

// observedProcesses are the long processes of a period.
type observedProcesses struct {
	list       []reportapi.Process
	names      map[int]string // Of users with a process now, by UID.
	read       int            // How many the daemon returned for any period.
	incomplete bool
	oldest     time.Time // When the last one read was seen.
}

// unread reports that newer processes fill the answer, so that nothing is known about the
// period.
func (o observedProcesses) unread() bool { return o.incomplete && len(o.list) == 0 }

func (o observedProcesses) unreadMessage(zone *time.Location) *message {
	return &message{Problem: true, Title: "The processes of this period could not be read", Text: fmt.Sprintf(
		"ResMan returns at most %s processes, those seen last. Newer ones than this period fill its answer, which goes back to %s. Choose a later period.",
		formatCount(reportapi.MaxRows), formatTime(o.oldest, zone))}
}

// readObserved selects the processes that were observed before the end of the period and
// after its start. The daemon returns those seen last, without regard to a period.
func (s *server) readObserved(ctx context.Context, q inquiry) (observedProcesses, error) {
	ctx, cancel := context.WithTimeout(ctx, reportapi.HistoryTimeout)
	defer cancel()
	answer, err := s.API.Processes(ctx, reportapi.ProcessQuery{MinRuntime: longRuntime, Limit: reportapi.MaxRows})
	if err != nil {
		return observedProcesses{}, err
	}
	observed := observedProcesses{read: len(answer.Processes)}
	for _, process := range answer.Processes {
		observed.oldest = process.LastSeenAt
		if process.FirstObservedAt.Before(q.period.End) && !process.LastSeenAt.Before(q.period.Start) {
			observed.list = append(observed.list, process)
		}
	}
	// Those left out were seen before the oldest one.
	observed.incomplete = answer.LimitReached && !observed.oldest.Before(q.period.Start)
	if len(observed.list) == 0 {
		return observed, nil
	}
	users, err := s.API.CurrentUsers(ctx)
	if err != nil {
		s.historyMessage("current users", err) // It logs the error. The UIDs remain.
		return observed, nil
	}
	observed.names = make(map[int]string, len(users))
	for _, user := range users {
		observed.names[user.UID] = user.Username
	}
	return observed, nil
}

func (s *server) processes(w http.ResponseWriter, r *http.Request, current session.Session) {
	q := s.inquire(r)
	view := processesView{layoutView: newLayoutView("/processes", "Processes", q.latest, current), Period: q.periodView("/processes", nil)}
	if q.periodErr == nil {
		view.History = s.readProcesses(r.Context(), q)
	}
	s.renderSection(w, r, q, "processes.html", view, view.History)
}

func (s *server) readProcesses(ctx context.Context, q inquiry) processesHistory {
	view := processesHistory{
		historyPart: newHistoryPart(address("/processes", q.period.query()), q.latest, q.period, q.now, q.zone),
		Title:       q.period.title(),
	}
	if view.Message != nil {
		return view
	}
	observed, err := s.readObserved(ctx, q)
	if err != nil {
		view.fail(s.historyMessage("processes", err), err)
		return view
	}
	if note := q.retentionNote(q.latest.status.RawRetentionDays, "Processes last seen more than %d days ago are not kept."); note != "" {
		view.Notes = append(view.Notes, note)
	}
	if observed.unread() {
		view.Message = observed.unreadMessage(q.zone)
		return view
	}
	if observed.incomplete {
		view.Notes = append(view.Notes, fmt.Sprintf("Only the %s processes seen last were read, back to %s.",
			formatCount(observed.read), formatTime(observed.oldest, q.zone))+incompleteNote)
	}
	if len(observed.list) == 0 {
		view.Message = &message{Title: "No long process was observed in this period", Text: "Perhaps no process ran for an hour, ResMan was not running, or the records are no longer kept."}
		return view
	}
	view.Download = download{URL: address("/processes.csv", q.period.query()), Incomplete: observed.incomplete}
	for _, process := range observed.list {
		row := processRow{
			Executable: unknown, PID: strconv.Itoa(process.PID),
			User: observed.names[process.UID], UID: strconv.Itoa(process.UID), UserURL: userAddress(process.UID, q.period),
			Runtime: formatDuration(process.RuntimeSeconds),
			CPU:     formatCores(process.AverageCPUPercent), CPUCovered: formatDuration(&process.CPUCoveredSeconds),
			Memory: formatBytes(process.AverageMemoryBytes), MemoryCovered: formatDuration(&process.MemoryCoveredSeconds),
			Gaps:     strconv.FormatUint(process.GapCount, 10),
			LastSeen: formatTime(process.LastSeenAt, q.zone),
		}
		if process.Executable != nil {
			row.Executable = *process.Executable
		}
		if source := knownSource(process); source != "" {
			row.MemorySource = strings.ToUpper(source)
		}
		view.Rows = append(view.Rows, row)
	}
	return view
}

// knownSource returns how the memory was measured, or "".
func knownSource(process reportapi.Process) string {
	if process.MemorySource == "unknown" {
		return ""
	}
	return process.MemorySource
}

// formatDuration writes a time in its two largest units, rounded down.
func formatDuration(seconds *float64) string {
	return formatUnknown(seconds, func(v float64) string {
		switch whole := int64(v); {
		case whole < 60:
			return fmt.Sprintf("%d s", whole)
		case whole < 3600:
			return fmt.Sprintf("%d min %d s", whole/60, whole%60)
		case whole < 24*3600:
			return fmt.Sprintf("%d h %d min", whole/3600, whole%3600/60)
		default:
			return fmt.Sprintf("%d d %d h", whole/(24*3600), whole%(24*3600)/3600)
		}
	})
}

func (s *server) processesCSV(w http.ResponseWriter, r *http.Request, current session.Session) {
	q := s.inquire(r)
	if err := q.err(); err != nil {
		s.refuseCSV(w, q, current, "/processes", "", err)
		return
	}
	observed, err := s.readObserved(r.Context(), q)
	if err != nil {
		s.refuseCSV(w, q, current, "/processes", "processes", err)
		return
	}
	if observed.unread() {
		s.noCSV(w, q, current, "/processes", http.StatusServiceUnavailable, observed.unreadMessage(q.zone))
		return
	}
	file := csvFile{page: "processes", incomplete: observed.incomplete, header: []string{
		"executable", "pid", "uid", "username", "runtime_seconds", "cpu_average_cores", "cpu_covered_seconds",
		"memory_source", "memory_bytes", "memory_average_bytes", "memory_covered_seconds", "samples", "gaps", "executable_changes",
		"first_observed_at", "activity_since", "last_seen_at", "boot_id", "start_ticks",
	}}
	for _, process := range observed.list {
		file.rows = append(file.rows, []string{
			csvText(process.Executable), strconv.Itoa(process.PID), strconv.Itoa(process.UID), observed.names[process.UID],
			csvNumber(process.RuntimeSeconds, 1, 3), csvNumber(process.AverageCPUPercent, 0.01, 3), csvNumber(&process.CPUCoveredSeconds, 1, 3),
			knownSource(process), csvInteger(process.MemoryBytes), csvNumber(process.AverageMemoryBytes, 1, 0), csvNumber(&process.MemoryCoveredSeconds, 1, 3),
			csvInteger(&process.Samples), csvInteger(&process.GapCount), csvInteger(&process.ExecutableChanges),
			csvTime(process.FirstObservedAt, q.zone), csvTime(process.ActivitySince, q.zone), csvTime(process.LastSeenAt, q.zone),
			process.BootID, process.StartTicks,
		})
	}
	s.sendCSV(w, r, q, current, file)
}
