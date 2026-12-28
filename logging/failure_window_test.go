package logging

import (
	"testing"
	"time"
)

func TestFailureWindow(t *testing.T) {
	var window FailureWindow
	start := time.Unix(1000, 0)
	for _, test := range []struct {
		name, message string
		offset        time.Duration
		report        bool
		count         uint64
	}{
		{"first", "slow", 0, true, 0},
		{"repeat", "slow", time.Second, false, 0},
		{"before deadline", "slow", 5*time.Minute - time.Nanosecond, false, 0},
		{"reminder", "slow", 5 * time.Minute, true, 2},
		{"same", "slow", 6 * time.Minute, false, 0},
		{"different", "full", 6 * time.Minute, true, 1},
		{"last", "full", 7 * time.Minute, false, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if report, count := window.Failure(start.Add(test.offset), test.message); report != test.report || count != test.count {
				t.Fatalf("report=%t count=%d", report, count)
			}
		})
	}
	if failures, suppressed := window.Recovered(); failures != 7 || suppressed != 1 {
		t.Fatalf("failures=%d suppressed=%d", failures, suppressed)
	}
	if failures, _ := window.Recovered(); failures != 0 {
		t.Fatal("duplicate recovery")
	}
	if report, _ := window.Failure(start.Add(8*time.Minute), "full"); !report {
		t.Fatal("new episode suppressed")
	}
}
