package web

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// visit signs in, gives the host a history and returns its answer for a path.
func visit(t *testing.T, path string, change func(*fixture)) (*fixture, *httptest.ResponseRecorder) {
	t.Helper()
	f := newFixture(t)
	b := f.signedIn()
	f.advance(statusLifetime)
	f.busyHost()
	if change != nil {
		change(f)
	}
	return f, b.get(path)
}

func TestCSV(t *testing.T) {
	for cell, want := range map[string]string{
		"=1+1": "'=1+1", "+cmd": "'+cmd", "-cmd": "'-cmd", "@SUM(A1)": "'@SUM(A1)", "\tx": "'\tx", "\rx": "'\rx", "\nx": "'\nx",
		"-5": "-5", "+5": "+5", "-5.25": "-5.25", "0": "0", "-5+3": "'-5+3", "-": "'-", "-1e5": "'-1e5", "=5": "'=5",
		// A program that trims cells would see the formula.
		"  =1+1": "'  =1+1", "\u00a0@x": "'\u00a0@x", "\u200b=1": "'\u200b=1", "\x00=1": "'\x00=1", " rossi": " rossi",
		"＝1+1": "'＝1+1", // Excel reads the wide forms alike in some languages.
		// A spreadsheet that is set to semicolons or tabs splits the line in other places.
		"a;=1": "a;'=1", "a;-5": "a;'-5", ";+x": ";'+x", "a;;@x": "a;;'@x", "a\t=1": "a\t'=1", "a\n=1": "a\n'=1", "a\r=1": "a\r'=1",
		"a; \t =1": "a; \t '=1", "a;\t=1": "a;\t'=1", "a;\u200b\x00=1": "a;\u200b\x00'=1", "a;=1;=2": "a;'=1;'=2",
		`a;"=1`: `a;"'=1`, `a;" "" -x`: `a;" "" '-x`, `"=1`: `'"=1`, "a;＝1": "a;'＝1", "a\t＠x": "a\t'＠x",
		"\t=1": "'\t'=1", " \t=1": "' \t'=1", "=1;=2": "'=1;'=2",
		"a;b": "a;b", "x;y=z": "x;y=z", "a; b-c": "a; b-c", ";": ";", "a;": "a;", "a\xff;b": "a\xff;b", "\xff;=1": "\xff;'=1",
		"": "", "rossi": "rossi", "a=b": "a=b", "niccolò 山田": "niccolò 山田", "/usr/bin/x -c": "/usr/bin/x -c", "'=x": "'=x",
	} {
		var content bytes.Buffer
		if err := writeCSV(&content, []string{"name", "next"}, [][]string{{cell, "x"}}); err != nil {
			t.Fatal(err)
		}
		// The reader turns "\r\n" into "\n", but no cell here has that.
		rows, err := csv.NewReader(&content).ReadAll()
		if err != nil || len(rows) != 2 || rows[1][0] != want || rows[1][1] != "x" {
			t.Errorf("%q becomes %q, %v; want %q", cell, rows, err, want)
		}
	}
	// The reader above cannot tell these from a single "\n".
	for cell, want := range map[string]string{"a\r\n=1": "a\r\n'=1", "\r\n=1": "'\r\n'=1", "a\r\nb": "a\r\nb"} {
		if got := neutralCell(cell); got != want {
			t.Errorf("%q becomes %q, want %q", cell, got, want)
		}
	}
	var content bytes.Buffer
	if err := writeCSV(&content, []string{"a", "b"}, [][]string{{`x,"y"`, ""}, {"two\nlines", "é"}}); err != nil {
		t.Fatal(err)
	}
	if want := "a,b\n\"x,\"\"y\"\"\",\n\"two\nlines\",é\n"; content.String() != want {
		t.Errorf("file = %q, want %q", content.String(), want)
	}
	if err := writeCSV(brokenWriter{}, []string{"a"}, nil); err == nil {
		t.Error("a failed write is not reported")
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken") }

func TestCSVFileName(t *testing.T) {
	end := time.Date(2026, 12, 26, 10, 0, 5, 0, time.UTC)
	day := Period{Key: "24h", Start: end.Add(-24 * time.Hour), End: end}
	custom := Period{Key: customPeriod, Start: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)}
	for _, tt := range []struct {
		host       string
		period     Period
		incomplete bool
		want       string
	}{
		{"host01.example.org", day, false, "resman_host01.example.org_users_24h_until_20261226T1000.csv"},
		{"host01", day, true, "resman_host01_users_24h_until_20261226T1000_incomplete.csv"},
		{"host01", custom, false, "resman_host01_users_2026-12-01_to_2026-12-05.csv"},
		{"a\"b;\r\n../x é", day, false, "resman_a-b-..-x-_users_24h_until_20261226T1000.csv"},
		{"", day, false, "resman_host_users_24h_until_20261226T1000.csv"},
		{strings.Repeat("a", 300), day, false, "resman_" + strings.Repeat("a", 64) + "_users_24h_until_20261226T1000.csv"},
	} {
		if got := csvFileName(tt.host, "users", tt.period, tt.incomplete); got != tt.want {
			t.Errorf("name for %q = %q, want %q", tt.host, got, tt.want)
		}
	}
}

func TestCSVDownloads(t *testing.T) {
	const day = "_24h_until_20261226T1000.csv\""
	for _, tt := range []struct {
		path, name string
		change     func(*fixture)
		want       string // The whole file.
		page       string // In the log.
	}{
		{
			path: "/users.csv?sort=user&order=asc", name: "users" + day, page: "users",
			change: func(f *fixture) { f.usage.Users[0].Username = `=HYPERLINK("http://x")` },
			want: "uid,username,cpu_average_cores,cpu_max_cores,memory_average_bytes,memory_max_bytes,processes_average,cpu_limit_active_percent,memory_limit_active_percent,io_limit_active_percent,cpu_known_samples,recorded_samples\n" +
				"1001,\"'=HYPERLINK(\"\"http://x\"\")\",5.200,8.700,13421772800,17179869184,14.250,34.200,0.000,12.500,2740,2740\n" +
				"1002,bianchi,1.300,3.000,,,,0.000,,,2610,2640\n",
		},
		{
			path: "/users/1001.csv", name: "user-1001" + day, page: "user-1001",
			change: func(f *fixture) {
				f.series = func(_ int, metric reportapi.SeriesMetric, _, end time.Time) reportapi.Series {
					points := []reportapi.Point{{Start: end.Add(-3 * time.Hour), Value: known(1)}}
					if metric == reportapi.MetricMemoryBytes {
						points[0].Value = reportapi.Aggregate{Samples: 1}
					}
					return reportapi.Series{Bucket: 8 * time.Hour, Points: points}
				}
			},
			want: "interval_start,cpu_average_cores,memory_average_bytes,processes_average,cpu_limit_active_percent,memory_limit_active_percent,io_limit_active_percent\n" +
				"2026-12-25T07:00:05+01:00,,,,,,\n2026-12-25T15:00:05+01:00,,,,,,\n2026-12-25T23:00:05+01:00,,,,,,\n2026-12-26T07:00:05+01:00,0.010,,1.000,100.000,100.000,100.000\n",
		},
		{
			path: "/decisions.csv", name: "decisions" + day, page: "decisions",
			change: func(f *fixture) {
				f.decisions = reportapi.Decisions{Decisions: []reportapi.Decision{
					{
						SessionID: "s", CycleID: 7, Cycles: 120, FirstFinishedAt: f.now.Add(-2 * time.Hour), StartedAt: f.now.Add(-time.Hour - time.Second), FinishedAt: f.now.Add(-time.Hour), DurationMs: 1000, Trigger: "psi",
						Outcome: "success", Decision: "ACTIVATE_LIMITS", Reason: "@reason", EnforcementMode: "systemd_native",
						RequestedIntent: "activate", AppliedAction: "none", BlockReason: "realtime_admission_protected",
						HostCPUPercent: pointer(81.0), EligibleCPUPercent: pointer(640.0), ObservedUsers: pointer(3), CPULimitedUsers: 2, CPULimitsActive: true,
					},
					{SessionID: "s", CycleID: 8, StartedAt: f.now.Add(-time.Second), FinishedAt: f.now.Add(-time.Second), Outcome: "failed", FailedStage: "collect_metrics", FailureKind: "stage_error", FailureCause: "timeout"},
				}}
			},
			want: "first_finished_at,finished_at,cycles,started_at,duration_ms,trigger,outcome,failed_stage,failure_kind,failure_cause,decision,reason,enforcement_mode,requested,applied,block_reason,host_cpu_percent,eligible_cpu_cores,observed_users,cpu_limited_users,cpu_limits_active,session_id,cycle_id\n" +
				"2026-12-26T10:00:04+01:00,2026-12-26T10:00:04+01:00,1,2026-12-26T10:00:04+01:00,0,,failed,collect_metrics,stage_error,timeout,,,,,,,,,,0,false,s,8\n" +
				"2026-12-26T08:00:05+01:00,2026-12-26T09:00:05+01:00,120,2026-12-26T09:00:04+01:00,1000,psi,success,,,,ACTIVATE_LIMITS,'@reason,systemd_native,activate,none,realtime_admission_protected,81.000,6.400,3,2,true,s,7\n",
		},
		{
			path: "/processes.csv", name: "processes" + day, page: "processes",
			change: func(f *fixture) { f.processes.Processes[0].Executable = pointer("-c calc") },
			want: "executable,pid,uid,username,runtime_seconds,cpu_average_cores,cpu_covered_seconds,memory_source,memory_bytes,memory_average_bytes,memory_covered_seconds,samples,gaps,executable_changes,first_observed_at,activity_since,last_seen_at,boot_id,start_ticks\n" +
				"'-c calc,4242,1001,rossi,93784.000,2.500,7500.000,pss,1073741824,536870912,7200.000,250,3,1,2026-12-25T09:00:05+01:00,2026-12-25T10:00:05+01:00,2026-12-26T10:00:05+01:00,boot,18446744073709551615\n" +
				",77,1009,,,,0.000,,,,0.000,1,0,0,2026-12-26T09:00:05+01:00,2026-12-26T09:00:05+01:00,2026-12-26T09:00:05+01:00,boot,5\n",
		},
	} {
		t.Run(tt.path, func(t *testing.T) {
			f, answer := visit(t, tt.path, tt.change)
			if answer.Code != http.StatusOK || answer.Body.String() != tt.want {
				t.Errorf("status %d, file\n%s\nwant\n%s", answer.Code, answer.Body, tt.want)
			}
			if got, want := answer.Header().Get("Content-Disposition"), `attachment; filename="resman_host01_`+tt.name; got != want {
				t.Errorf("Content-Disposition = %s, want %s", got, want)
			}
			if got := answer.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
				t.Errorf("Content-Type = %s", got)
			}
			if want := `msg="CSV download" account=anna remote=` + testRemote + " page=" + tt.page + " period=24h\n"; !strings.Contains(f.logged(), want) {
				t.Errorf("the log has no %q:\n%s", want, f.logged())
			}
		})
	}
}

