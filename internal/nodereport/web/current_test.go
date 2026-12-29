package web

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/fdefilippo/resman/internal/reportapi"
)

// usersNow gives the fixture users with every kind of current value.
func (f *fixture) usersNow() {
	active := reportapi.LimitState{Eligible: true, Requested: true, Active: true}
	user := func(uid int, name string, cpu *float64) reportapi.CurrentUser {
		return reportapi.CurrentUser{UID: uid, Username: name, CPUPercent: cpu, MemoryBytes: pointer(uint64(512 << 20)), Processes: pointer(3)}
	}
	f.current = []reportapi.CurrentUser{
		{UID: 1001, Username: "anna"}, // Nothing is known.
		user(1002, "dora", pointer(0.0)), user(1003, "Carla", pointer(0.0)), user(1004, "bruno", pointer(250.0)),
		user(1005, "zoe", nil), user(1006, "bruno", pointer(1250.0)), user(1007, "", pointer(0.0)),
	}
	f.current[3].CPU, f.current[3].IO = active, active
	f.current[5].CPU = reportapi.LimitState{Eligible: true, Requested: true}
	f.current[5].RAM = active
}

func TestUsersNow(t *testing.T) {
	const cpuNote = "ResMan measures CPU use between two looks at a process. Where it is unknown, there was only one so far: it normally appears at the next refresh, in 30 seconds."
	refused := fmt.Errorf("%w: refused", reportapi.ErrUnreachable)
	for _, tt := range []struct {
		name    string
		path    string // /users if empty.
		change  func(*fixture)
		code    int
		want    []string // In the part about now.
		without []string // Not in that part.
		history string   // In the other one.
		calls   []string
	}{
		{
			name: "most CPU first, unknown last, then by name", change: (*fixture).usersNow,
			want: []string{
				"Now User CPU, cores ▼ Memory Processes Limits in force",
				// A requested limit is not one in force.
				"bruno (UID 1006) 12.50 512.0 MiB 3 memory bruno (UID 1004) 2.50 512.0 MiB 3 CPU I/O UID 1007 0.00 512.0 MiB 3 none " +
					"Carla 0.00 512.0 MiB 3 none dora 0.00 512.0 MiB 3 none anna unknown unknown unknown none zoe unknown 512.0 MiB 3 none",
				cpuNote, "Read at 10:00 in Europe/Rome, again every 30 seconds.",
			},
			history: "rossi 1001 5.20", calls: []string{"current users", "usage"},
		},
		{
			name: "every CPU use known", want: []string{"rossi 5.20 12.0 GiB 1,412 I/O"}, without: []string{"two looks", "unknown"},
			history: "rossi 1001 5.20", calls: []string{"current users", "usage"},
		},
		{
			name: "another refresh", change: func(f *fixture) { f.usersNow(); f.status.ObservationMaxGapSeconds = 20 },
			want: []string{"in 10 seconds", "again every 10 seconds"}, history: "rossi", calls: []string{"current users", "usage"},
		},
		{
			name: "history disabled", change: func(f *fixture) { f.status.History = reportapi.HistoryDisabled },
			want: []string{"rossi 5.20"}, history: "METRICS_DB_ENABLED", calls: []string{"current users"},
		},
		{
			name: "history unavailable", change: func(f *fixture) { f.history = map[string]error{"usage": reportapi.ErrHistoryUnavailable} },
			want: []string{"rossi 5.20"}, history: "Try again in a minute", calls: []string{"current users", "usage"},
		},
		{
			name: "no user now", change: func(f *fixture) { f.current = nil },
			want: []string{"No observed user has a process now."}, without: []string{"Limits in force"}, history: "rossi 1001", calls: []string{"current users", "usage"},
		},
		{
			name: "daemon stops after its status", change: func(f *fixture) { f.history = map[string]error{"current users": refused} },
			want: []string{"ResMan is not reachable"}, without: []string{"refused"}, history: "rossi 1001", calls: []string{"current users", "usage"},
		},
		{
			name: "daemon stops for the history too", change: func(f *fixture) { f.history = map[string]error{"current users": refused, "usage": refused} },
			want: []string{"ResMan is not reachable"}, calls: []string{"current users", "usage"},
		},
		{
			name: "unexpected answer", change: func(f *fixture) { f.history = map[string]error{"current users": errors500} },
			want: []string{"The current state cannot be read now"}, without: []string{"secret detail"}, history: "rossi 1001", calls: []string{"current users", "usage"},
		},
		{
			name: "daemon away", change: func(f *fixture) { f.statusErr = refused },
			want: []string{"ResMan is not reachable"},
		},
		{
			name: "invalid period", path: "/users?period=1y", code: http.StatusBadRequest,
			want: []string{"rossi 5.20"}, calls: []string{"current users"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, answer := visit(t, orDefault(tt.path, "/users"), tt.change)
			page := answer.Body.String()
			live, history := text(section(page, "live")), text(section(page, "history"))
			if answer.Code != orDefault(tt.code, http.StatusOK) || !slices.Equal(f.calls, tt.calls) {
				t.Errorf("status %d after %q, want %q", answer.Code, f.calls, tt.calls)
			}
			for _, want := range tt.want {
				if !strings.Contains(live, want) {
					t.Errorf("no %q", want)
				}
			}
			for _, without := range tt.without {
				if strings.Contains(live, without) {
					t.Errorf("unexpected %q", without)
				}
			}
			if !strings.Contains(history, tt.history) || tt.history == "" && history != "" {
				t.Errorf("history = %q, want %q", history, tt.history)
			}
			if t.Failed() {
				t.Logf("now: %s", live)
			}
		})
	}
}

