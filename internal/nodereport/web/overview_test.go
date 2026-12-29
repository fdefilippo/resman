package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

func pointer[T any](value T) *T { return &value }

func many(samples, known int64, sum, highest float64) reportapi.Aggregate {
	return reportapi.Aggregate{Samples: samples, Known: known, Sum: &sum, Min: pointer(0.0), Max: &highest}
}

// busyHost gives the fixture a host with limits in force and a history.
func (f *fixture) busyHost() {
	f.status = reportapi.Status{
		TimeZone: "Europe/Rome", SampledAt: f.now.Add(-8 * time.Second), EnforcementMode: "systemd_native", BlockReason: "none",
		CPULimitsActive: true, CPULimitsSince: pointer(f.now.Add(-time.Hour)),
		HostCPUPercent: pointer(81.4), TotalCores: 16, MemoryUsedMB: pointer(41984.0), MemoryTotalMB: pointer(65536.0),
		DaemonVersion: "1.2.3-4", ObservedUsers: 12, LimitedUsers: 3, CPULimitedUsers: 3, IOLimitedUsers: 1,
		History: reportapi.HistoryAvailable, RawRetentionDays: 30, RollupRetentionDays: 365, ObservationMaxGapSeconds: 60,
	}
	f.usage = reportapi.Usage{TotalUsers: 2, Users: []reportapi.UserUsage{
		{UID: 1001, Username: "rossi", CPUPercent: many(2740, 2740, 2740*520, 870), MemoryBytes: many(2740, 2740, 2740*12.5*(1<<30), 16*(1<<30)), CPULimited: many(2740, 2740, 2740*0.342, 1), Processes: many(2740, 2740, 2740*14.25, 20), RAMLimited: many(2740, 2740, 0, 0), IOLimited: many(2740, 2740, 2740*0.125, 1)},
		{UID: 1002, Username: "bianchi", CPUPercent: many(2640, 2610, 2610*130, 300), MemoryBytes: reportapi.Aggregate{Samples: 2640}, CPULimited: many(2640, 2640, 0, 0)},
	}}
	cycle := func(age time.Duration, decision, requested, applied, reason string) reportapi.Decision {
		return reportapi.Decision{FinishedAt: f.now.Add(-age), Outcome: "success", Decision: decision, RequestedIntent: requested, AppliedAction: applied, BlockReason: "none", Reason: reason}
	}
	f.decisions = reportapi.Decisions{Decisions: []reportapi.Decision{
		cycle(3*time.Hour, "ACTIVATE_LIMITS", "activate", "activate", "Threshold exceeded: CPU 78.0% of host >= 75%"),
		cycle(2*time.Hour, "DEACTIVATE_LIMITS", "deactivate", "deactivate", "All resources below release thresholds"),
		cycle(90*time.Minute, "MAINTAIN_CURRENT_STATE", "maintain", "maintain", "Nothing changed"),
		cycle(time.Hour, "ACTIVATE_LIMITS", "activate", "none", "Threshold exceeded: CPU 81.0% of host >= 75%"),
		cycle(59*time.Minute, "ACTIVATE_LIMITS", "activate", "none", "Threshold exceeded: CPU 82.0% of host >= 75%"),
	}}
	f.decisions.Decisions[3].BlockReason = "operator_requested_observation"
	f.decisions.Decisions[4].BlockReason = "operator_requested_observation"
	f.current = []reportapi.CurrentUser{{
		UID: 1001, Username: "rossi", CPUPercent: pointer(520.0), MemoryBytes: pointer(uint64(12 << 30)), Processes: pointer(1412), IOReadBytes: pointer(uint64(5 << 30)), IOReadCalls: pointer(uint64(12345)), CPUPointsClass: "best_effort",
		CPU: reportapi.LimitState{Eligible: true, Requested: true}, RAM: reportapi.LimitState{Eligible: true}, IO: reportapi.LimitState{Active: true},
	}}
	f.processes = reportapi.Processes{Processes: []reportapi.Process{
		{
			BootID: "boot", PID: 4242, StartTicks: "18446744073709551615", UID: 1001, Executable: pointer("/usr/bin/simulate"), ExecutableChanges: 1,
			FirstObservedAt: f.now.Add(-25 * time.Hour), ActivitySince: f.now.Add(-24 * time.Hour), LastSeenAt: f.now, RuntimeSeconds: pointer(93784.0),
			Samples: 250, GapCount: 3, AverageCPUPercent: pointer(250.0), CPUCoveredSeconds: 7500,
			MemorySource: "pss", MemoryBytes: pointer(uint64(1 << 30)), AverageMemoryBytes: pointer(float64(512 << 20)), MemoryCoveredSeconds: 7200,
		},
		{BootID: "boot", PID: 77, StartTicks: "5", UID: 1009, FirstObservedAt: f.now.Add(-time.Hour), ActivitySince: f.now.Add(-time.Hour), LastSeenAt: f.now.Add(-time.Hour), Samples: 1, MemorySource: "unknown"},
	}}
}

