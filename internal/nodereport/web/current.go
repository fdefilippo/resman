package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// livePart is what the sections about the users now share. Like the live state of the
// Overview, they refresh apart from the history.
type livePart struct {
	URL     string // Of this section alone.
	Refresh int    // Seconds.
	Message *message
	Read    string // When it was read. Empty with a message.
	CPUNote string // Why a CPU use is unknown. Empty if none is.
}

// newLivePart returns the part at path for an answer about the users now, or for err.
func (s *server) newLivePart(q inquiry, path string, err error) livePart {
	part := livePart{URL: q.address(path), Refresh: liveRefresh(q.latest.status.ObservationMaxGapSeconds)}
	switch {
	case q.latest.err != nil:
		part.Message = errorMessage(q.latest.err)
	case err != nil:
		s.historyMessage("current users", err) // It logs the error.
		part.Message = &message{Problem: true, Title: "The current state cannot be read now", Text: "The log of resman-report has the reason."}
		if daemonAway(err) {
			part.Message = errorMessage(err)
		}
	default:
		part.Read = fmt.Sprintf("Read at %s in %s, again every %d seconds.", q.now.In(q.zone).Format("15:04"), q.zone, part.Refresh)
	}
	return part
}

// explainCPU says when an unknown CPU use appears. Only readers of the current state look
// at the processes for it, so the first look after a while has no value for anybody.
func (p *livePart) explainCPU(isUnknown bool) {
	if isUnknown {
		p.CPUNote = fmt.Sprintf("ResMan measures CPU use between two looks at a process. Where it is unknown, there was only one so far: it normally appears at the next refresh, in %d seconds.", p.Refresh)
	}
}

// sayOnce leaves the history empty if the live part has the same message.
func (p *historyPart) sayOnce(live *message) {
	if live != nil && p.Message != nil && *live == *p.Message {
		p.Message, p.Range = nil, ""
	}
}

// usersNow lists the users with a process now.
type usersNow struct {
	livePart
	Columns []columnView
	Rows    []userNowRow
}

type nowColumn = sortColumn[reportapi.CurrentUser]

// nowTable is the table of the users with a process now. Those with most CPU come first, and
// equal ones are in the order of their names.
var nowTable = sortTable[reportapi.CurrentUser]{
	prefix:   "now_",
	standard: "cpu",
	ties: func(a, b reportapi.CurrentUser) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Username), strings.ToLower(b.Username)), cmp.Compare(a.UID, b.UID))
	},
	columns: []nowColumn{
		{"user", "User", true, false, func(u reportapi.CurrentUser) sortValue { return nameValue(u.Username) }},
		{"cpu", "CPU, cores", false, true, func(u reportapi.CurrentUser) sortValue { return numberValue(u.CPUPercent) }},
		{"memory", "Memory", false, true, func(u reportapi.CurrentUser) sortValue { return numberValue(u.MemoryBytes) }},
		{"processes", "Processes", false, true, func(u reportapi.CurrentUser) sortValue { return numberValue(u.Processes) }},
		{"limits", "Limits in force", false, false, limitsValue},
	},
}

// limitsValue counts the limits in force. Users with as many of them are grouped by which
// ones: CPU before memory before I/O in the descending order.
func limitsValue(user reportapi.CurrentUser) sortValue {
	count, which := 0, 0
	for _, state := range []reportapi.LimitState{user.CPU, user.RAM, user.IO} {
		which *= 2
		if state.Active {
			count, which = count+1, which+1
		}
	}
	return sortValue{number: float64(count*8 + which), known: true}
}

type userNowRow struct {
	UID                    int
	Name, URL              string
	CPU, Memory, Processes string
	Limits                 []string // Those observed in force.
}

func (s *server) usersLive(w http.ResponseWriter, r *http.Request, _ session.Session) {
	q, order := s.inquireUsers(r)
	s.render(w, http.StatusOK, "users.html", "live", s.readUsersNow(r.Context(), q, order.now))
}

func (s *server) userLive(w http.ResponseWriter, r *http.Request, _ session.Session) {
	uid, valid := parseUID(r.PathValue("uid"))
	if !valid {
		http.Error(w, "This address does not contain a valid UID.", http.StatusNotFound)
		return
	}
	q := s.inquire(r)
	users, err := s.currentUsers(r.Context(), q)
	s.render(w, http.StatusOK, "user.html", "live", s.newUserNow(q, uid, findUser(users, uid), err))
}

// currentUsers does not ask a daemon that has just not answered.
func (s *server) currentUsers(ctx context.Context, q inquiry) ([]reportapi.CurrentUser, error) {
	if q.latest.err != nil {
		return nil, q.latest.err
	}
	return s.API.CurrentUsers(ctx)
}

func findUser(users []reportapi.CurrentUser, uid int) *reportapi.CurrentUser {
	if i := slices.IndexFunc(users, func(user reportapi.CurrentUser) bool { return user.UID == uid }); i >= 0 {
		return &users[i]
	}
	return nil
}

func (s *server) readUsersNow(ctx context.Context, q inquiry, order sortOrder[reportapi.CurrentUser]) usersNow {
	users, err := s.currentUsers(ctx, q)
	view := usersNow{livePart: s.newLivePart(q, "/users/live", err)}
	if view.Message != nil {
		return view
	}
	view.explainCPU(slices.ContainsFunc(users, func(user reportapi.CurrentUser) bool { return user.CPUPercent == nil }))
	view.Columns = order.headings(q.sortLink)
	users = order.sorted(users)
	for i, name := range displayNames(users, currentIdentity) {
		user := users[i]
		row := userNowRow{
			UID: user.UID, Name: name, URL: address("/users/"+strconv.Itoa(user.UID), q.periodQuery()),
			CPU: formatCores(user.CPUPercent), Memory: formatSize(user.MemoryBytes), Processes: formatCounter(user.Processes),
		}
		for _, limit := range []struct {
			name  string
			state reportapi.LimitState
		}{{"CPU", user.CPU}, {"memory", user.RAM}, {"I/O", user.IO}} {
			if limit.state.Active {
				row.Limits = append(row.Limits, limit.name)
			}
		}
		view.Rows = append(view.Rows, row)
	}
	return view
}
