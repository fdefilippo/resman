package web

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

type usageColumn = sortColumn[reportapi.UserUsage]

// usageTable is the table of the users of a period. Those with the highest average CPU use
// come first, and equal ones are in the order of their UIDs.
var usageTable = sortTable[reportapi.UserUsage]{
	standard: "cpu",
	ties:     func(a, b reportapi.UserUsage) int { return cmp.Compare(a.UID, b.UID) },
	columns: []usageColumn{
		{"user", "User", true, false, func(u reportapi.UserUsage) sortValue { return nameValue(u.Username) }},
		{"uid", "UID", true, true, func(u reportapi.UserUsage) sortValue { return numberValue(&u.UID) }},
		{"cpu", "CPU avg, cores", false, true, func(u reportapi.UserUsage) sortValue { return numberValue(u.CPUPercent.Average()) }},
		{"cpu_max", "CPU max, cores", false, true, func(u reportapi.UserUsage) sortValue { return numberValue(u.CPUPercent.Max) }},
		{"memory", "Memory avg", false, true, func(u reportapi.UserUsage) sortValue { return numberValue(u.MemoryBytes.Average()) }},
		{"memory_max", "Memory max", false, true, func(u reportapi.UserUsage) sortValue { return numberValue(u.MemoryBytes.Max) }},
		{"processes", "Processes avg", false, true, func(u reportapi.UserUsage) sortValue { return numberValue(u.Processes.Average()) }},
		{"cpu_limited", "CPU limit active", false, true, func(u reportapi.UserUsage) sortValue { return numberValue(u.CPULimited.Average()) }},
		{"memory_limited", "Memory limit active", false, true, func(u reportapi.UserUsage) sortValue { return numberValue(u.RAMLimited.Average()) }},
		{"io_limited", "I/O limit active", false, true, func(u reportapi.UserUsage) sortValue { return numberValue(u.IOLimited.Average()) }},
		{"samples", "Known samples", false, true, func(u reportapi.UserUsage) sortValue {
			return sortValue{number: float64(u.CPUPercent.Known), known: true}
		}},
	},
}

func nameValue(name string) sortValue {
	return sortValue{text: strings.ToLower(name), known: name != ""}
}

// usersOrder holds the orders of the two tables of the page.
type usersOrder struct {
	now    sortOrder[reportapi.CurrentUser]
	period sortOrder[reportapi.UserUsage]
}

// inquireUsers reads a request for the page or for a part of it, whose links all keep the
// orders of both tables.
func (s *server) inquireUsers(r *http.Request) (inquiry, usersOrder) {
	q := s.inquire(r)
	order := usersOrder{now: nowTable.parse(q.query), period: usageTable.parse(q.query)}
	q.keep = order.period.parameters()
	if order.now.chosen {
		maps.Copy(q.keep, order.now.parameters())
	}
	return q, order
}

// sortLink returns the address of the page with other parameters of one table.
func (q inquiry) sortLink(parameters url.Values) string {
	return address("/users", q.periodQuery(), q.keep, parameters)
}

type usersView struct {
	layoutView
	Period  periodView
	Live    usersNow
	History usersHistory
}

type usersHistory struct {
	historyPart
	Title    string
	Columns  []columnView
	Rows     []userRow
	Notes    []string
	Download download
}

type userRow struct {
	Name, URL string
	Cells     []string
}

func (s *server) users(w http.ResponseWriter, r *http.Request, current session.Session) {
	q, order := s.inquireUsers(r)
	view := usersView{layoutView: newLayoutView("/users", "Users", q.latest, current), Period: q.periodView("/users", q.keep)}
	if r.Header.Get("HX-Request") == "" { // The table of the period is refreshed without the other one.
		view.Live = s.readUsersNow(r.Context(), q, order.now)
	}
	if q.periodErr == nil {
		view.History = s.readUsers(r.Context(), q, order.period)
		view.History.sayOnce(view.Live.Message)
	}
	s.renderSection(w, r, q, "users.html", view, view.History)
}

