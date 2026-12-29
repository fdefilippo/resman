package web

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

var userLinks = regexp.MustCompile(`<th scope="row"><a href="/users/(\d+)\?`)

// listedUsers returns the UIDs of the user table, from the top.
func listedUsers(page string) []string {
	var uids []string
	for _, match := range userLinks.FindAllStringSubmatch(page, -1) {
		uids = append(uids, match[1])
	}
	return uids
}

func TestUsersPage(t *testing.T) {
	average := func(value float64) reportapi.Aggregate { return many(10, 10, 10*value, value*2) }
	nothing := reportapi.Aggregate{Samples: 10}
	// Every column puts 3 first, then 1, and 2 is unknown. 5 and 4 are equal to 1.
	users := func(f *fixture) {
		user := func(uid int, name string, value float64) reportapi.UserUsage {
			return reportapi.UserUsage{
				UID: uid, Username: name, CPUPercent: average(100 * value), MemoryBytes: average(value * (1 << 30)), Processes: average(value),
				CPULimited: average(value / 10), RAMLimited: average(value / 10), IOLimited: average(value / 10),
			}
		}
		f.usage = reportapi.Usage{TotalUsers: 5, Users: []reportapi.UserUsage{
			user(5, "b", 1), user(4, "B", 1), {UID: 2, CPUPercent: nothing, MemoryBytes: nothing, Processes: nothing, CPULimited: nothing, RAMLimited: nothing, IOLimited: nothing}, user(3, "c", 3), user(1, "b", 1),
		}}
	}
	for _, column := range []string{"user", "cpu", "cpu_max", "memory", "memory_max", "processes", "cpu_limited", "memory_limited", "io_limited", "samples"} {
		for order, want := range map[string][]string{"desc": {"3", "1", "4", "5", "2"}, "asc": {"1", "4", "5", "3", "2"}} {
			if column == "samples" { // Zero known samples are a known number.
				want = map[string][]string{"desc": {"1", "3", "4", "5", "2"}, "asc": {"2", "1", "3", "4", "5"}}[order]
			}
			_, answer := visit(t, "/users?period=7d&sort="+column+"&order="+order, users)
			page := answer.Body.String()
			if got := listedUsers(page); !slices.Equal(got, want) {
				t.Errorf("by %s %s: %q, want %q", column, order, got, want)
			}
			sorted := map[string]string{"asc": "ascending", "desc": "descending"}[order]
			if history := section(page, "history"); strings.Count(history, "aria-sort=") != 1 || !regexp.MustCompile(`aria-sort="`+sorted+`"><a href="[^"]*sort=`+column+`"`).MatchString(history) {
				t.Errorf("by %s %s: the header does not say so", column, order)
			}
			reverse := map[string]string{"asc": "desc", "desc": "asc"}[order]
			for _, link := range []string{
				"/users?order=" + reverse + "&amp;period=7d&amp;sort=" + column, // The same column, the other way.
				"/users?order=" + order + "&amp;period=30d&amp;sort=" + column,  // Another period.
				"/users.csv?order=" + order + "&amp;period=7d&amp;sort=" + column,
			} {
				if !strings.Contains(page, `href="`+link+`"`) {
					t.Errorf("by %s %s: no link %s", column, order, link)
				}
			}
		}
	}
	// Without a valid order, most CPU comes first.
	for _, query := range []string{"", "?sort=password", "?sort=cpu;drop&order=up", "?sort=&order=asc"} {
		_, answer := visit(t, "/users"+query, users)
		if got, want := listedUsers(answer.Body.String()), []string{"3", "1", "4", "5", "2"}; !slices.Equal(got, want) || answer.Code != http.StatusOK {
			t.Errorf("%q: status %d, %q, want %q", query, answer.Code, got, want)
		}
	}
	_, answer := visit(t, "/users?sort=uid", users)
	if got := listedUsers(answer.Body.String()); !slices.Equal(got, []string{"1", "2", "3", "4", "5"}) {
		t.Errorf("by UID: %q", got)
	}

	_, answer = visit(t, "/users", nil)
	page := text(answer.Body.String())
	for _, want := range []string{
		"25 Dec 2026 10:00 to 26 Dec 2026 10:00", "Times in Europe/Rome",
		"CPU limit active", "Memory limit active", "I/O limit active",
		"rossi 1001 5.20 8.70 12.5 GiB 16.0 GiB 14.25 34.2 % 0.0 % 12.5 % 2,740 of 2,740",
		"bianchi 1002 1.30 3.00 unknown unknown unknown 0.0 % unknown unknown 2,610 of 2,640",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in %s", want, page)
		}
	}
	if strings.Contains(strings.ToLower(page), "coverage") {
		t.Errorf("samples are called coverage: %s", page)
	}
}