// text returns the words of a page without its markup.
func text(page string) string {
	page = regexp.MustCompile(`(?s)<script.*?</script>|<svg.*?</svg>`).ReplaceAllString(page, "")
	page = regexp.MustCompile(`<[^>]+>`).ReplaceAllString(page, " ")
	return strings.Join(strings.Fields(page), " ")
}

func TestOverview(t *testing.T) {
	for _, tt := range []struct {
		name    string
		path    string
		change  func(*fixture)
		code    int // 200 if zero.
		want    []string
		without []string
		calls   []string
	}{
		{
			name: "normal data",
			want: []string{
				"CPU limits active since 09:00", "Mode systemd_native", "sample 8 s ago", "times in Europe/Rome · ResMan 1.2.3-4",
				"Host CPU 81 % 16 cores", "Host memory 41.0 / 64.0 GiB 64 % used", "Users observed 12", "Users with active limits 3 CPU 3 · memory 0 · I/O 1",
				"25 Dec 2026 10:00 to 26 Dec 2026 10:00",
				"rossi 5.20 8.70 12.5 GiB 34.2 % 2,740 of 2,740", "bianchi 1.30 3.00 unknown 0.0 % 2,610 of 2,640",
				"Host CPU, %", "Start Host CPU 25 Dec 2026", "26 Dec 2026 07:00 unknown 26 Dec 2026 08:00 63.00 26 Dec 2026 09:00 unknown",
				"CPU by user, cores", "26 Dec 2026 08:00 2.50 2.50", "26 Dec 2026 07:00 unknown unknown",
				// The latest first, repeated cycles once, and cycles without a change not at all.
				"09:00 activate Threshold exceeded: CPU 81.0% of host &gt;= 75% Requested: activate. Applied: none (operator_requested_observation). " +
					"08:00 release All resources below release thresholds Requested: deactivate. Applied: deactivate. " +
					"07:00 activate Threshold exceeded: CPU 78.0% of host &gt;= 75% Requested: activate. Applied: activate.",
			},
			without: []string{"Nothing changed", "82.0%", "are not kept", "no longer kept", "Only the latest", "last control cycle"},
			calls:   []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name:    "no users",
			change:  func(f *fixture) { f.usage = reportapi.Usage{}; f.decisions = reportapi.Decisions{} },
			want:    []string{"No user was recorded in this period", "No recorded control cycle activated or released limits"},
			without: []string{"CPU by user"},
			calls:   []string{"usage", "host CPU", "decisions"},
		},
		{
			name: "no users in a period that is no longer kept",
			path: "/?period=12m",
			change: func(f *fixture) {
				f.status.RollupRetentionDays = 90
				f.usage, f.decisions = reportapi.Usage{}, reportapi.Decisions{}
			},
			want: []string{
				"No user was recorded in this period", "or the samples are no longer kept", "Samples older than 90 days are not kept", "Decisions older than 30 days are not kept",
			},
			without: []string{"CPU limit active: share"},
			calls:   []string{"usage", "host CPU", "decisions"},
		},
		{
			name:    "history disabled",
			change:  func(f *fixture) { f.status.History = reportapi.HistoryDisabled },
			want:    []string{"Host CPU 81 %", "METRICS_DB_ENABLED"},
			without: []string{"No user was recorded"},
		},
		{
			name:   "history disabled since the status",
			change: func(f *fixture) { f.history = map[string]error{"usage": reportapi.ErrHistoryDisabled} },
			want:   []string{"METRICS_DB_ENABLED"}, calls: []string{"usage"},
		},
		{
			name:   "database not opened",
			change: func(f *fixture) { f.status.History = reportapi.HistoryUnavailable },
			want:   []string{"Host CPU 81 %", "could not open the metrics database"}, without: []string{"METRICS_DB_ENABLED=true and"},
		},
		{
			name:    "daemon unreachable",
			change:  func(f *fixture) { f.statusErr = fmt.Errorf("%w: refused", reportapi.ErrUnreachable) },
			want:    []string{"ResMan is not reachable", "Sign out"},
			without: []string{"Host CPU", "unknown", "refused"},
		},
		{
			name: "daemon hangs",
			change: func(f *fixture) {
				f.statusErr = fmt.Errorf("%w: %w", reportapi.ErrUnreachable, context.DeadlineExceeded)
			},
			want:    []string{"ResMan is not reachable"},
			without: []string{"history"},
		},
		{
			name: "daemon stops after its status",
			path: "/?period=7d",
			change: func(f *fixture) {
				f.history = map[string]error{"usage": fmt.Errorf("%w: refused", reportapi.ErrUnreachable)}
			},
			want: []string{"Host CPU 81 %", "ResMan is not reachable"}, without: []string{"Latest decisions"}, calls: []string{"usage"},
		},
		{
			name: "history takes too long",
			change: func(f *fixture) {
				f.history = map[string]error{"decisions": fmt.Errorf("%w: %w", reportapi.ErrUnreachable, context.DeadlineExceeded)}
			},
			want: []string{"Try again in a minute"}, without: []string{"not reachable"},
			calls: []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name:    "protocol mismatch",
			change:  func(f *fixture) { f.statusErr = fmt.Errorf("%w: daemon 2", reportapi.ErrProtocolMismatch) },
			want:    []string{"Restart resman first, then resman-report. If that does not help, reinstall the resman package."},
			without: []string{"Host CPU", "ResMan is not reachable"},
		},
		{
			name: "unknown measurements",
			change: func(f *fixture) {
				f.status.HostCPUPercent, f.status.MemoryUsedMB, f.status.MemoryTotalMB, f.status.TotalCores, f.status.SampledAt = nil, nil, nil, 0, time.Time{}
			},
			want:    []string{"Host CPU unknown cores unknown", "Host memory unknown", "no sample yet"},
			without: []string{"0 %  ", "0 cores", "81 %", "control cycle, "},
			calls:   []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name:   "host CPU of the last control cycle",
			change: func(f *fixture) { f.status.HostCPUSampledAt = pointer(f.now.Add(-12 * time.Second)) },
			want:   []string{"Host CPU 81 % 16 cores · last control cycle, 12 s ago Host memory"},
			calls:  []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name: "host CPU of a control cycle, cores unknown",
			change: func(f *fixture) {
				f.status.HostCPUSampledAt, f.status.TotalCores = pointer(f.now.Add(-5*time.Minute)), 0
			},
			want:  []string{"Host CPU 81 % cores unknown · last control cycle, 5 min ago Host memory"},
			calls: []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name:   "partly unknown memory",
			change: func(f *fixture) { f.status.MemoryUsedMB = nil },
			want:   []string{"Host memory unknown of 64.0 GiB"},
			calls:  []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name: "no limits",
			change: func(f *fixture) {
				f.status.CPULimitsActive, f.status.CPULimitsSince = false, nil
				f.status.EnforcementMode, f.status.EnforcementReason = "observation_only", "operator_requested_observation"
			},
			want:    []string{"No limits active", "applies no limits", "operator_requested_observation"},
			without: []string{"active since"},
			calls:   []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name: "limits on every resource since another day",
			change: func(f *fixture) {
				f.status.ResourceLimitsActive, f.status.ResourceLimitsSince = true, pointer(f.now.Add(-24*time.Hour))
				f.status.CPULimitsSince = nil
			},
			want:    []string{"CPU limits active Memory and I/O limits active since 25 Dec 10:00"},
			without: []string{"CPU limits active since"},
			calls:   []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name:   "period too large",
			path:   "/?period=30d",
			change: func(f *fixture) { f.history = map[string]error{"usage": reportapi.ErrHistoryTooLarge} },
			want:   []string{"Choose a shorter period", "09:00 activate", "Host CPU, %"}, calls: []string{"usage", "host CPU", "decisions"},
		},
		{
			name: "history busy",
			change: func(f *fixture) {
				f.history = map[string]error{"series": reportapi.ErrHistoryUnavailable, "decisions": reportapi.ErrHistoryUnavailable}
			},
			want: []string{"Try again", "rossi 5.20", "Host CPU, % a break", "26 Dec 2026 08:00 63.00", "CPU by user, cores The history cannot be read now"}, without: []string{"METRICS_DB_ENABLED", "09:00 activate", "in time", "2.50 2.50"},
			calls: []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name:    "host CPU fails",
			change:  func(f *fixture) { f.history = map[string]error{"host CPU": reportapi.ErrHistoryUnavailable} },
			want:    []string{"Host CPU, % The history cannot be read now", "CPU by user, cores a break", "26 Dec 2026 08:00 2.50 2.50", "09:00 activate"},
			without: []string{"63.00"},
			calls:   []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name: "no host CPU in the period",
			change: func(f *fixture) {
				f.hostCPU = func(_, _ time.Time) reportapi.Series { return reportapi.Series{Bucket: time.Hour} }
			},
			want:    []string{"Host CPU, % No host CPU use was recorded in this period", "CPU by user, cores a break"},
			without: []string{"63.00"},
			calls:   []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name:    "daemon without a version",
			change:  func(f *fixture) { f.status.DaemonVersion = "" },
			want:    []string{"times in Europe/Rome Host CPU"},
			without: []string{"· ResMan"},
			calls:   []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name:    "unexpected answer",
			change:  func(f *fixture) { f.history = map[string]error{"decisions": errors.New("answered 500 secret detail")} },
			want:    []string{"The log of resman-report has the reason"},
			without: []string{"secret detail"},
			calls:   []string{"usage", "series cpu_usage_percent [1001 1002]", "host CPU", "decisions"},
		},
		{
			name: "incomplete answers",
			path: "/?period=12m",
			change: func(f *fixture) {
				f.status.RollupRetentionDays = 90
				f.hostCPU = func(_, end time.Time) reportapi.Series {
					return reportapi.Series{Bucket: 48 * time.Hour, Points: []reportapi.Point{{Start: end.Add(-48 * time.Hour), Value: known(63)}}}
				}
				f.series = func(_ int, _ reportapi.SeriesMetric, start, end time.Time) reportapi.Series {
					return f.hostCPU(start, end)
				}
				f.usage.TopCPU = reportapi.CPURanking{{UID: 3001, Username: "outside", Percent: 600}, {UID: 1001, Username: "rossi", Percent: 520}, {UID: 1002, Username: "bianchi", Percent: 130}}
				f.usage.TotalUsers, f.usage.Truncated, f.decisions.LimitReached = 1200, true, true
			},
			want: []string{
				"last 12 months", "outside", "Only the first 2 of 1,200 users", "Only the latest 5 decisions", "back to 26 Dec 2026 07:00",
				"Samples older than 90 days are not kept", "Decisions older than 30 days are not kept", "Host CPU values older than 30 days are not kept",
			},
			calls: []string{"usage", "series cpu_usage_percent [3001 1001 1002]", "host CPU", "decisions"},
		},
		{
			name: "invalid period", path: "/?period=custom&from=2026-12-09&to=2026-12-01", code: http.StatusBadRequest,
			want: []string{"last day is before the first", "Host CPU 81 %"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			b := f.signedIn()
			f.advance(statusLifetime)
			f.busyHost()
			if tt.change != nil {
				tt.change(f)
			}
			answer := b.get(orDefault(tt.path, "/"))
			page := text(answer.Body.String())
			if answer.Code != orDefault(tt.code, http.StatusOK) {
				t.Errorf("status %d", answer.Code)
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
				t.Errorf("history calls = %q, want %q", f.calls, tt.calls)
			}
			if t.Failed() {
				t.Logf("page: %s", page)
			}
		})
	}
}

