package state

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/fdefilippo/resman/metrics"
)

func releaseManager(t *testing.T) (*Manager, *fakeSystemdCPUUnitAdapter) {
	t.Helper()
	policy := testCPUPointsPolicy(t, map[string]struct {
		uid    int
		points int
	}{"alice": {uid: 1000, points: 300}})
	adapter := &fakeSystemdCPUUnitAdapter{topology: testSystemdTopology(0, 1000)}
	m := testSystemdCPUPointsManager(t, policy, adapter, &forbiddenSystemdNativeCgroupManager{}, 4)
	m.logger = &failingCompletionLogger{}
	m.cfg.UserIncludeList = []string{"alice"}
	m.cfg.PollingInterval = 30
	m.cfg.CPUThresholdDuration = 0
	m.cfg.RAMEnabled = false
	m.cfg.IOEnabled = false
	m.cfg.MinActiveTime = 60
	m.metricsCollector.(*mockMetricsCollector).allUserMetrics = map[int]*metrics.UserMetrics{1000: {UID: 1000, Username: "alice", ProcessCount: 1}}
	return m, adapter
}

func TestAutomaticReleaseStartsFreshStability(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		retry, disableExporter bool
	}{
		{"automatic release", false, false}, {"failed restore and retry", true, false}, {"no exporter", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, adapter := releaseManager(t)
			if tc.disableExporter {
				m.prometheusExporter = nil
			}
			synctest.Test(t, func(t *testing.T) {
				// Two episodes for the same UID. In the second one the EMA crosses
				// back below 160 at the end of the minimum hold.
				ema := 400.0
				for i, usage := range []float64{400, 0, 0, 0, 0, 0, 0, 400, 300, 0, 0, 0, 0} {
					<-time.After(30 * time.Second)
					ema = 0.3*usage + 0.7*ema
					user := m.metricsCollector.(*mockMetricsCollector).allUserMetrics[1000]
					user.CPUUsage, user.CPUUsageEMA = usage, ema
					sample, err := m.collectSystemMetrics()
					if err != nil {
						t.Fatal(err)
					}
					want := decisionMaintain
					switch i {
					case 0, 7:
						want = decisionActivate
					case 6, 12:
						want = decisionDeactivate
					}
					decision, reason := m.makeDecision(sample)
					if decision != want {
						t.Fatalf("step %d: %s (%s), want %s", i, decision, reason, want)
					}
					if i == 6 && tc.retry {
						adapter.failRestoreUnit = "user-1000.slice"
						if err := m.executeDecision(decision, sample); err == nil || !m.limitsActive {
							t.Fatalf("failed restore: active=%v err=%v", m.limitsActive, err)
						}
						adapter.failRestoreUnit = ""
						if next, _ := m.makeDecision(sample); next != decisionDeactivate {
							t.Fatalf("retry = %s", next)
						}
					}
					if err := m.executeDecision(decision, sample); err != nil {
						t.Fatal(err)
					}
					if m.limitsActive != (i != 6 && i != 12) {
						t.Fatalf("step %d: active=%v", i, m.limitsActive)
					}
				}
			})
		})
	}
}

func TestActiveLimitsIgnoreIOActivationDelay(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		delay, missingRAM, missingIO int
	}{
		{"brief pressure", 60, 0, 0}, {"missing RAM", 60, 1, 0}, {"partial IO", 60, 0, 1}, {"no delay", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, adapter := releaseManager(t)
			m.cfg.RAMEnabled = true
			m.cfg.IOEnabled = true
			m.cfg.IOReadIOPS, m.cfg.IOWriteIOPS = 0, 0
			m.cfg.IOThresholdDuration = tc.delay
			m.cfg.MinActiveTime = 0
			m.resolveSystemdIODevices = func(string) ([]string, error) { return []string{"/dev/vda"}, nil }
			synctest.Test(t, func(t *testing.T) {
				initial := sampleWithProcessAuthority(adapter.topology, &SystemMetrics{CPUEligibleUsers: []int{1000}, RAMEligibleUsers: []int{1000}, IOEligibleUsers: []int{1000}})
				if err := m.activateLimits(initial); err != nil {
					t.Fatal(err)
				}
				for i := 0; i <= 6; i++ {
					<-time.After(30 * time.Second)
					sample, err := m.collectSystemMetrics()
					if err != nil {
						t.Fatal(err)
					}
					if i == 2 {
						sample.IOEligibleReadBPS = 100 << 20
						sample.RAMEligibleUnavailableProcesses = tc.missingRAM
						sample.IOEligibleUnavailableProcesses = tc.missingIO
					}
					decision, reason := m.makeDecision(sample)
					want := decisionMaintain
					if i == 6 {
						want = decisionDeactivate
					}
					if decision != want {
						t.Fatalf("step %d: %s (%s), want %s", i, decision, reason, want)
					}
					if err := m.executeDecision(decision, sample); err != nil {
						t.Fatal(err)
					}
					if m.limitsActive != (i < 6) || m.resourceLimitsActive != (i < 6) {
						t.Fatalf("step %d: CPU=%t resources=%t", i, m.limitsActive, m.resourceLimitsActive)
					}
				}
			})
		})
	}
}