// Names are data, whatever they contain.
func TestNamesAreEscaped(t *testing.T) {
	const name = `</script><img src=x>`
	change := func(f *fixture) {
		f.usage.Users[0].Username, f.current[0].Username = name, name
		f.processes.Processes[0].Executable = pointer("/tmp/" + name)
		f.decisions.Decisions[0].Reason = name
	}
	for _, path := range []string{"/", "/users", "/users/1001", "/decisions", "/processes"} {
		_, answer := visit(t, path, change)
		if page := answer.Body.String(); strings.Contains(page, "<img") || !strings.Contains(page, "&lt;img src=x&gt;") {
			t.Errorf("%s does not escape a name", path)
		}
	}
}

// section returns a part of a page that is refreshed on its own, or "" if there is none.
func section(page, id string) string {
	return regexp.MustCompile(`(?s)<section id="` + id + `".*?</section>`).FindString(page)
}

func TestHistoryStates(t *testing.T) {
	for _, path := range []string{"/users", "/users/1001", "/decisions", "/processes"} {
		for _, tt := range []struct {
			name, query string
			change      func(*fixture)
			code        int
			want        string
			refresh     string // Seconds. Empty for no automatic refresh.
		}{
			{name: "24 hours", want: "Read at 10:00, again every 5 minutes.", refresh: "300"},
			{name: "7 days", query: "?period=7d", want: "Read at 10:00."},
			{name: "daemon away", query: "?period=7d", change: func(f *fixture) { f.statusErr = reportapi.ErrUnreachable }, want: "ResMan is not reachable", refresh: "30"},
			{name: "no history", change: func(f *fixture) { f.status.History = reportapi.HistoryDisabled }, want: "METRICS_DB_ENABLED"},
			{name: "too much", query: "?period=24h", change: func(f *fixture) {
				f.history = map[string]error{"usage": reportapi.ErrHistoryTooLarge, "series": reportapi.ErrHistoryTooLarge, "decisions": reportapi.ErrHistoryTooLarge, "processes": reportapi.ErrHistoryTooLarge}
			}, want: "Choose a shorter period"},
			{name: "invalid period", query: "?period=1y", code: http.StatusBadRequest, want: "This period is not known"},
		} {
			t.Run(path+" "+tt.name, func(t *testing.T) {
				_, answer := visit(t, path+tt.query, tt.change)
				page := answer.Body.String()
				if answer.Code != orDefault(tt.code, http.StatusOK) || !strings.Contains(text(page), tt.want) || strings.Count(page, "<h1") != 1 {
					t.Errorf("status %d: %s", answer.Code, text(page))
				}
				history := section(page, "history")
				if want := `hx-trigger="every ` + tt.refresh + `s"`; strings.Contains(history, "hx-trigger") != (tt.refresh != "") || tt.refresh != "" && !strings.Contains(history, want) {
					t.Errorf("refresh is not %q", tt.refresh)
				}
			})
		}
	}
}