func TestSortUsersNow(t *testing.T) {
	const unknown = 9 // Everything about this user is unknown, also the name.
	users := func(f *fixture) {
		user := func(uid int, name string, cpu float64, memory uint64, processes int, limits ...bool) reportapi.CurrentUser {
			state := func(active bool) reportapi.LimitState {
				return reportapi.LimitState{Eligible: true, Requested: true, Active: active}
			}
			return reportapi.CurrentUser{UID: uid, Username: name, CPUPercent: &cpu, MemoryBytes: &memory, Processes: &processes, CPU: state(limits[0]), RAM: state(limits[1]), IO: state(limits[2])}
		}
		f.current = []reportapi.CurrentUser{
			{UID: unknown}, user(1, "dora", 10, 5, 20, false, false, true), user(2, "Anna", 30, 5, 100, true, false, false),
			user(3, "carla", 20, 7, 3, false, true, true), user(4, "bruno", 30, 6, 20, false, false, false),
		}
	}
	rows := regexp.MustCompile(`<a id="now-(\d+)"`)
	list := func(live string) string {
		var uids []string
		for _, row := range rows.FindAllStringSubmatch(live, -1) {
			uids = append(uids, row[1])
		}
		return strings.Join(uids, " ")
	}
	for _, tt := range []struct{ query, want, column, sorted string }{
		{"", "2 4 3 1 9", "cpu", "descending"},
		{"now_sort=user", "2 4 3 1 9", "user", "ascending"},
		{"now_sort=user&now_order=desc", "1 3 4 2 9", "user", "descending"},
		{"now_sort=cpu&now_order=asc", "1 3 2 4 9", "cpu", "ascending"},
		{"now_sort=memory", "3 4 2 1 9", "memory", "descending"},
		{"now_sort=memory&now_order=asc", "2 1 4 3 9", "memory", "ascending"},
		{"now_sort=processes", "2 4 1 3 9", "processes", "descending"},
		{"now_sort=processes&now_order=asc", "3 4 1 2 9", "processes", "ascending"},
		// Most limits first, then CPU before memory before I/O. No limit is a known value.
		{"now_sort=limits", "3 2 1 9 4", "limits", "descending"},
		{"now_sort=limits&now_order=asc", "9 4 1 2 3", "limits", "ascending"},
		{"now_sort=password&now_order=asc", "2 4 3 1 9", "cpu", "descending"},
		{"sort=user&order=asc", "2 4 3 1 9", "cpu", "descending"}, // Of the other table.
	} {
		for _, path := range []string{"/users?", "/users/live?"} { // The page and its refresh.
			_, answer := visit(t, path+tt.query, users)
			live := section(answer.Body.String(), "live")
			if got := list(live); got != tt.want || answer.Code != http.StatusOK {
				t.Errorf("%s%s: status %d, users %s, want %s", path, tt.query, answer.Code, got, tt.want)
			}
			heading := regexp.MustCompile(`aria-sort="` + tt.sorted + `"><a href="[^"]*now_sort=` + tt.column + `&amp;`)
			if strings.Count(live, "aria-sort=") != 1 || !heading.MatchString(live) {
				t.Errorf("%s%s: the heading does not say so", path, tt.query)
			}
		}
	}
}

