package app

import (
	"context"
	"testing"

	"github.com/fdefilippo/resman/cgroup"
	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/metrics"
	"github.com/fdefilippo/resman/state"
)

type disabledPrometheusCollector struct{ blackoutCollector }

func (*disabledPrometheusCollector) GetDBWriter() *metrics.DBWriter { return nil }

// ENABLE_PROMETHEUS=false is the shipped default. The exporter is then a nil pointer,
// which the state manager holds in an interface that is not nil.
func TestControlCycleRunsWithPrometheusDisabled(t *testing.T) {
	for _, blackout := range []string{"", "* 00-24"} {
		t.Run("blackout "+blackout, func(t *testing.T) {
			cfg := config.DefaultConfig()
			if cfg.EnablePrometheus {
				t.Fatal("ENABLE_PROMETHEUS is no longer false by default")
			}
			cfg.BlackoutSpec = blackout
			var err error
			if cfg.BlackoutTimeframes, err = config.ParseTimeframe(blackout); err != nil {
				t.Fatal(err)
			}
			exporter, err := metrics.NewPrometheusExporter(cfg)
			if err != nil {
				t.Fatal(err)
			}
			manager, err := state.NewManager(cfg, &disabledPrometheusCollector{}, &blackoutCgroups{}, exporter,
				state.WithEnforcementStatus(cgroup.EnforcementStatus{Mode: cgroup.EnforcementModeObservationOnly}))
			if err != nil {
				t.Fatal(err)
			}
			if err := manager.RunControlCycle(context.Background()); err != nil {
				t.Errorf("RunControlCycle() error = %v", err)
			}
		})
	}
}