func TestHistoryRefresh(t *testing.T) {
	f := newFixture(t)
	f.busyHost()
	b := f.signedIn()
	address := regexp.MustCompile(`hx-get="([^"]+)"`)
	for _, path := range []string{"/users?sort=memory&order=asc", "/users/1001", "/decisions", "/processes"} {
		match := address.FindStringSubmatch(section(b.get(path).Body.String(), "history"))
		if match == nil {
			t.Fatalf("%s is not refreshed", path)
		}
		answer := b.get(strings.ReplaceAll(match[1], "&amp;", "&"), "HX-Request", "true", refreshHeader, "true")
		fragment := answer.Body.String()
		if answer.Code != http.StatusOK || strings.Contains(fragment, "<html") || !strings.HasPrefix(fragment, `<section id="history"`) || !strings.Contains(fragment, match[0]) {
			t.Errorf("%s: status %d, fragment %.300s", match[1], answer.Code, fragment)
		}
	}
	if answer := b.get("/users?period=1y", "HX-Request", "true"); answer.Code != http.StatusBadRequest || strings.Contains(answer.Body.String(), "<html") {
		t.Errorf("invalid period in a fragment: status %d", answer.Code)
	}
	f.advance(16 * time.Minute)
	if answer := b.get("/users", "HX-Request", "true", refreshHeader, "true"); answer.Header().Get("HX-Redirect") != "/login" {
		t.Errorf("ended session: %v", answer.Header())
	}
}

func TestPageLinks(t *testing.T) {
	f := newFixture(t)
	f.busyHost()
	b := f.signedIn()
	for path, wants := range map[string][]string{
		"/?period=7d":                          {"/users/1001?period=7d", "/users?period=7d", "/decisions?period=7d"},
		"/users?period=7d&sort=user&order=asc": {"/users/1001?period=7d", "/users?order=asc&period=24h&sort=user", "/users?now_order=desc&now_sort=memory&order=asc&period=7d&sort=user", "/users?from=2026-12-19&order=asc&period=custom&sort=user&to=2026-12-26"},
		"/users?period=7d&now_sort=limits&now_order=asc": {
			"/users/1001?period=7d", "/users?now_order=asc&now_sort=limits&order=desc&period=24h&sort=cpu", "/users?now_order=asc&now_sort=limits&order=asc&period=7d&sort=cpu",
			"/users?now_order=desc&now_sort=limits&order=desc&period=7d&sort=cpu", "/users?now_order=asc&now_sort=user&order=desc&period=7d&sort=cpu",
		},
		"/users/1001?period=7d": {"/users?period=7d", "/users/1001?period=30d"},
		"/users":                {"/users/1001?period=24h"},
		"/processes?period=7d":  {"/users/1001?period=7d"},
	} {
		page := strings.ReplaceAll(b.get(path).Body.String(), "&amp;", "&")
		for _, want := range wants {
			if !strings.Contains(page, `href="`+want+`"`) {
				t.Errorf("%s has no link %s", path, want)
			}
		}
		for _, link := range regexp.MustCompile(`(?:href|hx-get)="(/[^"]*)"`).FindAllStringSubmatch(page, -1) {
			if answer := b.get(link[1]); answer.Code != http.StatusOK {
				t.Errorf("%s leads to %s: status %d", path, link[1], answer.Code)
			}
		}
	}
	// The form of a custom period keeps the order too.
	page := b.get("/users?period=custom&from=2026-12-20&to=2026-12-24&sort=user&order=asc").Body.String()
	for _, want := range []string{`<input type="hidden" name="sort" value="user">`, `<input type="hidden" name="order" value="asc">`} {
		if !strings.Contains(page, want) {
			t.Errorf("the period form has no %s", want)
		}
	}
}

