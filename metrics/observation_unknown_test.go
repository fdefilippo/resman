package metrics

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestObservationReportsProcessesWithoutACPUInterval(t *testing.T) {
	const processes = 3
	root := processFixture(t, processes)
	t.Setenv("HOST_PROC", root)
	collector := fixtureCollector(t, root)
	at := time.Now()
	collector.now = func() time.Time { return at }

	steps := []struct {
		name            string
		advance         time.Duration
		restart         bool // Give the first PID a new lifetime.
		wantUnavailable int
	}{
		{name: "first sample has no interval", wantUnavailable: processes},
		{name: "interval below one second", advance: 500 * time.Millisecond, wantUnavailable: processes},
		{name: "complete interval", advance: time.Second},
		{name: "reused PID", advance: time.Second, restart: true, wantUnavailable: 1},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			at = at.Add(step.advance)
			if step.restart {
				replaceStatField(t, filepath.Join(root, "10000", "stat"), " 10000 4096000 ", " 10001 4096000 ")
			}
			collector.ClearCache()
			users := collector.GetAllUserMetrics()
			if len(users) == 0 {
				t.Fatal("the fixture has no user")
			}
			total, unavailable := 0, 0
			for _, user := range users {
				total += user.ProcessCount
				unavailable += user.CPUUnavailableProcesses
			}
			if total != processes || unavailable != step.wantUnavailable {
				t.Fatalf("processes without a CPU interval = %d of %d, want %d of %d", unavailable, total, step.wantUnavailable, processes)
			}
		})
	}
}

// The node report may be the only reader of the observation stream. Its page
// refreshes every 30 seconds, and it may have been closed for a day.
func TestObservationCPUIsKnownOnlyForARecentInterval(t *testing.T) {
	steps := []struct {
		name            string
		advance         time.Duration
		wantUnavailable int // In the observation stream.
	}{
		{name: "first read", wantUnavailable: 1},
		{name: "second read of an open page", advance: 30 * time.Second},
		{name: "largest accepted gap", advance: time.Minute},
		{name: "just beyond the largest gap", advance: time.Minute + time.Nanosecond, wantUnavailable: 1},
		{name: "page opened on the next day", advance: 24 * time.Hour, wantUnavailable: 1},
		{name: "next refresh after the long gap", advance: 30 * time.Second},
	}
	root := processFixture(t, 1)
	t.Setenv("HOST_PROC", root)
	collector := fixtureCollector(t, root)
	at := time.Now()
	collector.now = func() time.Time { return at }
	ticks := 50000

	for index, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			at = at.Add(step.advance)
			// One tenth of a core over every interval, at 100 ticks per second.
			added := int(step.advance.Seconds() * collector.processClockTicks / 10)
			replaceStatField(t, filepath.Join(root, "10000", "stat"), fmt.Sprintf(" %d 10000 ", ticks), fmt.Sprintf(" %d 10000 ", ticks+added))
			ticks += added

			observed := collector.GetAllUserMetrics()[1000]
			decided := collector.GetAllUserMetricsForDecision()[1000]
			if observed == nil || decided == nil {
				t.Fatalf("samples = %+v, %+v; want the fixture user", observed, decided)
			}
			if observed.CPUUnavailableProcesses != step.wantUnavailable {
				t.Errorf("observed processes without a CPU interval = %d, want %d", observed.CPUUnavailableProcesses, step.wantUnavailable)
			}
			// The gap bounds what is called known. It changes no measured value,
			// and the decision stream has no such bound.
			wantCPU, wantDecisionUnavailable := 10.0, 0
			if index == 0 {
				wantCPU, wantDecisionUnavailable = 0, 1
			}
			if math.Abs(observed.CPUUsage-wantCPU) > 1e-6 || math.Abs(decided.CPUUsage-wantCPU) > 1e-6 {
				t.Errorf("CPU usage = %v observed, %v decided; want %v", observed.CPUUsage, decided.CPUUsage, wantCPU)
			}
			if decided.CPUUnavailableProcesses != wantDecisionUnavailable {
				t.Errorf("decision processes without a CPU interval = %d, want %d", decided.CPUUnavailableProcesses, wantDecisionUnavailable)
			}
		})
	}
}

func TestObservationMetricsCarryTheSampleTime(t *testing.T) {
	root := processFixture(t, 1)
	t.Setenv("HOST_PROC", root)
	collector := fixtureCollector(t, root)
	sampledAt := time.Now()
	at := sampledAt
	collector.now = func() time.Time { return at }

	if got := collector.GetObservationMetrics().SampledAt; !got.Equal(sampledAt) {
		t.Fatalf("SampledAt = %v, want %v", got, sampledAt)
	}
	at = at.Add(time.Second)
	if got := collector.GetObservationMetrics().SampledAt; !got.Equal(sampledAt) {
		t.Fatalf("SampledAt of a cached sample = %v, want the original %v", got, sampledAt)
	}
	at = at.Add(time.Hour)
	if got := collector.GetObservationMetrics().SampledAt; !got.Equal(at) {
		t.Fatalf("SampledAt after the cache expired = %v, want %v", got, at)
	}
}

// replaceStatField rewrites one unique part of a fixture stat file.
func replaceStatField(t *testing.T, path, current, replacement string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(body), current) != 1 {
		t.Fatalf("%q does not occur once in %s", current, body)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(body), current, replacement, 1)), 0600); err != nil {
		t.Fatal(err)
	}
}
