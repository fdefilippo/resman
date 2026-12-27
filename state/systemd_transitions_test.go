package state

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/internal/systemdunit"
	"github.com/fdefilippo/resman/metrics"
)

func transitionConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.UserIncludeList = []string{"^alice$"}
	cfg.RAMUserIncludeList = []string{"^bob$"}
	cfg.IOUserIncludeList = []string{"^bob$"}
	cfg.RAMEnabled = true
	cfg.RAMQuotaPerUser = "16G"
	cfg.IOReadIOPS, cfg.IOWriteIOPS = 0, 0
	cfg.CPUThresholdDuration = 0
	cfg.IgnoreSystemLoad = true
	cfg.MinActiveTime = 60
	return cfg
}

func transitionManager(t *testing.T, a *fakeSystemdCPUUnitAdapter) (*Manager, map[int]*metrics.UserMetrics) {
	t.Helper()
	m := testSystemdCPUPointsManager(t, testCPUPointsPolicy(t, nil), a, &forbiddenSystemdNativeCgroupManager{}, 4)
	m.logger = &failingCompletionLogger{}
	m.UpdateConfig(transitionConfig())
	m.resolveSystemdIODevices = func(string) ([]string, error) { return []string{"/dev/vda"}, nil }
	users := map[int]*metrics.UserMetrics{
		1000: {UID: 1000, Username: "alice", CPUUsage: 360, ProcessCount: 1},
		1001: {UID: 1001, Username: "bob", MemoryUsage: 15 << 30, ProcessCount: 1},
	}
	m.metricsCollector.(*mockMetricsCollector).allUserMetrics = users
	return m, users
}

func TestActiveEpisodeConvergesAcrossArrivalOrders(t *testing.T) {
	for _, first := range []string{"cpu", "ram", "both", "reload"} {
		t.Run(first, func(t *testing.T) {
			a := &fakeSystemdCPUUnitAdapter{topology: testSystemdTopology(1000, 1001)}
			m, users := transitionManager(t, a)
			alice, bob := users[1000], users[1001]
			switch first {
			case "cpu":
				delete(users, 1001)
				a.topology = testSystemdTopology(1000)
			case "ram":
				delete(users, 1000)
				a.topology = testSystemdTopology(1001)
			case "reload":
				m.cfg.RAMEnabled = false
			}
			synctest.Test(t, func(t *testing.T) {
				cycle := func(cpu, ram bool) {
					t.Helper()
					if err := m.RunControlCycle(t.Context()); err != nil {
						t.Fatal(err)
					}
					if m.limitsActive != cpu || m.resourceLimits[1001].ramApplied != ram ||
						a.activeProperties["user-1001.slice"][systemdunit.PropertyMemoryMax] != ram ||
						a.activeProperties["user.slice"][systemdunit.PropertyCPUQuotaPerSecUSec] != cpu {
						t.Fatalf("want CPU=%t RAM=%t, observed %+v properties=%v", cpu, ram, m.GetStatus(), a.activeProperties)
					}
				}
				cycle(first != "ram", first == "both" || first == "ram")
				<-time.After(90 * time.Second)
				if first == "ram" {
					a.topology = testSystemdTopology(1001, 1000)
				} else {
					a.topology = testSystemdTopology(1000, 1001)
				}
				if first == "reload" {
					m.UpdateConfig(transitionConfig())
				}
				users[1000], users[1001] = alice, bob
				cycle(true, true)
				if a.authorityChecks == 0 {
					t.Fatal("missing RAM authority verification")
				}
				if first != "both" {
					alice.CPUUsage, bob.MemoryUsage = 0, 0
					sample, err := m.collectSystemMetrics()
					if err != nil {
						t.Fatal(err)
					}
					if decision, reason := m.makeDecision(sample); decision != decisionMaintain || reason != "Limits active, waiting for minimum activation time from the most recent enforcement epoch" {
						t.Fatalf("new hold: %s (%s)", decision, reason)
					}
					alice.CPUUsage, bob.MemoryUsage = 360, 15<<30
				}
				// Empty and repopulate the eligible set twice within the CPU episode.
				for range 2 {
					delete(users, 1001)
					cycle(true, false)
					users[1001] = bob
					cycle(true, true)
				}
			})
		})
	}
}

type transientRestoreAdapter struct {
	*fakeSystemdCPUUnitAdapter
	target   systemdunit.PropertyName
	attempts int
}

func (a *transientRestoreAdapter) RestoreProperties(ctx context.Context, id systemdunit.UnitIdentity, props []systemdunit.PropertyName) (systemdunit.RestoreResult, error) {
	if id.Name == "user-1001.slice" && props[0] == a.target {
		a.attempts++
		if a.attempts <= 2 {
			return systemdunit.RestoreResult{}, errors.New("temporary restore failure")
		}
	}
	return a.fakeSystemdCPUUnitAdapter.RestoreProperties(ctx, id, props)
}