func TestCSVLogEscapesControlCharacters(t *testing.T) {
	f := newFixture(t)
	f.answerWith(func(context.Context, authcheck.Request) (authcheck.Response, error) {
		return authcheck.Response{Outcome: authcheck.OutcomeAccepted, Username: "an\nna\x1b[2J", Generation: "g1"}, nil
	})
	f.busyHost()
	f.signedIn().get("/users.csv?period=7d")
	if want := `account="an\nna\x1b[2J" remote=` + testRemote + " page=users period=7d\n"; !strings.Contains(f.logged(), want) {
		t.Errorf("the log has no %q:\n%s", want, f.logged())
	}
}

// The daemon returns a bounded number of rows. A file must not look complete then.
func TestIncompleteCSV(t *testing.T) {
	for _, tt := range []struct {
		page, note string
		change     func(*fixture)
	}{
		{"users", "Only the 2 users with most CPU of 1,200 are listed", func(f *fixture) { f.usage.TotalUsers, f.usage.Truncated = 1200, true }},
		{"decisions", "Only the latest 5 decisions were read, back to 26 Dec 2026 07:00", func(f *fixture) { f.decisions.LimitReached = true }},
		{"processes", "Only the 2 processes seen last were read, back to 26 Dec 2026 09:00", func(f *fixture) { f.processes.LimitReached = true }},
	} {
		t.Run(tt.page, func(t *testing.T) {
			for _, incomplete := range []bool{false, true} {
				change := func(f *fixture) {
					if incomplete {
						tt.change(f)
					}
				}
				_, page := visit(t, "/"+tt.page, change)
				if words := text(page.Body.String()); strings.Contains(words, tt.note) != incomplete || strings.Contains(words, "Download CSV (incomplete)") != incomplete || !strings.Contains(words, "Download CSV") {
					t.Errorf("incomplete %v: %s", incomplete, words)
				}
				// It is read again, so it can differ from the page.
				if words := text(page.Body.String()); strings.Contains(words, "CSV file has the same") || strings.Contains(words, "The CSV file is read again") != incomplete {
					t.Errorf("incomplete %v: wrong promise about the file: %s", incomplete, words)
				}
				_, file := visit(t, "/"+tt.page+".csv", change)
				if name := file.Header().Get("Content-Disposition"); strings.HasSuffix(name, "_incomplete.csv\"") != incomplete {
					t.Errorf("incomplete %v: %s", incomplete, name)
				}
				records, err := csv.NewReader(file.Body).ReadAll()
				if err != nil || len(records) < 3 {
					t.Errorf("the file is not plain CSV: %q, %v", records, err)
				}
			}
		})
	}
}

