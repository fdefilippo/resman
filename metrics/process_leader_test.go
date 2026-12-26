package metrics

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/processactivity"
)

// setLeaderStat writes process and thread records with distinct CPU counters.
func setLeaderStat(t *testing.T, dir, state string, threads, ticks, pages int) {
	t.Helper()
	fields := fmt.Sprintf("%s 1 0 0 0 0 0 0 0 0 0 %d 0 0 0 0 0 %d 0 10000 0 %d", state, ticks, threads, pages)
	body := filepath.Base(dir) + " (job (worker)) " + fields + "\n"
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func removeProcessFile(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func TestLiveGroupWithExitedLeader(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fallback bool
		peers    int
		source   processactivity.MemorySource
		bytes    uint64
	}{
		{"PSS counted once", false, 0, processactivity.MemoryPSS, 317 * 1024},
		{"fallback with quiet peer", true, 1, processactivity.MemoryPSS, 317 * 1024},
		{"thread RSS", false, 1, processactivity.MemoryRSS, uint64(33 * os.Getpagesize())},
		{"task unavailable", true, 0, processactivity.MemoryUnknown, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := processFixture(t, 1+tc.peers)
			t.Setenv("HOST_PROC", root)
			dir := filepath.Join(root, "10000")
			if tc.peers > 0 {
				if err := os.WriteFile(filepath.Join(root, "10001", "status"), []byte("Uid:\t1000\t1000\t1000\t1000\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			removeProcessFile(t, dir, "exe")
			removeProcessFile(t, dir, "smaps_rollup")
			if err := os.WriteFile(filepath.Join(dir, "comm"), []byte("systemd\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.source != processactivity.MemoryUnknown {
				for _, tid := range []string{"10000", "12345", "12346"} {
					thread := filepath.Join(dir, "task", tid)
					if err := os.MkdirAll(thread, 0700); err != nil {
						t.Fatal(err)
					}
					if tid == "10000" {
						setLeaderStat(t, thread, "Z", 3, 0, 0)
						continue
					}
					setLeaderStat(t, thread, "S", 3, 9999, 33)
					if tc.source == processactivity.MemoryPSS {
						if err := os.WriteFile(filepath.Join(thread, "smaps_rollup"), []byte("Pss: 317 kB\n"), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			c := fixtureCollector(t, root)
			if !c.getConfig().IsProcessExcluded("systemd") {
				t.Fatal("fixture requires excluded comm")
			}
			c.processClockTicks = 100
			at := time.Now()
			c.now = func() time.Time { return at }
			scan := c.collectAllUserMetrics
			if tc.fallback {
				scan = c.getAllUserMetricsFallback
			}
			setLeaderStat(t, dir, "Z", 3, 100, 0)
			scan(c.decisionState)
			scan(c.observationState)
			at = at.Add(time.Second)
			setLeaderStat(t, dir, "Z", 3, 180, 0)
			if err := os.WriteFile(filepath.Join(dir, "io"), []byte("read_bytes: 1200\nwrite_bytes: 5096\nsyscr: 11\nsyscw: 11\n"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, stream := range []*userMetricsSamplingState{c.observationState, c.decisionState} {
				u := scan(stream)[1000]
				if u == nil || u.ProcessCount != 1+tc.peers || u.ExecutableIdentityUnavailableProcesses != 1 || math.Abs(u.CPUUsage-80) > 1e-6 {
					t.Fatalf("observed group = %+v", u)
				}
				usage := u.EnforceableUsage
				if usage.ProcessCount != 1+tc.peers || usage.ExecutableIdentityUnavailableProcesses != 1 || math.Abs(usage.CPUUsage-80) > 1e-6 || usage.IODelta != (ProcessIODelta{ReadBytes: 200, WriteBytes: 4096, ReadOps: 1, WriteOps: 1}) || usage.IOUnavailableProcesses != 0 {
					t.Fatalf("decision usage = %+v", usage)
				}
				missing := 0
				if tc.source == processactivity.MemoryUnknown {
					missing = 1
				}
				if u.MemoryUnavailableProcesses != missing || usage.MemoryUnavailableProcesses != missing {
					t.Fatalf("memory coverage = %+v", u)
				}
				want := tc.bytes + uint64(tc.peers)*200*1024
				if u.MemoryUsage != want || usage.MemoryUsage != want {
					t.Fatalf("memory = %d / %d, want %d", u.MemoryUsage, usage.MemoryUsage, want)
				}
			}
			snapshot := c.activity.Snapshot()
			if !snapshot.ScanComplete || c.DecisionProcessScanError() != nil || len(snapshot.Entries) != 1+tc.peers {
				t.Fatalf("activity=%+v err=%v", snapshot, c.DecisionProcessScanError())
			}
			for _, entry := range snapshot.Entries {
				if entry.PID == 10000 && (entry.ExecutableAvailable || entry.MemorySource != tc.source || entry.MemoryAvailable != (tc.source != processactivity.MemoryUnknown) || !entry.CPUAverageAvailable || math.Abs(entry.AverageCPUPercent-80) > 1e-6) {
					t.Fatalf("activity entry = %+v", entry)
				}
			}
		})
	}
}

func TestMissingExecutableStillChecksLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, state  string
		threads      int
		err          error
		reuse, valid bool
	}{
		{"live single", "S", 1, nil, false, true},
		{"last thread exited", "Z", 1, nil, false, false},
		{"terminal", "Z", 0, nil, false, false},
		{"reaped", "Z", 2, os.ErrNotExist, false, false},
		{"exiting", "Z", 2, syscall.ESRCH, false, false},
		{"recycled", "Z", 2, nil, true, false},
		{"failed guard", "Z", 2, os.ErrPermission, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := processFixture(t, 1)
			dir := filepath.Join(root, "10000")
			removeProcessFile(t, dir, "exe")
			if tc.valid {
				setLeaderStat(t, dir, "S", 1, 100, 10)
			} else {
				setLeaderStat(t, dir, "Z", 2, 100, 0)
			}
			c := fixtureCollector(t, root)
			reads := 0
			c.processStatReader = func(root string, pid int, ticks float64) (processactivity.ProcStat, error) {
				reads++
				if reads == 2 {
					if tc.err != nil {
						return processactivity.ProcStat{}, fmt.Errorf("guard: %w", tc.err)
					}
					setLeaderStat(t, dir, tc.state, tc.threads, 100, 0)
				}
				stat, err := processactivity.ReadStat(root, pid, ticks)
				if reads == 2 && tc.reuse {
					stat.StartTicks++
				}
				return stat, err
			}
			got := c.collectProcessMetrics(c.decisionState, []int32{10000})
			failed := tc.reuse || tc.err == os.ErrPermission
			if reads != 2 || (got[1000] != nil) != tc.valid || (c.DecisionProcessScanError() != nil) != failed || c.activity.Snapshot().ScanComplete == failed {
				t.Fatalf("reads=%d users=%v scan error=%v", reads, got, c.DecisionProcessScanError())
			}
		})
	}
}

func TestMissingIOWithSurvivingPID(t *testing.T) {
	root := processFixture(t, 1)
	dir := filepath.Join(root, "10000")
	c := fixtureCollector(t, root)
	scan := func() *UserMetrics { return c.collectProcessMetrics(c.decisionState, []int32{10000})[1000] }
	scan()
	removeProcessFile(t, dir, "io")
	for _, tc := range []struct {
		bytes   int
		missing int
		delta   uint64
	}{{0, 1, 0}, {8000, 1, 0}, {8400, 0, 400}} {
		if tc.bytes > 0 {
			if err := os.WriteFile(filepath.Join(dir, "io"), fmt.Appendf(nil, "read_bytes: 1000\nwrite_bytes: %d\nsyscr: 10\nsyscw: 10\n", tc.bytes), 0600); err != nil {
				t.Fatal(err)
			}
		}
		u := scan()
		if u == nil || u.IOCountersUnavailable != (tc.bytes == 0) || u.IOWriteBytes != uint64(tc.bytes) || u.IOUnavailableProcesses != tc.missing || u.EnforceableUsage.IOUnavailableProcesses != tc.missing || u.EnforceableUsage.IODelta.WriteBytes != tc.delta {
			t.Fatalf("write counter %d: %+v", tc.bytes, u)
		}
	}
}

func TestZombieGroupNeedsProofOfExit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		threads  int
		peers    []string
		terminal bool
	}{
		{"traced zombie", 2, []string{"Z"}, true},
		{"several zombies", 3, []string{"Z", "Z"}, true},
		{"missing peer", 3, []string{"Z"}, false},
		{"unreadable peer", 3, []string{"Z", ""}, false},
		{"live without address space", 3, []string{"Z", "S"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := processFixture(t, 1)
			dir := filepath.Join(root, "10000")
			removeProcessFile(t, dir, "exe")
			removeProcessFile(t, dir, "smaps_rollup")
			setLeaderStat(t, dir, "Z", tc.threads, 100, 0)
			for i, state := range tc.peers {
				task := filepath.Join(dir, "task", fmt.Sprint(10001+i))
				if err := os.MkdirAll(task, 0700); err != nil {
					t.Fatal(err)
				}
				if state != "" {
					setLeaderStat(t, task, state, tc.threads, 0, 0)
				}
			}
			c := fixtureCollector(t, root)
			for _, stream := range []*userMetricsSamplingState{c.decisionState, c.observationState} {
				users := c.collectProcessMetrics(stream, []int32{10000})
				if tc.terminal {
					if len(users) != 0 || len(c.activity.Snapshot().Entries) != 0 {
						t.Fatalf("dead group retained as %+v", users[1000])
					}
				} else if u := users[1000]; u == nil || u.MemoryUnavailableProcesses != 1 || u.EnforceableUsage.MemoryUnavailableProcesses != 1 {
					t.Fatalf("uncertain group lost or treated as idle: %+v", u)
				}
				if err := c.DecisionProcessScanError(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestTerminalLeaderStopsAtFirstStat(t *testing.T) {
	root := processFixture(t, 1)
	dir := filepath.Join(root, "10000")
	setLeaderStat(t, dir, "Z", 1, 100, 0)
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte("unreadable UID"), 0600); err != nil {
		t.Fatal(err)
	}
	c := fixtureCollector(t, root)
	if raw := c.readProcessSample(10000, c.getConfig()); raw.valid || raw.err != nil || raw.uid != 0 {
		t.Fatalf("terminal leader required additional procfs data: %+v", raw)
	}
}