func orDefault[T comparable](value, standard T) T {
	var zero T
	if value == zero {
		return standard
	}
	return value
}

func TestOverviewChartsAtMostThreeUsers(t *testing.T) {
	f := newFixture(t)
	f.busyHost()
	template := f.usage.Users[0]
	f.usage.Users = nil
	for uid := 2001; uid <= 2007; uid++ {
		user := template
		user.UID, user.Username = uid, fmt.Sprintf("user%d", uid)
		f.usage.Users = append(f.usage.Users, user)
	}
	// Two accounts can share a name, and an old one can have none.
	f.usage.Users[1].Username, f.usage.Users[2].Username = "user2001", ""
	f.usage.TotalUsers = 7
	page := text(f.signedIn().get("/").Body.String())
	if want := "series cpu_usage_percent [2001 2002 2003]"; !slices.Contains(f.calls, want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
	for _, want := range []string{"user2007", "the 3 users with the highest average", "user2001 (UID 2001)", "user2001 (UID 2002)", "UID 2003"} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in %s", want, page)
		}
	}
}

func TestLatestDecisions(t *testing.T) {
	at := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	cycles := make([]reportapi.Decision, 0, 40)
	for i := range 40 {
		decision := "ACTIVATE_LIMITS"
		if i%2 == 1 {
			decision = "DEACTIVATE_LIMITS"
		}
		cycles = append(cycles, reportapi.Decision{FirstFinishedAt: at.Add(time.Duration(i) * time.Minute), Outcome: "success", Decision: decision})
	}
	cycles[39] = reportapi.Decision{FirstFinishedAt: cycles[39].FirstFinishedAt, Outcome: "failed", FailedStage: "collect_metrics"}
	rows := latestDecisions(cycles, at, time.UTC)
	if len(rows) != maxLatestDecisions || rows[0].Time != "09:39" || rows[0].Failure != "failed at collect_metrics" || rows[0].Decision != "no decision" || rows[1].Time != "09:38" {
		t.Errorf("rows = %+v", rows)
	}
	if rows[0].Cause != "cause not recorded" || rows[1].Cause != "" {
		t.Errorf("causes = %q and %q, want an unknown one for the failure only", rows[0].Cause, rows[1].Cause)
	}
	degraded := []reportapi.Decision{{FinishedAt: at, Outcome: "degraded", FailureCause: "malformed_reply,some_new_code", Decision: "MAINTAIN_CURRENT_STATE"}}
	if rows := latestDecisions(degraded, at, time.UTC); len(rows) != 1 || rows[0].Decision != "maintain" || rows[0].Failure != "degraded" || rows[0].Cause != "systemd returned incomplete data about a unit; some new code" {
		t.Errorf("a degraded cycle is missing: %+v", rows)
	}
}

