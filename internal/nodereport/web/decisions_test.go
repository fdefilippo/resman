package web

import (
	"encoding/csv"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

func TestDecisionsAndProcesses(t *testing.T) {
	outcomes := func(f *fixture) {
		f.decisions.Decisions = nil
		for i, outcome := range []string{"success", "degraded", "failed", "cancelled", "suspended"} {
			cycle := reportapi.Decision{
				FinishedAt: f.now.Add(time.Duration(i-10) * time.Minute), Outcome: outcome, Decision: "ACTIVATE_LIMITS", Reason: "Reason " + outcome,
				RequestedIntent: "activate", AppliedAction: "activate", BlockReason: "none", HostCPUPercent: pointer(81.0), EligibleCPUPercent: pointer(640.0),
			}
			if outcome == "failed" {
				cycle = reportapi.Decision{FinishedAt: cycle.FinishedAt, Outcome: outcome, FailedStage: "collect_metrics", FailureCause: "timeout,topology_changed", RequestedIntent: "none", AppliedAction: "none", BlockReason: "none"}
			}
			f.decisions.Decisions = append(f.decisions.Decisions, cycle)
		}
		f.decisions.Decisions[0].AppliedAction, f.decisions.Decisions[0].BlockReason = "none", "realtime_admission_protected"
	}
	for _, tt := range []struct {
		name, path string
		change     func(*fixture)
		want       []string
		without    []string
	}{
		{
			name: "every outcome", path: "/decisions", change: outcomes,
			want: []string{
				"Requested Applied",
				// The latest first.
				"26 Dec 2026 09:54:05 26 Dec 2026 09:54:05 1 cycle activate Reason suspended suspended activate activate none 81.0 % 6.40 " +
					"26 Dec 2026 09:53:05 26 Dec 2026 09:53:05 1 cycle activate Reason cancelled cancelled activate activate none 81.0 % 6.40 " +
					"26 Dec 2026 09:52:05 26 Dec 2026 09:52:05 1 cycle no decision no reason recorded failed at collect_metrics a time limit was exceeded; user sessions started or ended during the cycle none none none unknown unknown " +
					"26 Dec 2026 09:51:05 26 Dec 2026 09:51:05 1 cycle activate Reason degraded degraded cause not recorded activate activate none 81.0 % 6.40 " +
					"26 Dec 2026 09:50:05 26 Dec 2026 09:50:05 1 cycle activate Reason success success activate none realtime_admission_protected 81.0 % 6.40",
			},
		},
		{
			name: "every decision is listed", path: "/decisions",
			want: []string{"maintain Nothing changed", "CPU 82.0% of host", "CPU 81.0% of host"}, without: []string{"are not kept"},
		},
		{
			name: "repeated cycles", path: "/decisions", change: func(f *fixture) {
				normal := reportapi.Decision{Outcome: "success", Decision: "MAINTAIN_CURRENT_STATE", Reason: "All resources within normal range", RequestedIntent: "maintain", AppliedAction: "maintain", BlockReason: "none"}
				before, after := normal, normal
				before.SessionID, before.Cycles, before.FirstFinishedAt, before.FinishedAt = "a", 1200, f.now.Add(-12*time.Hour), f.now.Add(-2*time.Hour)
				after.SessionID, after.Cycles, after.FirstFinishedAt, after.FinishedAt = "b", 119, f.now.Add(-time.Hour), f.now.Add(-time.Minute)
				f.decisions.Decisions = []reportapi.Decision{before, after}
			},
			want: []string{
				"26 Dec 2026 09:00:05 26 Dec 2026 09:59:05 119 cycles maintain after restart All resources within normal range",
				"25 Dec 2026 22:00:05 26 Dec 2026 08:00:05 1,200 cycles maintain All resources within normal range",
			},
		},
		{name: "old decisions", path: "/decisions?period=12m", want: []string{"Decisions older than 30 days are not kept"}},
		{
			name: "no decisions", path: "/decisions?period=12m", change: func(f *fixture) { f.decisions = reportapi.Decisions{} },
			want: []string{"No control cycle was recorded in this period", "Decisions older than 30 days are not kept"}, without: []string{"Download CSV"},
		},
		{
			name: "gaps and unknown values", path: "/processes",
			want: []string{
				"/usr/bin/simulate PID 4242 rossi UID 1001 1 d 2 h 2.50 2 h 5 min 512.0 MiB PSS 2 h 0 min 3 26 Dec 2026 10:00",
				"unknown PID 77 UID 1009 unknown unknown 0 s unknown 0 s 0 26 Dec 2026 09:00",
				"at least 1 hour",
			},
			without: []string{"are not kept"},
		},
		{
			name: "outside the period", path: "/processes?period=custom&from=2026-12-20&to=2026-12-24",
			want: []string{"No long process was observed in this period"}, without: []string{"simulate", "Download CSV", "could not be read"},
		},
		{
			// All rows are of processes that came after the period, so older ones are missing.
			name: "newer processes fill the answer", path: "/processes?period=custom&from=2026-12-20&to=2026-12-24",
			change: func(f *fixture) { f.processes.LimitReached = true },
			want:   []string{"The processes of this period could not be read", "at most 1,000", "back to 26 Dec 2026 09:00"}, without: []string{"was observed in this period", "simulate", "CSV"},
		},
		{
			// The answer goes back beyond the start of the period, so there was none in it.
			name: "none among all of the period", path: "/processes?period=custom&from=2026-12-26&to=2026-12-26",
			change: func(f *fixture) {
				f.processes.LimitReached = true
				f.processes.Processes = f.processes.Processes[1:]
				f.processes.Processes[0].FirstObservedAt, f.processes.Processes[0].LastSeenAt = f.now.Add(-30*time.Hour), f.now.Add(-20*time.Hour)
			},
			want: []string{"No long process was observed in this period"}, without: []string{"could not be read"},
		},
		{
			name: "before the period", path: "/processes?period=custom&from=2026-12-26&to=2026-12-26",
			change: func(f *fixture) { f.processes.Processes[1].LastSeenAt = f.now.Add(-20 * time.Hour) },
			want:   []string{"simulate"}, without: []string{"UID 1009"},
		},
		{
			// The last one read was seen before the period, so none of the period is missing.
			name: "limit reached before the period", path: "/processes",
			change: func(f *fixture) {
				f.processes.LimitReached = true
				f.processes.Processes[1].LastSeenAt = f.now.Add(-25 * time.Hour)
			},
			want: []string{"simulate"}, without: []string{"incomplete", "Only the"},
		},
		{name: "old processes", path: "/processes?period=12m", want: []string{"last seen more than 30 days ago are not kept"}},
		{
			name: "names not found", path: "/processes", change: func(f *fixture) { f.history = map[string]error{"current users": reportapi.ErrHistoryUnavailable} },
			want: []string{"PID 4242 UID 1001"}, without: []string{"Try again"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, answer := visit(t, tt.path, tt.change)
			page := text(answer.Body.String())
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
			if t.Failed() {
				t.Logf("status %d, page: %s", answer.Code, page)
			}
		})
	}
	f, _ := visit(t, "/processes", nil)
	if want := "processes of at least 1h0m0s, 1000 rows"; len(f.calls) == 0 || f.calls[0] != want {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
}

func TestUnreadProcessesAsCSV(t *testing.T) {
	f, answer := visit(t, "/processes.csv?period=custom&from=2026-12-20&to=2026-12-24", func(f *fixture) { f.processes.LimitReached = true })
	page := text(answer.Body.String())
	if answer.Code != http.StatusServiceUnavailable || !strings.Contains(page, "The processes of this period could not be read") || strings.Contains(page, "was observed in this period") {
		t.Errorf("status %d: %s", answer.Code, page)
	}
	if answer.Header().Get("Content-Disposition") != "" || strings.Contains(f.logged(), "CSV download") {
		t.Errorf("a file without the processes was sent: %v", answer.Header())
	}
}

var (
	olderLink  = regexp.MustCompile(`<a href="([^"]+)">Older decisions</a>`)
	latestLink = regexp.MustCompile(`<a href="([^"]+)">Latest decisions</a>`)
	csvLink    = regexp.MustCompile(`href="(/decisions\.csv[^"]+)"`)
	cycleTimes = regexp.MustCompile(`<th scope="row">26 Dec 2026<div>([0-9:]+)</div>`)
)

// match returns what the pattern finds in a page, or "".
func match(pattern *regexp.Regexp, page string) string {
	if found := pattern.FindStringSubmatch(page); found != nil {
		return strings.ReplaceAll(found[1], "&amp;", "&")
	}
	return ""
}

func listedCycles(page string) []string {
	var times []string
	for _, found := range cycleTimes.FindAllStringSubmatch(page, -1) {
		times = append(times, found[1])
	}
	return times
}

func TestOlderDecisions(t *testing.T) {
	f := newFixture(t)
	b := f.signedIn()
	f.advance(statusLifetime)
	f.busyHost()
	f.maxCycles = 2
	f.decisions.Decisions[3].FinishedAt = f.decisions.Decisions[3].FinishedAt.Add(123456789)
	f.decisions.Decisions[3].FirstFinishedAt = f.decisions.Decisions[3].FinishedAt.Add(-10 * time.Minute)
	start, path := f.now.Add(-24*time.Hour), "/decisions"
	// The first bound has nanoseconds: a rounded one would lose or repeat a cycle. It is the
	// first cycle of a decision that several cycles repeated.
	pages := []struct {
		cycles []string
		end    time.Time
	}{
		{[]string{"09:01:05", "08:50:05"}, f.now},
		{[]string{"08:30:05", "08:00:05"}, f.decisions.Decisions[3].FirstFinishedAt},
		{[]string{"07:00:05"}, f.decisions.Decisions[1].FinishedAt},
	}
	for i, want := range pages {
		answer := b.get(path)
		page := answer.Body.String()
		if got := listedCycles(page); answer.Code != http.StatusOK || !slices.Equal(got, want.cycles) {
			t.Fatalf("page %d: status %d, cycles %q, want %q", i, answer.Code, got, want.cycles)
		}
		if got := f.asked[len(f.asked)-1]; !got.start.Equal(start) || !got.end.Equal(want.end) || got.limit != reportapi.MaxRows {
			t.Errorf("page %d asked for %v, want %v to %v and %d cycles", i, got, start, want.end, reportapi.MaxRows)
		}
		words, history := text(page), page[strings.Index(page, `<section id="history"`):]
		if older := match(olderLink, history); (older == "") != (i == len(pages)-1) {
			t.Errorf("page %d: link to older cycles %q", i, older)
		}
		if latest := match(latestLink, history); latest != map[bool]string{true: "/decisions?period=24h"}[i > 0] {
			t.Errorf("page %d: link to the latest cycles %q", i, latest)
		}
		if refreshed := strings.Contains(page, "hx-trigger") || strings.Contains(words, "again every"); refreshed != (i == 0) {
			t.Errorf("page %d: refreshed %v", i, refreshed)
		}
		if strings.Contains(words, "Only the latest") != (i == 0) || strings.Contains(words, "Only the last 2 decisions before 26 Dec 2026 08:50:05 were read, back to 26 Dec 2026 08:00.") != (i == 1) {
			t.Errorf("page %d: wrong note about the limit: %s", i, words)
		}
		for _, link := range regexp.MustCompile(`href="(/decisions\?[^"]*)">(?:24 h|7 d|Custom)`).FindAllStringSubmatch(page, -1) {
			if strings.Contains(link[1], "before") {
				t.Errorf("page %d: the link to a period keeps the bound: %s", i, link[1])
			}
		}
		if strings.Contains(page, `name="before"`) {
			t.Errorf("page %d: the period form keeps the bound", i)
		}

		// The file has the cycles of the page, and its name tells which ones.
		file := b.get(match(csvLink, page))
		rows, err := csv.NewReader(file.Body).ReadAll()
		if err != nil || len(rows) != len(want.cycles)+1 {
			t.Fatalf("page %d: file %q, %v", i, rows, err)
		}
		for j, cycle := range want.cycles {
			if !strings.Contains(rows[j+1][0], cycle) {
				t.Errorf("page %d: row %d of the file is %s, want %s", i, j, rows[j+1][0], cycle)
			}
		}
		name, bound := file.Header().Get("Content-Disposition"), "_before_"+want.end.Add(time.Hour).Format("20060102T150405")
		if strings.Contains(name, bound) != (i > 0) || strings.Contains(name, "_before_") != (i > 0) || strings.Contains(name, "incomplete") != (i < len(pages)-1) {
			t.Errorf("page %d: file name %s", i, name)
		}
		if entry := "page=decisions period=24h before=" + want.end.Format(time.RFC3339Nano) + "\n"; strings.Contains(f.logged(), entry) != (i > 0) {
			t.Errorf("page %d: log entry %q in\n%s", i, entry, f.logged())
		}
		path = match(olderLink, history)
	}
}

func TestBoundsOfOlderDecisions(t *testing.T) {
	const day = "2026-12-25T09:00:05Z" // The start of the last 24 hours.
	for _, tt := range []struct {
		name, query string
		change      func(*fixture)
		code        int
		want        []string
		without     []string
		asked       int
	}{
		{
			// The latest page had exactly as many cycles as one answer can have.
			name: "nothing left", query: "before=2026-12-26T06:00:05Z",
			want: []string{"No older decisions in this period", "Latest decisions"}, without: []string{"No control cycle was recorded", "Download CSV", "again every"}, asked: 1,
		},
		{name: "at the start", query: "before=" + day, want: []string{"No older decisions in this period", "Latest decisions"}, without: []string{"Download CSV"}},
		{name: "before the start", query: "before=2026-12-20T00:00:00Z", want: []string{"No older decisions in this period"}},
		{name: "just after the start", query: "before=2026-12-25T09:00:05.000000001Z", want: []string{"No older decisions in this period"}, asked: 1},
		{name: "at the end", query: "before=2026-12-26T09:00:05Z", want: []string{"09:01:05"}, asked: 1},
		{name: "another zone", query: "before=2026-12-26T08%3A30%3A05%2B01%3A00", want: []string{"08:00:05", "Latest decisions"}, without: []string{"09:00:05"}, asked: 1},
		{name: "after the end", query: "before=2026-12-26T09:00:05.000000001Z", code: 400, want: []string{"does not have a valid time"}},
		{name: "not a time", query: "before=yesterday", code: 400, want: []string{"does not have a valid time"}},
		{name: "a day only", query: "before=2026-12-26", code: 400, want: []string{"does not have a valid time"}},
		{name: "with an invalid period", query: "before=yesterday&period=1y", code: 400, want: []string{"This period is not known"}},
		{name: "empty", query: "before=", want: []string{"09:01:05"}, without: []string{"Latest decisions"}, asked: 1},
		{
			name: "daemon away", query: "before=2026-12-26T08:00:05Z", change: func(f *fixture) { f.statusErr = reportapi.ErrUnreachable },
			want: []string{"ResMan is not reachable"},
		},
		{
			name: "daemon stops", query: "before=2026-12-26T08:00:05Z", change: func(f *fixture) { f.history = map[string]error{"decisions": reportapi.ErrUnreachable} },
			want: []string{"ResMan is not reachable", "Latest decisions"}, asked: 1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, answer := visit(t, "/decisions?"+tt.query, tt.change)
			page := text(answer.Body.String())
			if answer.Code != orDefault(tt.code, http.StatusOK) || len(f.asked) != tt.asked {
				t.Errorf("status %d after %d requests", answer.Code, len(f.asked))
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
			// The retry must ask for the same cycles.
			if retry := `hx-get="/decisions?before=2026-12-26T08%3A00%3A05Z&amp;period=24h" hx-trigger="every 30s"`; strings.Contains(answer.Body.String(), retry) != strings.HasPrefix(tt.name, "daemon") {
				t.Errorf("wrong retry, want %s", retry)
			}
			if t.Failed() {
				t.Logf("page: %s", page)
			}

			if strings.HasPrefix(tt.name, "daemon") {
				return
			}
			f, file := visit(t, "/decisions.csv?"+tt.query, tt.change)
			if sent := file.Header().Get("Content-Disposition") != ""; file.Code != orDefault(tt.code, http.StatusOK) || sent != (tt.code == 0) || len(f.asked) != tt.asked {
				t.Errorf("CSV: status %d, %v after %d requests", file.Code, file.Header(), len(f.asked))
			}
			if tt.code != 0 && !strings.Contains(text(file.Body.String()), tt.want[0]) {
				t.Errorf("CSV: %s", text(file.Body.String()))
			}
		})
	}
}

func TestFormatDuration(t *testing.T) {
	for seconds, want := range map[float64]string{0: "0 s", 59.6: "59 s", 60: "1 min 0 s", 3599: "59 min 59 s", 7500: "2 h 5 min", 93784: "1 d 2 h"} {
		if got := formatDuration(&seconds); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", seconds, got, want)
		}
	}
	if got := formatDuration(nil); got != "unknown" {
		t.Errorf("formatDuration(nil) = %q", got)
	}
}
