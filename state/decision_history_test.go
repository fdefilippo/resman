package state

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/metrics"
)

func TestDecisionDurationRequiresCompatiblePolicy(t *testing.T) {
	for _, tc := range []struct {
		name      string
		io, reset bool
		change    func(*config.Config)
	}{
		{"higher CPU threshold", false, true, func(c *config.Config) { c.CPUThreshold = 90 }},
		{"CPU population", false, true, func(c *config.Config) { c.UserIncludeList = []string{"bob"} }},
		{"higher IO threshold", true, true, func(c *config.Config) { c.IOThreshold = 90 }},
		{"IO quota", true, true, func(c *config.Config) { c.IOReadBPS = "1100000" }},
		{"IO population", true, true, func(c *config.Config) { c.IOUserExcludeList = []string{"bob"} }},
		{"process selection", true, true, func(c *config.Config) { c.ProcessExcludeList = []string{"backup"} }},
		{"same CPU policy", false, false, func(c *config.Config) { c.LogLevel = "debug" }},
		{"same IO policy", true, false, func(c *config.Config) { c.CPUThreshold = 90 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			makeConfig := func() *config.Config {
				c := ioDecisionConfig()
				c.IOEnabled = tc.io
				c.CPUThreshold, c.IOThreshold = 60, 60
				c.CPUThresholdDuration, c.IOThresholdDuration = 90, 90
				c.IOReadBPS = "1000000"
				return c
			}
			m, err := NewManager(makeConfig(), &mockMetricsCollector{}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				sample := &SystemMetrics{TotalCores: 4, IOEligibleUsersCount: 1}
				check := func(percent int, want string) {
					t.Helper()
					if tc.io {
						sample.IOEligibleReadBPS = float64(percent) * 10000
					} else {
						sample.CPUEligibleCPUUsage = float64(percent) * 4
					}
					if got, why := m.makeDecision(sample); got != want {
						t.Fatalf("got %s (%s), want %s", got, why, want)
					}
				}
				for range 3 {
					check(70, decisionMaintain)
					<-time.After(30 * time.Second)
				}
				next := makeConfig()
				tc.change(next)
				m.UpdateConfig(next)
				if tc.reset {
					for range 3 {
						check(95, decisionMaintain)
						<-time.After(30 * time.Second)
					}
				}
				check(95, decisionActivate)
			})
		})
	}
}

type ramCapacityCollector struct {
	mockMetricsCollector
	total float64
}

func (c *ramCapacityCollector) GetTotalMemoryMB() float64 { return c.total }

func TestMissingHostRAMCapacity(t *testing.T) {
	for _, tc := range []struct {
		name             string
		active, disabled bool
		cpu              float64
		want             string
	}{
		{"idle", false, false, 0, decisionMaintain},
		{"held", true, false, 0, decisionMaintain},
		{"independent CPU pressure", false, false, 360, decisionActivate},
		{"RAM disabled", true, true, 0, decisionDeactivate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := transitionConfig()
			cfg.RAMEnabled = !tc.disabled
			collector := &ramCapacityCollector{}
			collector.allUserMetrics = map[int]*metrics.UserMetrics{
				1000: {UID: 1000, Username: "alice", CPUUsage: tc.cpu},
				1001: {UID: 1001, Username: "bob", MemoryUsage: 15 << 30},
			}
			m, err := NewManager(cfg, collector, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			m.resourceLimitsActive = tc.active
			m.resourceLimitsAppliedTime = time.Now().Add(-time.Hour)
			check := func(want string) {
				t.Helper()
				s, err := m.collectSystemMetrics()
				if err != nil {
					t.Fatal(err)
				}
				got, why := m.makeDecision(s)
				if got != want || (collector.total == 0 && got == decisionMaintain && !strings.Contains(why, "RAM capacity unavailable")) {
					t.Fatalf("got %s (%s), want %s", got, why, want)
				}
			}
			check(tc.want)
			if !tc.disabled && tc.cpu == 0 {
				collector.total = 16384
				if tc.active {
					check(decisionMaintain)
					collector.allUserMetrics[1001].MemoryUsage = 1 << 30
					check(decisionDeactivate)
				} else {
					check(decisionActivate)
				}
			}
		})
	}
}

