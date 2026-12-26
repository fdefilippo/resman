package web

import (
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
				cycle = reportapi.Decision{FinishedAt: cycle.FinishedAt, Outcome: outcome, FailedStage: "collect_metrics", RequestedIntent: "none", AppliedAction: "none", BlockReason: "none"}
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
				"26 Dec 2026 09:54:05 activate Reason suspended suspended activate activate none 81.0 % 6.40 " +
					"26 Dec 2026 09:53:05 activate Reason cancelled cancelled activate activate none 81.0 % 6.40 " +
					"26 Dec 2026 09:52:05 no decision no reason recorded failed at collect_metrics none none none unknown unknown " +
					"26 Dec 2026 09:51:05 activate Reason degraded degraded activate activate none 81.0 % 6.40 " +
					"26 Dec 2026 09:50:05 activate Reason success success activate none realtime_admission_protected 81.0 % 6.40",
			},
		},
		{
			name: "every cycle is listed", path: "/decisions",
			want: []string{"maintain Nothing changed", "CPU 82.0% of host", "CPU 81.0% of host"}, without: []string{"are not kept"},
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
			want: []string{"No long process was observed in this period"}, without: []string{"simulate", "Download CSV"},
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
	if want := "processes of <nil>, at least 1h0m0s, 1000 rows"; len(f.calls) == 0 || f.calls[0] != want {
		t.Errorf("calls = %q, want %q", f.calls, want)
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