func (s *server) readUsers(ctx context.Context, q inquiry, order sortOrder[reportapi.UserUsage]) usersHistory {
	view := usersHistory{
		historyPart: newHistoryPart(q.address("/users"), q.latest, q.period, q.now, q.zone),
		Title:       q.period.title(),
	}
	if q.latest.err != nil {
		view.Message = nil // The live part explains it.
		return view
	}
	if view.Message != nil {
		return view
	}
	usage, err := s.API.Usage(ctx, q.period.Start, q.period.End)
	if err != nil {
		view.fail(s.historyMessage("usage", err), err)
		return view
	}
	view.Range = formatRange(usage.Range, q.zone)
	if note := q.retentionNote(q.latest.status.RollupRetentionDays, "Samples older than %d days are not kept."); note != "" {
		view.Notes = append(view.Notes, note)
	}
	if len(usage.Users) == 0 {
		view.Message = noUsers()
		return view
	}
	view.Download = download{URL: q.address("/users.csv"), Incomplete: usage.Truncated}
	if usage.Truncated {
		view.Notes = append(view.Notes, fmt.Sprintf("Only the %s users with most CPU of %s are listed, and only these are sorted.",
			formatCount(len(usage.Users)), formatCount(usage.TotalUsers))+incompleteNote)
	}
	view.Columns = order.headings(q.sortLink)
	users := order.sorted(usage.Users)
	for i, name := range displayNames(users, usageIdentity) {
		user := users[i]
		view.Rows = append(view.Rows, userRow{Name: name, URL: userAddress(user.UID, q.period), Cells: []string{
			strconv.Itoa(user.UID),
			formatCores(user.CPUPercent.Average()), formatCores(user.CPUPercent.Max),
			formatBytes(user.MemoryBytes.Average()), formatBytes(user.MemoryBytes.Max),
			formatNumber(user.Processes.Average()),
			formatShare(user.CPULimited.Average()), formatShare(user.RAMLimited.Average()), formatShare(user.IOLimited.Average()),
			formatKnown(user.CPUPercent),
		}})
	}
	return view
}

func noUsers() *message {
	return &message{Title: "No user was recorded in this period", Text: "Perhaps ResMan was not running, no user that it observes had a process, or the samples are no longer kept."}
}

func userAddress(uid int, period Period) string {
	return address("/users/"+strconv.Itoa(uid), period.query())
}

// formatKnown writes how many samples have a value, of all recorded ones.
func formatKnown(value reportapi.Aggregate) string {
	return formatCount(value.Known) + " of " + formatCount(value.Samples)
}

func (s *server) usersCSV(w http.ResponseWriter, r *http.Request, current session.Session) {
	q, order := s.inquireUsers(r)
	if err := q.err(); err != nil {
		s.refuseCSV(w, q, current, "/users", "", err)
		return
	}
	usage, err := s.API.Usage(r.Context(), q.period.Start, q.period.End)
	if err != nil {
		s.refuseCSV(w, q, current, "/users", "usage", err)
		return
	}
	file := csvFile{page: "users", incomplete: usage.Truncated, header: []string{
		"uid", "username", "cpu_average_cores", "cpu_max_cores", "memory_average_bytes", "memory_max_bytes", "processes_average",
		"cpu_limit_active_percent", "memory_limit_active_percent", "io_limit_active_percent", "cpu_known_samples", "recorded_samples",
	}}
	for _, user := range order.period.sorted(usage.Users) {
		file.rows = append(file.rows, []string{
			strconv.Itoa(user.UID), user.Username,
			csvNumber(user.CPUPercent.Average(), 0.01, 3), csvNumber(user.CPUPercent.Max, 0.01, 3),
			csvNumber(user.MemoryBytes.Average(), 1, 0), csvNumber(user.MemoryBytes.Max, 1, 0),
			csvNumber(user.Processes.Average(), 1, 3),
			csvNumber(user.CPULimited.Average(), 100, 3), csvNumber(user.RAMLimited.Average(), 100, 3), csvNumber(user.IOLimited.Average(), 100, 3),
			csvInteger(&user.CPUPercent.Known), csvInteger(&user.CPUPercent.Samples),
		})
	}
	s.sendCSV(w, r, q, current, file)
}
