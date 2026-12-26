package metrics

import (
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
				replaceStartTicks(t, filepath.Join(root, "10000", "stat"))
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

// replaceStartTicks changes the start time of a fixture process, as if its PID
// had been reused.
func replaceStartTicks(t *testing.T, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(body), " 10000 4096000 ", " 10001 4096000 ", 1)
	if changed == string(body) {
		t.Fatal("the fixture start time was not found")
	}
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
}