// Every refresh costs one request for the users, beside the status that all pages share.
func TestLiveRefreshOfUsers(t *testing.T) {
	f := newFixture(t)
	f.busyHost()
	b := f.signedIn()
	headers := []string{"HX-Request", "true", refreshHeader, "true"}
	address := regexp.MustCompile(`hx-get="([^"]+)" hx-trigger="every 30s"`)
	for path, want := range map[string]string{
		"/users?period=7d&sort=user&order=asc": "/users/live?order=asc&period=7d&sort=user",
		"/users?period=7d&now_sort=memory":     "/users/live?now_order=desc&now_sort=memory&order=desc&period=7d&sort=cpu",
		"/users/1001?period=7d":                "/users/1001/live?period=7d",
		"/users?period=1y":                     "/users/live?order=desc&sort=cpu",
	} {
		page := b.get(path).Body.String()
		if match := address.FindStringSubmatch(section(page, "live")); match == nil || strings.ReplaceAll(match[1], "&amp;", "&") != want {
			t.Errorf("%s is refreshed from %q, want %s", path, match, want)
			continue
		}
		f.calls, f.statuses = nil, 0
		f.advance(statusLifetime)
		answer := b.get(want, headers...)
		fragment := answer.Body.String()
		if answer.Code != http.StatusOK || !strings.HasPrefix(fragment, `<section id="live"`) || strings.Contains(fragment, "<html") || !strings.Contains(fragment, "5.20") {
			t.Errorf("%s: status %d, %s", want, answer.Code, fragment)
		}
		// Without a valid period, the refresh names the standard one.
		if !strings.Contains(strings.NewReplacer("&amp;", "&", "period=24h&amp;", "").Replace(fragment), `hx-get="`+want+`"`) || !strings.Contains(fragment, `hx-headers='{"Resman-Report-Refresh":"true"}'`) {
			t.Errorf("%s does not go on refreshing itself", want)
		}
		if f.statuses != 1 || !slices.Equal(f.calls, []string{"current users"}) {
			t.Errorf("%s asked for %d statuses and %q", want, f.statuses, f.calls)
		}
	}

	// Focus and scroll position survive only in elements with an id.
	live := section(b.get("/users").Body.String(), "live")
	for _, want := range []string{`<a id="now-1001" href="/users/1001?period=24h">`, `<div class="table-scroll" id="now-scroll" tabindex="0"`, `id="now_sort-cpu"`} {
		if !strings.Contains(live, want) {
			t.Errorf("no %s in %s", want, live)
		}
	}

	// A user whose last process ends does not become unknown, but a wrong address is.
	f.current = nil
	if answer := b.get("/users/1001/live", headers...); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "No process of this user is observed now") {
		t.Errorf("without a process: status %d, %s", answer.Code, answer.Body)
	}
	if answer := b.get("/users/01001/live", headers...); answer.Code != http.StatusNotFound {
		t.Errorf("another spelling: status %d", answer.Code)
	}
	f.advance(statusLifetime)
	f.daemon("g1", reportapi.ErrUnreachable)
	f.calls = nil
	for _, path := range []string{"/users/live", "/users/1001/live"} {
		if away := b.get(path, headers...).Body.String(); !strings.Contains(away, "ResMan is not reachable") || !strings.Contains(away, `hx-trigger="every 30s"`) || len(f.calls) != 0 {
			t.Errorf("%s without a daemon after %q: %s", path, f.calls, away)
		}
	}
}