func TestUserPage(t *testing.T) {
	nothing := func(int, reportapi.SeriesMetric, time.Time, time.Time) reportapi.Series {
		return reportapi.Series{Bucket: time.Hour}
	}
	// long ago is a user whose samples are older than any period but the longest.
	longAgo := func(f *fixture) {
		f.current = nil
		f.series = func(_ int, _ reportapi.SeriesMetric, start, end time.Time) reportapi.Series {
			if end.Sub(start) < 300*24*time.Hour {
				return reportapi.Series{Bucket: time.Hour}
			}
			return reportapi.Series{Bucket: 48 * time.Hour, Points: []reportapi.Point{{Start: start.Add(time.Hour), Value: known(1)}}}
		}
	}
	series := []string{"current users"}
	for _, metric := range reportapi.SeriesMetrics() {
		series = append(series, fmt.Sprintf("series %s [1001]", metric))
	}
	for _, tt := range []struct {
		name    string
		path    string // /users/1001 if empty.
		change  func(*fixture)
		code    int
		want    []string
		without []string
		calls   []string
	}{
		{
			name: "observed user",
			want: []string{
				"rossi", "UID 1001", "Times in Europe/Rome",
				"CPU average, cores 2.50 highest 2.50 1 of 1 samples known", "CPU limit active", "Memory limit active", "I/O limit active",
				"CPU, cores", "Processes, count", "Active limits, % of known samples", "26 Dec 2026 08:00 2.50",
				"CPU now, cores 5.20 Memory now 12.0 GiB Processes now 1,412", "CPU Points class best effort",
				"CPU yes yes no", "Memory yes no no", "I/O no no yes",
				"Read 5.0 GiB Written unknown", "Read calls 12,345 Write calls unknown", "I/O history is not stored",
			},
			without: []string{"No user", "hourly"},
			calls:   series,
		},
		{
			name: "class not known yet", change: func(f *fixture) { f.current[0].CPUPointsClass = "" },
			want: []string{"CPU Points class unknown"}, calls: series,
		},
		{
			name: "period beyond raw retention", path: "/users/1001?period=12m",
			change:  func(f *fixture) { f.status.RollupRetentionDays = 90 },
			want:    []string{"Samples older than 30 days are kept only as hourly figures", "CPU Points class and the limit values of that time are not available", "Samples older than 90 days are not kept"},
			without: []string{"No samples"},
			calls:   series,
		},
		{
			name: "both retentions alike", path: "/users/1001?period=12m",
			change:  func(f *fixture) { f.status.RollupRetentionDays = 30 },
			want:    []string{"Samples older than 30 days are not kept"},
			without: []string{"hourly"},
			calls:   series,
		},
		{
			name: "no process now", change: func(f *fixture) { f.current = nil },
			want: []string{"rossi", "No process of this user is observed now"}, without: []string{"Eligible"},
			calls: append(slices.Clone(series), "usage"),
		},
		{
			name: "name not found", change: func(f *fixture) {
				f.current, f.history = nil, map[string]error{"usage": reportapi.ErrHistoryUnavailable}
			},
			want: []string{"UID 1001", "CPU, cores"}, without: []string{"Try again"}, calls: append(slices.Clone(series), "usage"),
		},
		{
			name: "observed now but without samples", change: func(f *fixture) { f.series = nothing },
			want: []string{"rossi", "No samples of this user in this period", "Read 5.0 GiB"}, without: []string{"Unknown user", "CPU, cores", "Download CSV"},
			calls: series,
		},
		{
			name: "recorded in another period", change: longAgo,
			want: []string{"UID 1001", "No samples of this user in this period"}, without: []string{"Unknown user"},
			calls: append(slices.Clone(series), "series process_count [1001]"),
		},
		{
			name: "never recorded", path: "/users/4000", change: func(f *fixture) { f.series = nothing }, code: http.StatusNotFound,
			want: []string{"Unknown user", "ResMan has no samples of UID 4000 in the last 366 days, and no process of this user is observed now."}, without: []string{"No samples"},
			calls: append(strings.Split(strings.ReplaceAll(strings.Join(series, "|"), "1001", "4000"), "|"), "series process_count [4000]"),
		},
		{
			name: "cannot tell", change: func(f *fixture) {
				longAgo(f)
				f.history = map[string]error{"series process_count [1001]": reportapi.ErrHistoryUnavailable}
			},
			want: []string{"UID 1001", "Try again in a minute"}, without: []string{"Unknown user"}, calls: series[:4],
		},
		{
			name: "observed now without a history", change: func(f *fixture) { f.status.History = reportapi.HistoryDisabled },
			want: []string{"rossi", "METRICS_DB_ENABLED", "Read 5.0 GiB"}, calls: series[:1],
		},
		{
			name: "unknown without a history", path: "/users/4000", change: func(f *fixture) { f.status.History = reportapi.HistoryDisabled }, code: http.StatusNotFound,
			want: []string{"Unknown user", "ResMan records no history, and no process of UID 4000 is observed now."}, without: []string{"no samples"}, calls: series[:1],
		},
		{
			name: "history fails", change: func(f *fixture) { f.history = map[string]error{"series": reportapi.ErrHistoryUnavailable} },
			want: []string{"rossi", "Try again in a minute", "Read 5.0 GiB"}, calls: series[:2],
		},
		{
			name: "current state fails", change: func(f *fixture) { f.history = map[string]error{"current users": errors500} },
			want:    []string{"rossi", "CPU, cores", "Download CSV", "Now The current state cannot be read now"},
			without: []string{"secret detail", "No process of this user is observed now", "Eligible"}, calls: append(slices.Clone(series), "usage"),
		},
		{
			// It is not known whether the user has a process, so the user is not unknown.
			name: "current state fails for a user without samples", change: func(f *fixture) {
				f.series, f.history = nothing, map[string]error{"current users": errors500}
			},
			want: []string{"UID 1001", "No samples of this user in this period", "Now The current state cannot be read now"}, without: []string{"Unknown user"}, calls: series,
		},
		{
			name: "current state fails without a history", change: func(f *fixture) {
				f.status.History, f.history = reportapi.HistoryDisabled, map[string]error{"current users": errors500}
			},
			want: []string{"UID 1001", "METRICS_DB_ENABLED", "Now The current state cannot be read now"}, without: []string{"Unknown user"}, calls: series[:1],
		},
		{
			name: "daemon stops", change: func(f *fixture) {
				f.history = map[string]error{"current users": reportapi.ErrUnreachable, "series": reportapi.ErrUnreachable}
			},
			want: []string{"UID 1001", "Now ResMan is not reachable"}, calls: series[:2],
		},
		{name: "not a number", path: "/users/root", code: http.StatusNotFound, want: []string{"Unknown user"}},
		{name: "negative", path: "/users/-1", code: http.StatusNotFound, want: []string{"Unknown user"}},
		{name: "too large", path: "/users/4294967296", code: http.StatusNotFound, want: []string{"Unknown user"}},
		{name: "another spelling", path: "/users/01001", code: http.StatusNotFound, want: []string{"Unknown user"}},
		{name: "file of an invalid UID", path: "/users/root.csv", code: http.StatusNotFound, want: []string{"Unknown user"}},
		{
			name: "file of an unknown user", path: "/users/4000.csv", change: func(f *fixture) { f.series = nothing }, code: http.StatusNotFound, want: []string{"Unknown user"},
			calls: append(strings.Split(strings.ReplaceAll(strings.Join(series, "|"), "1001", "4000"), "|"), "series process_count [4000]"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, answer := visit(t, orDefault(tt.path, "/users/1001"), tt.change)
			page := text(answer.Body.String())
			if answer.Code != orDefault(tt.code, http.StatusOK) || answer.Header().Get("Content-Disposition") != "" {
				t.Errorf("status %d, %v", answer.Code, answer.Header())
			}
			for _, want := range tt.want {
				if !strings.Contains(page, want) {
					t.Errorf("no %q", want)
				}
			}
			for _, without := range tt.without {
				if strings.Contains(page, without) {
					t.Errorf("unexpected %q", without)
				}
			}
			if !slices.Equal(f.calls, tt.calls) {
				t.Errorf("calls = %q, want %q", f.calls, tt.calls)
			}
			if t.Failed() {
				t.Logf("page: %s", page)
			}
		})
	}
}

