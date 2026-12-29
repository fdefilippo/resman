package controlhistory

import "testing"

func TestSameState(t *testing.T) {
	state := Entry{Details: Details{SessionID: "a", CycleID: 1, Outcome: Succeeded, BlockReason: "none"}, Decision: "maintain", Reason: "All resources within normal range"}
	for name, change := range map[string]func(*Entry){
		"session": func(e *Entry) { e.SessionID = "b" }, "decision": func(e *Entry) { e.Decision = "activate" }, "reason": func(e *Entry) { e.Reason = "Limits active" },
		"outcome": func(e *Entry) { e.Outcome = Degraded }, "stage": func(e *Entry) { e.FailedStage = "x" }, "failure": func(e *Entry) { e.FailureKind = "x" }, "cause": func(e *Entry) { e.FailureCause = "x" },
		"mode": func(e *Entry) { e.EnforcementMode = "x" }, "intent": func(e *Entry) { e.RequestedIntent = "x" }, "action": func(e *Entry) { e.AppliedAction = "x" }, "block": func(e *Entry) { e.BlockReason = "x" },
	} {
		other := state
		change(&other)
		if state.SameState(other) {
			t.Errorf("a different %s is the same state", name)
		}
	}
	other := state
	other.CycleID, other.TotalCPUUsage, other.DurationMs, other.Trigger = 2, 40, 7, "psi"
	if !state.SameState(other) {
		t.Error("measured values change the state")
	}
	for _, tt := range []struct {
		one, two string
		same     bool
	}{
		{"waiting 1m30s before activating limits (CPU 82.5% of host >= 80%)", "waiting 45s before activating limits (CPU 100.0% of host >= 80%)", true},
		{"IO read_bps >= 80% (peak 91.0%)", "IO write_bps >= 80% (peak 91.0%)", false},
		{"unavailable for 1 users", "unavailable for 12 users", true},
		{"group web1 is over", "group web2 is over", false},
	} {
		if one, two := (Entry{Reason: tt.one}), (Entry{Reason: tt.two}); one.SameState(two) != tt.same {
			t.Errorf("%q and %q: same state is not %v", tt.one, tt.two, tt.same)
		}
	}
}