func TestOverviewFragments(t *testing.T) {
	f := newFixture(t)
	f.busyHost()
	b := f.signedIn()
	htmx := []string{"HX-Request", "true", refreshHeader, "true"}

	live := b.get("/overview/live", htmx...).Body.String()
	if !strings.Contains(live, "81 %") || strings.Contains(live, "<html") || strings.Contains(live, "rossi") || len(f.calls) != 0 {
		t.Errorf("live fragment after %q: %s", f.calls, live)
	}
	for _, want := range []string{`id="live"`, `hx-get="/overview/live"`, `hx-trigger="every 30s"`, `hx-headers='{"Resman-Report-Refresh":"true"}'`} {
		if !strings.Contains(live, want) {
			t.Errorf("live fragment has no %s", want)
		}
	}
	history := b.get("/overview/history?period=24h", htmx...).Body.String()
	if !strings.Contains(history, "rossi") || strings.Contains(history, "<html") || strings.Contains(history, "Users observed") || !strings.Contains(history, `hx-trigger="every 300s"`) {
		t.Errorf("history fragment: %s", history)
	}
	// Only 24 hours change fast enough to be read again.
	if long := b.get("/overview/history?period=7d", htmx...).Body.String(); strings.Contains(long, "hx-trigger") {
		t.Errorf("7 days are refreshed: %s", long)
	}

	// While the daemon is away, a look at it is cheap and brings the history back.
	f.advance(statusLifetime)
	f.daemon("g1", reportapi.ErrUnreachable)
	f.calls = nil
	away := b.get("/overview/history?period=7d", htmx...).Body.String()
	if !strings.Contains(away, `hx-trigger="every 30s"`) || !strings.Contains(away, `hx-get="/overview/history?period=7d"`) || len(f.calls) != 0 {
		t.Errorf("history without a daemon after %q: %s", f.calls, away)
	}
}

