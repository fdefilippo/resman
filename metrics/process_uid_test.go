package metrics

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/fdefilippo/resman/internal/processidentity"
)

// statusOfAnExitedProcess returns the open status file of a process that has exited since.
// The kernel answers a read of it with ESRCH.
func statusOfAnExitedProcess(t *testing.T) *os.File {
	t.Helper()
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	status, err := os.Open(filepath.Join("/proc", strconv.Itoa(child.Process.Pid), "status"))
	_ = child.Process.Kill()
	_ = child.Wait() // The kill is the expected cause of its error.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = status.Close() })
	return status
}

// A process that exits between the open and the read of its status file is gone, and no
// reason to fail the scan and with it the control cycle. Any other unreadable status is.
func TestDecisionScanWhenAStatusHasNoUID(t *testing.T) {
	for _, test := range []struct {
		name     string
		prepare  func(t *testing.T, status string)
		complete bool
	}{
		{"process exits while it is read", func(t *testing.T, status string) {
			link := filepath.Join("/proc/self/fd", strconv.Itoa(int(statusOfAnExitedProcess(t).Fd())))
			if err := os.Symlink(link, status); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"status without a UID line", func(t *testing.T, status string) {
			if err := os.WriteFile(status, []byte("Name:\tx\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := processFixture(t, 2) // UID 1000 and 1001.
			t.Setenv("HOST_PROC", root)
			status := filepath.Join(root, "10000", "status")
			if err := os.Remove(status); err != nil {
				t.Fatal(err)
			}
			test.prepare(t, status)
			c := fixtureCollector(t, root)
			if _, err := c.getUIDFromStatusFile(status); processidentity.Vanished(err) != test.complete || err == nil {
				t.Fatalf("status error = %v, want one of a vanished process: %t", err, test.complete)
			}

			users := c.collectAllUserMetrics(c.decisionState)
			if err := c.DecisionProcessScanError(); (err == nil) != test.complete {
				t.Fatalf("scan error = %v, want a complete scan: %t", err, test.complete)
			}
			if test.complete && (users[1000] != nil || users[1001] == nil) {
				t.Fatalf("users = %v, want only the one whose process still runs", users)
			}
			if got := c.activity.Snapshot().ScanComplete; got != test.complete {
				t.Fatalf("ScanComplete = %t, want %t", got, test.complete)
			}
		})
	}
}