func TestLastResourceRestoreRemainsPendingUntilAcknowledged(t *testing.T) {
	for _, tc := range []struct {
		name            string
		first, property systemdunit.PropertyName
	}{
		{"RAM", systemdunit.PropertyMemoryHigh, systemdunit.PropertyMemoryMax},
		{"hard IO", systemdunit.PropertyIOWeight, systemdunit.PropertyIOReadBandwidthMax},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &transientRestoreAdapter{fakeSystemdCPUUnitAdapter: &fakeSystemdCPUUnitAdapter{topology: testSystemdTopology(1000, 1001)}, target: tc.first}
			m, _ := transitionManager(t, a.fakeSystemdCPUUnitAdapter)
			m.systemdUnits = a
			m.cfg.RAMEnabled = tc.first == systemdunit.PropertyMemoryHigh
			m.cfg.IOEnabled = !m.cfg.RAMEnabled
			if err := m.RunControlCycle(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !a.activeProperties["user-1001.slice"][tc.property] {
				t.Fatal("initial property missing")
			}
			next := transitionConfig()
			next.RAMEnabled, next.IOEnabled = false, false
			m.UpdateConfig(next)
			for i := 1; i <= 4; i++ {
				err := m.RunControlCycle(t.Context())
				pending := i <= 2
				if state := m.GetUserLimitState(1001, "bob"); state.RAMLimitRequested || state.IOLimitRequested {
					t.Fatalf("withdrawn request still reported: %+v", state)
				}
				if (err != nil) != pending || m.resourceLimitsActive != pending || a.activeProperties["user-1001.slice"][tc.property] != pending || !m.limitsActive {
					t.Fatalf("attempt %d err=%v properties=%v cpu=%v resources=%v", i, err, a.activeProperties, m.limitsActive, m.resourceLimitsActive)
				}
			}
			if a.attempts != 3 {
				t.Fatalf("got %d attempts, want 3", a.attempts)
			}
		})
	}
}

// TestResourceTransitionsMatchCurrentPolicy checks all ordered pairs of RAM
// and hard I/O policies with sustained CPU pressure on a separate user.
func TestResourceTransitionsMatchCurrentPolicy(t *testing.T) {
	type policy struct {
		name    string
		ram, io bool
	}
	policies := []policy{{"neither", false, false}, {"memory", true, false}, {"IO", false, true}, {"both", true, true}}
	for _, from := range policies {
		for _, to := range policies {
			t.Run(from.name+" to "+to.name, func(t *testing.T) {
				a := &fakeSystemdCPUUnitAdapter{topology: testSystemdTopology(1000, 1001)}
				m, _ := transitionManager(t, a)
				for _, step := range []policy{from, to, to} {
					cfg := transitionConfig()
					cfg.RAMEnabled, cfg.IOEnabled = step.ram, step.io
					m.UpdateConfig(cfg)
					if err := m.RunControlCycle(t.Context()); err != nil {
						t.Fatal(err)
					}
					got := m.GetUserLimitState(1001, "bob")
					applied := a.activeProperties["user-1001.slice"]
					if got.RAMLimitRequested != step.ram || got.RAMLimitActive != step.ram || applied[systemdunit.PropertyMemoryMax] != step.ram ||
						got.IOLimitRequested != step.io || got.IOLimitActive != step.io || applied[systemdunit.PropertyIOReadBandwidthMax] != step.io ||
						!m.GetUserLimitState(1000, "alice").CPULimitActive {
						t.Fatalf("policy %s, user state %+v, properties %v", step.name, got, a.activeProperties)
					}
				}
			})
		}
	}
}

func TestPartialResourceApplyIsTrackedUntilRestore(t *testing.T) {
	a := &fakeSystemdCPUUnitAdapter{topology: testSystemdTopology(1000, 1001), failApplyUnit: "user-1001.slice"}
	m, users := transitionManager(t, a)
	delete(users, 1000)
	a.topology = testSystemdTopology(1001)
	if err := m.RunControlCycle(t.Context()); err == nil {
		t.Fatal("missing apply failure")
	}
	name := "user-1001.slice"
	if !a.activeProperties[name][systemdunit.PropertyMemoryMax] || m.GetStatus().ResourceLimitsActive {
		t.Fatal("expected an owned but unacknowledged property")
	}
	a.failApplyUnit = ""
	next := transitionConfig()
	next.RAMEnabled = false
	m.UpdateConfig(next)
	a.propertyConflicts = map[string][]systemdunit.PropertyName{name: {systemdunit.PropertyMemoryMax}}
	if err := m.RunControlCycle(t.Context()); err == nil || !a.activeProperties[name][systemdunit.PropertyMemoryMax] {
		t.Fatal("external conflict lost")
	}
	a.propertyConflicts = nil
	if err := m.RunControlCycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.activeProperties[name][systemdunit.PropertyMemoryMax] || len(m.systemdResourceUnits) > 0 {
		t.Fatal("unacknowledged lease survived release")
	}
}