func TestUserNow(t *testing.T) {
	for _, tt := range []struct {
		name    string
		change  func(*fixture)
		want    []string
		without string
	}{
		{
			name: "measured", want: []string{"CPU now, cores 5.20 Memory now 12.0 GiB Processes now 1,412", "Read at 10:00 in Europe/Rome, again every 30 seconds."}, without: "two looks",
		},
		{
			name:   "first look",
			change: func(f *fixture) { f.current[0].CPUPercent = nil },
			want:   []string{"CPU now, cores unknown Memory now 12.0 GiB", "it normally appears at the next refresh, in 30 seconds"},
		},
		{
			name: "nothing measured", change: func(f *fixture) { f.current[0] = reportapi.CurrentUser{UID: 1001, Username: "rossi"} },
			want: []string{"CPU now, cores unknown Memory now unknown Processes now unknown"}, without: " 0 ",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, answer := visit(t, "/users/1001", tt.change)
			live := text(section(answer.Body.String(), "live"))
			for _, want := range tt.want {
				if !strings.Contains(live, want) {
					t.Errorf("no %q in %s", want, live)
				}
			}
			if tt.without != "" && strings.Contains(live, tt.without) {
				t.Errorf("unexpected %q in %s", tt.without, live)
			}
		})
	}
}

// One outage has one message on a page.
func TestOneMessageAboutAnOutage(t *testing.T) {
	refused := fmt.Errorf("%w: refused", reportapi.ErrUnreachable)
	for _, path := range []string{"/", "/users", "/users/1001"} {
		for name, change := range map[string]func(*fixture){
			"before the status": func(f *fixture) { f.statusErr = refused },
			"after the status": func(f *fixture) {
				f.history = map[string]error{"current users": refused, "usage": refused, "series": refused}
			},
		} {
			_, answer := visit(t, path, change)
			if count := strings.Count(answer.Body.String(), "ResMan is not reachable"); count != 1 {
				t.Errorf("%s, daemon away %s: %d messages", path, name, count)
			}
		}
	}
}

// Without a history the current state is all that an administrator has.
func TestEveryCurrentUserIsReachableWithoutHistory(t *testing.T) {
	f := newFixture(t)
	f.busyHost()
	f.status.History = reportapi.HistoryDisabled
	f.current = nil
	for uid := 2001; uid <= 2060; uid++ {
		f.current = append(f.current, reportapi.CurrentUser{UID: uid, Username: fmt.Sprintf("user%d", uid), CPUPercent: pointer(float64(uid))})
	}
	b := f.signedIn()
	links := func(path, pattern string) []string {
		var found []string
		for _, match := range regexp.MustCompile(`href="(`+pattern+`)"`).FindAllStringSubmatch(b.get(path).Body.String(), -1) {
			found = append(found, strings.ReplaceAll(match[1], "&amp;", "&"))
		}
		return found
	}
	users := links("/", `/users`)
	if len(users) != 1 {
		t.Fatalf("links from the Overview to the users: %q", users)
	}
	pages := links(users[0], `/users/\d+[^"]*`)
	if len(pages) != len(f.current) {
		t.Fatalf("%d links for %d users: %q", len(pages), len(f.current), pages)
	}
	for i, page := range pages { // Most CPU first.
		answer := b.get(page)
		if want := fmt.Sprintf("user%d UID", 2060-i); answer.Code != http.StatusOK || !strings.Contains(text(answer.Body.String()), want) {
			t.Errorf("%s: status %d without %q", page, answer.Code, want)
		}
	}
}