func TestIORateAndPublishedGrowthAfterRejectedScans(t *testing.T) {
	for _, tc := range []struct {
		name             string
		postScan, active bool
	}{
		{"process scan", false, false}, {"post scan", true, false}, {"release guard", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ioDecisionConfig()
			cfg.IOReadBPS = "1000000"
			cfg.IOThreshold = 80
			cfg.IOReleaseThreshold = 60
			c := &processDiagnosticCollector{}
			c.preserveExplicitEnforceableUsage = true
			u := &metrics.UserMetrics{UID: 1000, Username: "alice", ProcessCount: 1, IOSampledAt: time.Unix(100, 0)}
			c.allUserMetrics = map[int]*metrics.UserMetrics{1000: u}
			exp := &mockPrometheusExporter{}
			m, err := NewManager(cfg, c, nil, exp)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.RunControlCycle(t.Context()); err != nil {
				t.Fatal(err)
			}
			m.resourceLimitsActive = tc.active
			m.resourceLimitsAppliedTime = time.Now().Add(-time.Hour)
			failure := errors.New("injected scan failure")
			for i := 1; i <= 4; i++ {
				u.IOSampledAt = u.IOSampledAt.Add(30 * time.Second)
				u.EnforceableUsage.IODelta = metrics.ProcessIODelta{ReadBytes: 30000000}
				u.ObservedIODelta = metrics.ProcessIODelta{ReadBytes: 31000000, WriteBytes: 10, ReadOps: 3, WriteOps: 1}
				if i <= 2 {
					if tc.postScan {
						cfg.IOReadIOPS = 100
						m.blockIOPS = &blockIOPSRuntime{source: &fakeBlockIOPSSource{failure: failure}}
					} else {
						c.err = failure
					}
					if err := m.RunControlCycle(t.Context()); !errors.Is(err, failure) {
						t.Fatalf("missing rejection: %v", err)
					}
					if !exp.lastSystemSnapshot.IOByteRatesUnavailable {
						t.Fatal("rejected cycle published a byte rate")
					}
					continue
				}
				cfg.IOReadIOPS = 0
				c.err = nil
				if err := m.RunMetricsRefresh(t.Context(), "test"); err != nil {
					t.Fatal(err)
				}
				if err := m.RunControlCycle(t.Context()); err != nil {
					t.Fatal(err)
				}
				if got := exp.lastSystemSnapshot.IOEligibleUsersReadBytesPerSecond; got != 1000000 {
					t.Fatalf("read B/s = %v", got)
				}
				want := decisionActivate
				if tc.active {
					want = decisionMaintain
				}
				if got := m.GetControlHistory(1)[0].Decision; got != want {
					t.Fatalf("decision=%s want %s", got, want)
				}
				count := uint64(1)
				if i == 3 {
					count = 3
				}
				delta := metrics.ProcessIODelta{ReadBytes: count * 31000000, WriteBytes: count * 10, ReadOps: count * 3, WriteOps: count}
				if got := exp.lastUserSnapshot.ObservedIODelta; got != delta {
					t.Fatalf("exported delta=%+v want %+v", got, delta)
				}
			}
		})
	}
}

func TestDecisionByteRatesSurviveObservationRefresh(t *testing.T) {
	for _, tc := range []struct {
		name      string
		refreshes int
	}{
		{"none", 0}, {"one", 1}, {"several", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &metrics.UserMetrics{UID: 1000, Username: "alice", ProcessCount: 1, IOSampledAt: time.Unix(100, 0)}
			c := &processDiagnosticCollector{}
			c.preserveExplicitEnforceableUsage = true
			c.allUserMetrics = map[int]*metrics.UserMetrics{1000: u}
			exp := &mockPrometheusExporter{}
			m, err := NewManager(ioDecisionConfig(), c, nil, exp)
			if err != nil {
				t.Fatal(err)
			}
			cycle := func(read, write uint64) {
				t.Helper()
				u.IOSampledAt = u.IOSampledAt.Add(5 * time.Second)
				u.EnforceableUsage.IODelta = metrics.ProcessIODelta{ReadBytes: read, WriteBytes: write}
				u.ObservedIODelta = u.EnforceableUsage.IODelta
				if err := m.RunControlCycle(t.Context()); err != nil {
					t.Fatal(err)
				}
				if exp.lastUserSnapshot.ObservedIODelta != u.ObservedIODelta {
					t.Fatalf("counter delta=%+v", exp.lastUserSnapshot.ObservedIODelta)
				}
				if got := m.GetControlHistory(1)[0].Decision; got != decisionMaintain {
					t.Fatalf("decision=%s", got)
				}
			}
			refresh := func() {
				t.Helper()
				updates := exp.userMetricUpdates
				if err := m.RunMetricsRefresh(t.Context(), "test"); err != nil {
					t.Fatal(err)
				}
				if exp.userMetricUpdates != updates {
					t.Fatal("observation republished user counters")
				}
			}
			check := func(read, write float64) {
				t.Helper()
				got := exp.lastSystemSnapshot
				if got.IOByteRatesUnavailable || got.IOEligibleUsersReadBytesPerSecond != read || got.IOEligibleUsersWriteBytesPerSecond != write {
					t.Fatalf("read/write B/s = %g/%g unavailable=%t, want %g/%g", got.IOEligibleUsersReadBytesPerSecond, got.IOEligibleUsersWriteBytesPerSecond, got.IOByteRatesUnavailable, read, write)
				}
			}
			unavailable := func() {
				t.Helper()
				if !exp.lastSystemSnapshot.IOByteRatesUnavailable {
					t.Fatal("published rates without a valid decision interval")
				}
			}
			refresh()
			unavailable()
			cycle(0, 0)
			unavailable()
			cycle(500, 1000)
			check(100, 200)
			for range tc.refreshes {
				refresh()
				check(100, 200)
			}
			cycle(750, 2000)
			check(150, 400)

			// A threshold changes the decision, not the measured population.
			next := ioDecisionConfig()
			next.IOThreshold = 90
			m.UpdateConfig(next)
			refresh()
			check(150, 400)
			selected := ioDecisionConfig()
			selected.IOUserIncludeList = []string{"^alice$"}
			m.UpdateConfig(selected)
			refresh()
			unavailable()
			cycle(500, 1000)
			unavailable()
			cycle(500, 1000)
			check(100, 200)
			u.EnforceableUsage.IOUnavailableProcesses = 1
			cycle(0, 0)
			refresh()
			unavailable()
			u.EnforceableUsage.IOUnavailableProcesses = 0
			cycle(0, 0)
			refresh()
			check(0, 0)
			cycle(100, 200)
			check(20, 40)
			c.allUserMetrics = nil
			if err := m.RunControlCycle(t.Context()); err != nil {
				t.Fatal(err)
			}
			check(0, 0)
		})
	}
}