// The file has no current state, so it does not need it.
func TestUserCSVWithoutCurrentState(t *testing.T) {
	f, answer := visit(t, "/users/1001.csv", func(f *fixture) { f.history = map[string]error{"current users": errors500} })
	if answer.Code != http.StatusOK || !strings.HasPrefix(answer.Body.String(), "interval_start,") || strings.Count(answer.Body.String(), "\n") < 2 {
		t.Errorf("status %d: %s", answer.Code, text(answer.Body.String()))
	}
	if log := f.logged(); !strings.Contains(log, `request="current users"`) || strings.Contains(log, "request=series") {
		t.Errorf("the log names another request:\n%s", log)
	}
}

// Finding a name is not worth a long wait.
func TestSlowUserName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		f, answer := visit(t, "/users/1001", func(f *fixture) { f.current, f.slowUsage = nil, true })
		page := text(answer.Body.String())
		if answer.Code != http.StatusOK || !strings.Contains(page, "UID 1001") || !strings.Contains(page, "CPU, cores") || strings.Contains(page, "rossi") {
			t.Errorf("status %d: %s", answer.Code, page)
		}
		if waited := time.Since(started); waited > 5*time.Second {
			t.Errorf("the page waited %v for a name", waited)
		}
		if !strings.Contains(f.logged(), `request="user name"`) {
			t.Errorf("the log does not tell why the name is missing:\n%s", f.logged())
		}
	})
}