// Whatever fails, the answer is a page and never a file.
func TestCSVFailures(t *testing.T) {
	first := map[string]string{"/users.csv": "usage", "/users/1001.csv": "series", "/decisions.csv": "decisions", "/processes.csv": "processes"}
	for path, call := range first {
		for _, tt := range []struct {
			name, query string
			change      func(*fixture)
			code        int
			want        string
		}{
			{"failed request", "", func(f *fixture) { f.history = map[string]error{call: reportapi.ErrHistoryUnavailable} }, 503, "Try again in a minute"},
			{"too much history", "", func(f *fixture) { f.history = map[string]error{call: reportapi.ErrHistoryTooLarge} }, 503, "Choose a shorter period"},
			{"unexpected answer", "", func(f *fixture) { f.history = map[string]error{call: errors.New("secret detail")} }, 503, "The log of resman-report"},
			{"daemon away", "", func(f *fixture) { f.statusErr = fmt.Errorf("%w: refused", reportapi.ErrUnreachable) }, 503, "ResMan is not reachable"},
			{"no history", "", func(f *fixture) { f.status.History = reportapi.HistoryDisabled }, 503, "METRICS_DB_ENABLED"},
			{"database not opened", "", func(f *fixture) { f.status.History = reportapi.HistoryUnavailable }, 503, "could not open the metrics database"},
			{"invalid period", "?period=1y", nil, 400, "This period is not known"},
		} {
			t.Run(path+" "+tt.name, func(t *testing.T) {
				f, answer := visit(t, path+tt.query, tt.change)
				page := text(answer.Body.String())
				if answer.Code != tt.code || !strings.Contains(page, tt.want) || strings.Contains(page, "secret detail") {
					t.Errorf("status %d: %s", answer.Code, page)
				}
				if answer.Header().Get("Content-Disposition") != "" || answer.Header().Get("Content-Type") != "text/html; charset=utf-8" {
					t.Errorf("headers = %v", answer.Header())
				}
				if strings.Contains(f.logged(), "CSV download") {
					t.Error("a download that failed is logged as one")
				}
			})
		}
		t.Run(path+" without a session", func(t *testing.T) {
			f := newFixture(t)
			f.busyHost()
			answer := f.browser().get(path)
			if answer.Code != http.StatusSeeOther || answer.Header().Get("Location") != "/login" || answer.Header().Get("Content-Disposition") != "" || len(f.calls) != 0 {
				t.Errorf("status %d, %v after %q", answer.Code, answer.Header(), f.calls)
			}
		})
	}
}