// Focus and scroll position survive a refresh only in elements with an id.
func TestPagesAreAccessible(t *testing.T) {
	f := newFixture(t)
	f.busyHost()
	login, page := f.browser().get("/login").Body.String(), f.signedIn().get("/").Body.String()
	for name, content := range map[string]string{"login": login, "overview": page} {
		if count := strings.Count(content, "<h1"); count != 1 {
			t.Errorf("%s has %d h1 elements", name, count)
		}
	}
	regions := regexp.MustCompile(`<[^>]*tabindex="0"[^>]*>`).FindAllString(page, -1)
	if len(regions) != 3 {
		t.Fatalf("scroll regions = %q", regions)
	}
	for _, region := range regions {
		if !strings.Contains(region, ` id="`) {
			t.Errorf("no id in %s", region)
		}
	}
	// app.js announces a problem once. An alert in a fragment would repeat it.
	f.advance(statusLifetime)
	f.daemon("g1", reportapi.ErrUnreachable)
	live := f.signedIn().get("/overview/live", "HX-Request", "true").Body.String()
	if !strings.Contains(live, "data-problem") || strings.Contains(live, "role=\"alert\"") || strings.Contains(live, "role=\"status\"") {
		t.Errorf("fragment: %s", live)
	}
	if !strings.Contains(page, `<div id="problems" class="visually-hidden" role="status"></div>`) {
		t.Error("the page has no place to announce a problem")
	}
}

