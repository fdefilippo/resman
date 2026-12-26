package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// userColumn is a column of the table of users, which can be sorted by it.
type userColumn struct {
	key, label string // The key is the value of the parameter sort.
	ascending  bool   // The first order that its link gives.
	value      func(reportapi.UserUsage) sortValue
}

// sortValue is a text or a number.
type sortValue struct {
	text   string
	number float64
	known  bool
}

func numberValue(value *float64) sortValue {
	if value == nil {
		return sortValue{}
	}
	return sortValue{number: *value, known: true}
}

var userColumns = []userColumn{
	{"user", "User", true, func(u reportapi.UserUsage) sortValue {
		return sortValue{text: strings.ToLower(u.Username), known: u.Username != ""}
	}},
	{"uid", "UID", true, func(u reportapi.UserUsage) sortValue { return sortValue{number: float64(u.UID), known: true} }},
	{"cpu", "CPU avg, cores", false, func(u reportapi.UserUsage) sortValue { return numberValue(u.CPUPercent.Average()) }},
	{"cpu_max", "CPU max, cores", false, func(u reportapi.UserUsage) sortValue { return numberValue(u.CPUPercent.Max) }},
	{"memory", "Memory avg", false, func(u reportapi.UserUsage) sortValue { return numberValue(u.MemoryBytes.Average()) }},
	{"memory_max", "Memory max", false, func(u reportapi.UserUsage) sortValue { return numberValue(u.MemoryBytes.Max) }},
	{"processes", "Processes avg", false, func(u reportapi.UserUsage) sortValue { return numberValue(u.Processes.Average()) }},
	{"cpu_limited", "CPU limit active", false, func(u reportapi.UserUsage) sortValue { return numberValue(u.CPULimited.Average()) }},
	{"memory_limited", "Memory limit active", false, func(u reportapi.UserUsage) sortValue { return numberValue(u.RAMLimited.Average()) }},
	{"io_limited", "I/O limit active", false, func(u reportapi.UserUsage) sortValue { return numberValue(u.IOLimited.Average()) }},
	{"samples", "Known samples", false, func(u reportapi.UserUsage) sortValue {
		return sortValue{number: float64(u.CPUPercent.Known), known: true}
	}},
}

const defaultUserColumn = "cpu"

// userOrder is the order of the table of users.
type userOrder struct {
	column    userColumn
	ascending bool
}

// parseUserOrder reads the parameters sort and order. The users with the highest average
// CPU use come first if they name no column.
func parseUserOrder(query url.Values) userOrder {
	key := query.Get("sort")
	known := func(column userColumn) bool { return column.key == key }
	if !slices.ContainsFunc(userColumns, known) {
		key = defaultUserColumn
		return userOrder{column: userColumns[slices.IndexFunc(userColumns, known)]}
	}
	order := userOrder{column: userColumns[slices.IndexFunc(userColumns, known)]}
	switch query.Get("order") {
	case "asc":
		order.ascending = true
	case "desc":
	default:
		order.ascending = order.column.ascending
	}
	return order
}

// parameters returns what parseUserOrder reads as this order.
func (o userOrder) parameters() url.Values {
	direction := "desc"
	if o.ascending {
		direction = "asc"
	}
	return url.Values{"sort": {o.column.key}, "order": {direction}}
}

// sorted returns the users in this order. Unknown values are last in both directions, and
// equal ones are in the order of their UIDs.
func (o userOrder) sorted(users []reportapi.UserUsage) []reportapi.UserUsage {
	return slices.SortedFunc(slices.Values(users), func(a, b reportapi.UserUsage) int {
		x, y := o.column.value(a), o.column.value(b)
		order := cmp.Or(cmp.Compare(x.text, y.text), cmp.Compare(x.number, y.number))
		if !o.ascending {
			order = -order
		}
		switch {
		case !x.known && !y.known:
			order = 0
		case !x.known:
			order = 1
		case !y.known:
			order = -1
		}
		return cmp.Or(order, cmp.Compare(a.UID, b.UID))
	})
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

// columnView is a column heading whose link sorts the table.
type columnView struct {
	Label, URL string
	Sort       string // The value of aria-sort. Empty if the table has another order.
	Numeric    bool
}

type userRow struct {
	Name, URL string
	Cells     []string
}

func (s *server) users(w http.ResponseWriter, r *http.Request, current session.Session) {
	q, order := s.inquire(r), parseUserOrder(r.URL.Query())
	q.keep = order.parameters()
	view := usersView{layoutView: newLayoutView("/users", "Users", q.latest, current), Period: q.periodView("/users", q.keep)}
	if r.Header.Get("HX-Request") == "" { // The table of the period is refreshed without the other one.
		view.Live = s.readUsersNow(r.Context(), q)
	}
	if q.periodErr == nil {
		view.History = s.readUsers(r.Context(), q, order)
		view.History.sayOnce(view.Live.Message)
	}
	s.renderSection(w, r, q, "users.html", view, view.History)
}

func (s *server) readUsers(ctx context.Context, q inquiry, order userOrder) usersHistory {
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
	for _, column := range userColumns {
		one := columnView{Label: column.label, Numeric: column.key != "user"}
		next := userOrder{column: column, ascending: column.ascending}
		if column.key == order.column.key {
			next.ascending, one.Sort = !order.ascending, "descending"
			if order.ascending {
				one.Sort = "ascending"
			}
		}
		one.URL = address("/users", q.period.query(), next.parameters())
		view.Columns = append(view.Columns, one)
	}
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
	q, order := s.inquire(r), parseUserOrder(r.URL.Query())
	q.keep = order.parameters()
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
	for _, user := range order.sorted(usage.Users) {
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