// With a "download" attribute, a browser would save the sign-in page as a CSV file when
// the session has ended.
func TestDownloadLinksArePlainLinks(t *testing.T) {
	for _, path := range []string{"/users", "/users/1001", "/decisions", "/processes"} {
		_, answer := visit(t, path+"?period=7d&sort=memory&order=asc", nil)
		page := answer.Body.String()
		if strings.Contains(page, " download") || !strings.Contains(page, `href="`+path+`.csv?`) {
			t.Errorf("%s: no plain link to the CSV file", path)
		}
	}
}

// The way back leads to the page as it was.
func TestWayBackFromFailedCSV(t *testing.T) {
	for path, want := range map[string]string{
		"/users.csv?period=7d&sort=user&order=asc":                "/users?order=asc&period=7d&sort=user",
		"/users.csv?period=1y&sort=user&order=asc":                "/users?order=asc&sort=user",
		"/users/1001.csv?period=7d":                               "/users/1001?period=7d",
		"/decisions.csv?period=7d":                                "/decisions?period=7d",
		"/decisions.csv?period=7d&before=2026-12-26T08:00:05.12Z": "/decisions?before=2026-12-26T08%3A00%3A05.12Z&period=7d",
		"/decisions.csv?period=7d&before=yesterday":               "/decisions?period=7d",
		"/decisions.csv?period=1y&before=2026-12-26T08:00:05.12Z": "/decisions",
	} {
		_, answer := visit(t, path, func(f *fixture) { f.status.History = reportapi.HistoryDisabled })
		page := strings.ReplaceAll(answer.Body.String(), "&amp;", "&")
		if answer.Code == http.StatusOK || !strings.Contains(page, `<a href="`+want+`">Back</a>`) {
			t.Errorf("%s: status %d, no way back to %s", path, answer.Code, want)
		}
	}
}

func TestEmptyListsAsCSV(t *testing.T) {
	_, answer := visit(t, "/users.csv", func(f *fixture) { f.usage = reportapi.Usage{} })
	lines := strings.Split(answer.Body.String(), "\n")
	if answer.Code != http.StatusOK || !slices.Equal(lines[1:], []string{""}) || !strings.HasPrefix(lines[0], "uid,") {
		t.Errorf("status %d, %q", answer.Code, lines)
	}
}
