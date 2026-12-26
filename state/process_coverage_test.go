package state

import (
	"strings"
	"testing"
	"time"

	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/metrics"
)

func TestRAMCoverageDecision(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		active, disabled, excluded bool
		ram                        uint64
		cpu                        float64
		want, reason               string
	}{
		{"missing RAM", false, false, false, 0, 0, decisionMaintain, "RAM coverage incomplete"},
		{"known memory proves activation", false, false, false, 14 << 30, 0, decisionActivate, "RAM"},
		{"CPU still activates", false, false, false, 0, 400, decisionActivate, "CPU"},
		{"missing RAM blocks release", true, false, false, 0, 0, decisionMaintain, "cannot be released safely"},
		{"RAM disabled", true, true, false, 0, 0, decisionDeactivate, ""},
		{"RAM excluded user", true, false, true, 0, 0, decisionDeactivate, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.RAMEnabled = !tc.disabled
			cfg.IOEnabled = false
			cfg.UserIncludeList = []string{"alice"}
			cfg.CPUThresholdDuration = 0
			if tc.excluded {
				cfg.RAMUserIncludeList = []string{"bob"}
			}
			collector := &mockMetricsCollector{allUserMetrics: map[int]*metrics.UserMetrics{
				1000: {UID: 1000, Username: "alice", MemoryUsage: tc.ram, MemoryUnavailableProcesses: 1, CPUUsage: tc.cpu, ProcessCount: 2},
			}}
			m, err := NewManager(cfg, collector, &mockCgroupManager{}, &mockPrometheusExporter{})
			if err != nil {
				t.Fatal(err)
			}
			m.resourceLimitsActive = tc.active
			s, err := m.collectSystemMetrics()
			if err != nil {
				t.Fatal(err)
			}
			if d, r := m.makeDecision(s); d != tc.want || !strings.Contains(r, tc.reason) {
				t.Fatalf("decision=%s (%s), want %s (%s)", d, r, tc.want, tc.reason)
			}
		})
	}
}

func TestLiveUIDWithIncompleteMemoryRetainsSystemdLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
	}{
		{"only process", 1}, {"with quiet peer", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := testCPUPointsPolicy(t, map[string]struct {
				uid    int
				points int
			}{"alice": {uid: 1000, points: 300}})
			adapter := &fakeSystemdCPUUnitAdapter{topology: testSystemdTopology(0, 1000)}
			m := testSystemdCPUPointsManager(t, policy, adapter, &forbiddenSystemdNativeCgroupManager{}, 4)
			m.cfg.UserIncludeList = []string{"alice"}
			m.cfg.RAMEnabled = true
			m.cfg.IOEnabled = true
			m.cfg.IOReadIOPS = 0
			m.cfg.IOWriteIOPS = 0
			m.cfg.MinActiveTime = 0
			m.resolveSystemdIODevices = func(string) ([]string, error) { return []string{"/dev/vda"}, nil }
			initial := sampleWithProcessAuthority(adapter.topology, &SystemMetrics{CPUEligibleUsers: []int{1000}, RAMEligibleUsers: []int{1000}, IOEligibleUsers: []int{1000}})
			if err := m.activateLimits(initial); err != nil {
				t.Fatal(err)
			}
			if !m.limitsActive || !m.resourceLimits[1000].ramApplied || !m.resourceLimits[1000].ioApplied {
				t.Fatal("expected CPU, RAM and IO active")
			}
			m.stabilityTracker = newUserStabilityTracker()
			for uid := range m.activeUsers {
				m.stabilityTracker.belowThresholdSince[uid] = time.Now().Add(-time.Hour)
			}
			m.metricsCollector.(*mockMetricsCollector).allUserMetrics = map[int]*metrics.UserMetrics{
				1000: {UID: 1000, Username: "alice", ProcessCount: tc.count, ExecutableIdentityUnavailableProcesses: 1, MemoryUnavailableProcesses: 1},
			}
			s, err := m.collectSystemMetrics()
			if err != nil {
				t.Fatal(err)
			}
			d, r := m.makeDecision(s)
			if d != decisionMaintain || !strings.Contains(r, "RAM coverage incomplete") || len(m.stabilityTracker.belowThresholdSince) != 0 {
				t.Fatalf("decision=%s (%s), stability=%v", d, r, m.stabilityTracker.belowThresholdSince)
			}
			if err := m.executeDecision(d, s); err != nil {
				t.Fatal(err)
			}
			if !m.limitsActive || !m.resourceLimits[1000].ramApplied || !m.resourceLimits[1000].ioApplied || len(adapter.propertyRestores) != 0 {
				t.Fatalf("CPU=%t resources=%+v restores=%v", m.limitsActive, m.resourceLimits, adapter.propertyRestores)
			}
		})
	}
}

func TestMemoryCoverageProjection(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		enforceable, cpu, ram bool
	}{
		{"excluded process", false, false, false},
		{"CPU policy only", true, true, false},
		{"RAM policy only", true, false, true},
		{"both policies", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.RAMEnabled = true
			cfg.UserIncludeList = []string{"alice"}
			if !tc.cpu && tc.enforceable {
				cfg.UserIncludeList = []string{"bob"}
			}
			if !tc.ram && tc.enforceable {
				cfg.RAMUserIncludeList = []string{"bob"}
			}
			user := &metrics.UserMetrics{UID: 1000, Username: "alice", ProcessCount: 2, MemoryUsage: 1024, MemoryUnavailableProcesses: 1}
			user.EnforceableUsage = metrics.ProcessSetMetrics{ProcessCount: 1, MemoryUsage: 1024}
			if tc.enforceable {
				user.EnforceableUsage.ProcessCount++
				user.EnforceableUsage.MemoryUnavailableProcesses = 1
			}
			collector := &mockMetricsCollector{preserveExplicitEnforceableUsage: true, allUserMetrics: map[int]*metrics.UserMetrics{1000: user}}
			exp := &mockPrometheusExporter{}
			m, err := NewManager(cfg, collector, &mockCgroupManager{}, exp)
			if err != nil {
				t.Fatal(err)
			}
			s, err := m.collectSystemMetrics()
			if err != nil {
				t.Fatal(err)
			}
			m.updatePrometheusSystemMetrics(s)
			m.updatePrometheusDecisionUserMetrics(s)
			got := exp.lastSystemSnapshot
			if !exp.lastUserSnapshot.MemoryUnavailable || !got.ObservedUsersMemoryUnavailable || got.CPUEligibleUsersMemoryUnavailable != tc.cpu || got.RAMEligibleUsersMemoryUnavailable != tc.ram {
				t.Fatalf("user=%+v system=%+v", exp.lastUserSnapshot, got)
			}
		})
	}
}
