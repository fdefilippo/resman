package metrics

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestPrometheusIOPreservesProcessLifetimes(t *testing.T) {
	root := processFixture(t, 2)
	write := func(pid, file, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, pid, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("10001", "status", "Uid:\t1000\t1000\t1000\t1000\n")
	// The busy peer is visible to Prometheus even though policy excludes it.
	exe := filepath.Join(root, "10001", "exe")
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/lib/systemd/systemd", exe); err != nil {
		t.Fatal(err)
	}
	c := fixtureCollector(t, root)
	exp := newCPUPointsTestExporter(t)
	counters := func(n int) string {
		return fmt.Sprintf("read_bytes: %d\nwrite_bytes: %d\nsyscr: %d\nsyscw: %d\n", n*10, n*20, n, n*2)
	}
	for _, step := range []struct {
		name              string
		first, peer, want int
	}{
		{"initial", 100, 10, 110},
		{"missing", 0, 12, 112},
		{"recovered", 100, 15, 115},
		{"growth", 140, 16, 156},
		{"partial", 0, 18, 158},
		{"recovered after growth", 180, 19, 159},
		{"reused PID", 500, 20, 160},
		{"new lifetime growth", 503, 21, 164},
		{"exit", 0, 23, 166},
	} {
		t.Log(step.name)
		pids := []int32{10000, 10001}
		switch step.name {
		case "missing":
			if err := os.Remove(filepath.Join(root, "10000", "io")); err != nil {
				t.Fatal(err)
			}
		case "partial":
			write("10000", "io", "read_bytes: 1500\n")
		case "exit":
			pids = pids[1:]
		default:
			if step.name == "reused PID" {
				replaceStatField(t, filepath.Join(root, "10000", "stat"), " 10000 4096000 ", " 10001 4096000 ")
			}
			write("10000", "io", counters(step.first))
		}
		write("10001", "io", counters(step.peer))
		c.collectProcessMetrics(c.observationState, pids)
		u := c.collectProcessMetrics(c.decisionState, pids)[1000]
		if u == nil || u.EnforceableUsage.ProcessCount != len(pids)-1 {
			t.Fatalf("unexpected process selection: %+v", u)
		}
		exp.UpdateUserSnapshot(UserExporterMetrics{
			UID: u.UID, Username: u.Username, ObservedIODelta: u.ObservedIODelta,
			ObservedIOReadBytes: u.IOReadBytes, ObservedIOWriteBytes: u.IOWriteBytes,
			ObservedIOReadOps: u.IOReadOps, ObservedIOWriteOps: u.IOWriteOps,
		})
		for suffix, scale := range map[string]int{"read_bytes": 10, "write_bytes": 20, "read_ops": 1, "write_ops": 2} {
			got := gatheredMetricValue(t, exp, "resman_user_io_"+suffix+"_total")
			if want := float64(step.want * scale); got != want {
				t.Errorf("%s = %v, want %v", suffix, got, want)
			}
		}
	}
}
