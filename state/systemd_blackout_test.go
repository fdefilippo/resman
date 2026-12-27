package state

import (
	"context"
	"testing"

	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/internal/systemdunit"
	"github.com/fdefilippo/resman/metrics"
)

func TestSystemdNativeBlackoutSuppressesIntentWhileObservationRemainsIndependent(t *testing.T) {
	for _, blackout := range []string{"* 00-24", ""} {
		t.Run(blackout, func(t *testing.T) {
			policy := testCPUPointsPolicy(t, map[string]struct{ uid, points int }{"alice": {1000, 300}})
			adapter := &fakeSystemdCPUUnitAdapter{topology: testSystemdTopology(0, 1000)}
			manager := testSystemdCPUPointsManager(t, policy, adapter, &forbiddenSystemdNativeCgroupManager{}, 4)
			cfg := manager.cfg
			cfg.UserIncludeList = []string{".*"}
			cfg.CPUThreshold = 2
			cfg.CPUReleaseThreshold = 1
			cfg.CPUThresholdDuration = 0
			cfg.IgnoreSystemLoad = true
			cfg.BlackoutSpec = blackout
			var err error
			cfg.BlackoutTimeframes, err = config.ParseTimeframe(blackout)
			if err != nil {
				t.Fatal(err)
			}
			collector := manager.metricsCollector.(*mockMetricsCollector)
			collector.allUserMetrics = map[int]*metrics.UserMetrics{1000: {
				UID: 1000, Username: "alice", CPUUsage: 300, CPUUsageEMA: 300, CPUUsageAverage: 300, ProcessCount: 3,
			}}
			if err := manager.RunMetricsRefresh(context.Background(), "blackout-observation"); err != nil {
				t.Fatal(err)
			}
			if collector.observationCalls == 0 || collector.decisionCalls != 0 || len(adapter.applies) != 0 {
				t.Fatal("observation did not remain independent of enforcement")
			}
			if err := manager.RunControlCycle(context.Background()); err != nil {
				t.Fatal(err)
			}
			if blackout != "" {
				if manager.systemdCPURequested || manager.limitsActive || len(adapter.applies) != 0 {
					t.Fatal("blackout allowed activation intent or native enforcement")
				}
			} else if !manager.systemdCPURequested || !manager.limitsActive || len(adapter.applies) == 0 {
				t.Fatal("same above-threshold fixture without blackout did not activate through systemd")
			}
		})
	}
}

func TestSystemdNativeBlackoutReleasesStandaloneIODeviceWeights(t *testing.T) {
	topology := testSystemdTopology(1000)
	adapter := &fakeSystemdCPUUnitAdapter{topology: topology}
	manager := testSystemdCPUPointsManager(t, testCPUPointsPolicy(t, nil), adapter, &forbiddenSystemdNativeCgroupManager{}, 4)
	manager.cfg.IOWeightDevices = "8:0"
	classifier := &fakeIODeviceWeightClassifier{snapshot: testIODeviceWeightCandidate(t)}
	if err := WithSystemdIODeviceWeights(adapter, classifier, testIODeviceWeightPolicy(t))(manager); err != nil {
		t.Fatal(err)
	}
	if result := manager.AttemptIODeviceWeightCapability(context.Background()); result.Status.State != IODeviceWeightFunctionallyAccepted {
		t.Fatalf("AttemptIODeviceWeightCapability() = %+v", result)
	}
	if err := manager.reconcileSystemdIODeviceWeights(context.Background(), completeIODeviceWeightSample(topology), manager.cfg); err != nil {
		t.Fatalf("reconcileSystemdIODeviceWeights() error = %v", err)
	}
	identity := topology.Users[0].Unit.Identity
	if !adapter.activeProperties[identity.Name][systemdunit.PropertyIODeviceWeight] {
		t.Fatal("weighted-I/O plan was not active before blackout")
	}
	manager.cfg.BlackoutSpec = "* 00-24"
	var err error
	manager.cfg.BlackoutTimeframes, err = config.ParseTimeframe(manager.cfg.BlackoutSpec)
	if err != nil {
		t.Fatal(err)
	}
	run := &controlCycleContext{ctx: context.Background(), cfg: manager.cfg, cycleID: 1, trigger: "test"}
	if err := manager.stageCheckBlackout(run); err != nil {
		t.Fatalf("stageCheckBlackout() error = %v", err)
	}
	status := manager.GetIODeviceWeightStatus()
	if status.State != IODeviceWeightFunctionallyAccepted || status.Programmed || status.ReadBack || adapter.activeProperties[identity.Name][systemdunit.PropertyIODeviceWeight] {
		t.Fatalf("blackout did not release standalone weights truthfully: status=%+v active=%+v", status, adapter.activeProperties)
	}
}

func TestBlackoutReleasesOwnershipBeforeReconciliation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		properties []systemdunit.PropertyName
	}{
		{"RAM", memorySystemdProperties},
		{"IO", []systemdunit.PropertyName{systemdunit.PropertyIOReadBandwidthMax}},
		{"CPU", []systemdunit.PropertyName{systemdunit.PropertyCPUWeight}},
		{"mixed", []systemdunit.PropertyName{systemdunit.PropertyMemoryMax, systemdunit.PropertyCPUWeight, systemdunit.PropertyIOWriteBandwidthMax}},
		{"live", nil}, {"partial", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topology := testSystemdTopology(1000, 1001)
			id := topology.Users[0].Unit.Identity
			a := &fakeSystemdCPUUnitAdapter{topology: topology}
			if tc.properties != nil {
				a.owned = map[string]systemdunit.UnitIdentity{id.Name: id}
				a.activeProperties = map[string]map[systemdunit.PropertyName]bool{id.Name: {}}
				for _, prop := range tc.properties {
					a.activeProperties[id.Name][prop] = true
				}
			}
			m, _ := transitionManager(t, a)
			if tc.properties == nil {
				if tc.name == "partial" {
					a.failApplyUnit = id.Name
				}
				if err := m.RunControlCycle(t.Context()); (err != nil) != (tc.name == "partial") {
					t.Fatalf("initial cycle: %v", err)
				}
				if len(a.owned) == 0 {
					t.Fatal("no initial ownership")
				}
				a.failApplyUnit = ""
			}
			cfg := transitionConfig()
			cfg.BlackoutSpec = "* 00-24"
			var err error
			cfg.BlackoutTimeframes, err = config.ParseTimeframe(cfg.BlackoutSpec)
			if err != nil {
				t.Fatal(err)
			}
			m.UpdateConfig(cfg)
			before := len(a.applies)
			a.failRestoreUnit = id.Name
			if err := m.RunControlCycle(t.Context()); err == nil || m.ReadinessSnapshot().Suspended {
				t.Fatal("failed restore reported as suspension")
			}
			a.failRestoreUnit = ""
			for range 2 {
				if err := m.RunControlCycle(t.Context()); err != nil {
					t.Fatal(err)
				}
				if !m.ReadinessSnapshot().Suspended || len(a.owned) != 0 || len(a.applies) != before || m.GetStatus().AnyLimitsActive {
					t.Fatalf("blackout still owns %v, new applies %v", a.owned, a.applies[before:])
				}
			}
		})
	}
}