func TestLiveRefresh(t *testing.T) {
	for gap, want := range map[int]int{0: 30, 60: 30, 120: 30, 40: 20, 15: 7, 10: 5, 2: 5} {
		if got := liveRefresh(gap); got != want {
			t.Errorf("liveRefresh(%d) = %d, want %d", gap, got, want)
		}
	}
}

// A fragment must not show the sign-in form inside the page.
func TestEndedSessionInAFragment(t *testing.T) {
	f := newFixture(t)
	b := f.signedIn()
	f.advance(16 * time.Minute)
	for _, path := range []string{"/overview/live", "/overview/history"} {
		answer := b.get(path, "HX-Request", "true", refreshHeader, "true")
		if answer.Code != http.StatusNoContent || answer.Header().Get("HX-Redirect") != "/login" || answer.Body.Len() != 0 {
			t.Errorf("%s: status %d, %v", path, answer.Code, answer.Header())
		}
	}
	if answer := b.get("/overview/live"); answer.Code != http.StatusSeeOther || answer.Header().Get("Location") != "/login" {
		t.Errorf("without htmx: status %d, %v", answer.Code, answer.Header())
	}
}

func TestOverviewLinks(t *testing.T) {
	f := newFixture(t)
	f.busyHost()
	b := f.signedIn()
	page := b.get("/?period=7d").Body.String()
	links := regexp.MustCompile(`(?:href|hx-get)="(/[^"]*)"`).FindAllStringSubmatch(page, -1)
	if len(links) < 8 {
		t.Fatalf("links = %q", links)
	}
	for _, link := range links {
		if answer := b.get(strings.ReplaceAll(link[1], "&amp;", "&")); answer.Code != http.StatusOK {
			t.Errorf("%s: status %d", link[1], answer.Code)
		}
	}
	if !strings.Contains(page, `href="/?from=2026-12-19&amp;period=custom&amp;to=2026-12-26"`) {
		t.Errorf("the custom period does not start from the current one: %q", links)
	}
}

func TestOverviewChartsKnownAverages(t *testing.T) {
	for _, tc := range []struct {
		name  string
		users []reportapi.UserUsage
		want  string
	}{
		{"unequal counts and tied averages", []reportapi.UserUsage{
			{UID: 1002, CPUPercent: many(11, 11, 220, 20)},
			{UID: 1000, CPUPercent: many(10, 10, 200, 20)},
			{UID: 1001, CPUPercent: many(10, 10, 200, 20)},
			{UID: 1003, CPUPercent: many(20, 1, 100, 100)},
		}, "[1003 1000 1001]"},
		{"zero and unknown", []reportapi.UserUsage{
			{UID: 1001, CPUPercent: many(1, 1, 0, 0)},
			{UID: 1000, CPUPercent: reportapi.Aggregate{Samples: 1}},
		}, "[1001]"},
		{"all unknown", []reportapi.UserUsage{{UID: 1000, CPUPercent: reportapi.Aggregate{Samples: 1}}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.busyHost()
			f.usage = reportapi.Usage{Users: tc.users, TotalUsers: len(tc.users)}
			f.signedIn().get("/")
			want := []string{"usage"}
			if tc.want != "" {
				want = append(want, "series cpu_usage_percent "+tc.want)
			}
			want = append(want, "host CPU", "decisions")
			if !slices.Equal(f.calls, want) {
				t.Errorf("calls = %q, want %q", f.calls, want)
			}
		})
	}
}