// A chart is a part of "Over time" on the page of a user, but not on the Overview.
func TestHeadingsOfCharts(t *testing.T) {
	for path, want := range map[string]string{"/": `<h2 class="card-title">Host CPU, %</h2>`, "/?period=7d": `<h2 class="card-title">CPU by user, cores</h2>`, "/users/1001": `<h3 class="card-title">CPU, cores</h3>`} {
		if _, answer := visit(t, path, nil); !strings.Contains(answer.Body.String(), want) {
			t.Errorf("%s has no %s", path, want)
		}
	}
}

var errors500 = fmt.Errorf("answered 500 secret detail")

func TestUserTotals(t *testing.T) {
	points := []reportapi.Point{
		{Value: many(4, 2, 10, 7)}, {Value: reportapi.Aggregate{Samples: 3}}, {Value: many(1, 1, 2, 2)},
	}
	sum := total(points)
	if sum.Samples != 8 || sum.Known != 3 || *sum.Average() != 4 || *sum.Max != 7 || *sum.Min != 0 {
		t.Errorf("total = %+v", sum)
	}
	if none := total(points[1:2]); none.Samples != 3 || none.Known != 0 || none.Average() != nil || none.Max != nil {
		t.Errorf("total without values = %+v", none)
	}
}

// The daemon can compact old samples between two requests of a page.
func TestUserSeriesOfDifferentWidths(t *testing.T) {
	_, answer := visit(t, "/users/1001.csv", func(f *fixture) {
		f.series = func(_ int, metric reportapi.SeriesMetric, _, end time.Time) reportapi.Series {
			bucket := time.Hour
			if metric == reportapi.MetricIOLimited {
				bucket = 2 * time.Hour
			}
			return reportapi.Series{Bucket: bucket, Points: []reportapi.Point{{Start: end.Add(-bucket), Value: known(1)}}}
		}
	})
	if answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), "Try again") {
		t.Errorf("status %d: %s", answer.Code, text(answer.Body.String()))
	}
}
