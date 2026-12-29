package app

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fdefilippo/resman/cgroup"
	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/logging"
	"github.com/fdefilippo/resman/metrics"
	"github.com/fdefilippo/resman/state"
)

type psiLoopCollector struct {
	disabledPrometheusCollector
	scanDelay chan time.Duration
}

func (c *psiLoopCollector) GetAllUserMetricsForDecision() map[int]*metrics.UserMetrics {
	select {
	case delay := <-c.scanDelay:
		<-time.After(delay)
	default:
	}
	return c.disabledPrometheusCollector.GetAllUserMetricsForDecision()
}

type psiEventLogger struct {
	shutdownLogger
	observed int
}

func (l *psiEventLogger) Debug(message string, _ ...any) {
	if message == "PSI event received" {
		l.observed++
	}
}

type psiLoopTest struct {
	sent      int
	scanDelay chan time.Duration
	t         *testing.T
	app       *App
	events    chan cgroup.PSIEvent
	manager   *state.Manager
}

func testPSILoop(t *testing.T, run func(*psiLoopTest)) {
	t.Helper()
	// The shared logger lazily initializes its operation gate on first use.
	logging.GetLogger().Info("Starting PSI cadence test")
	synctest.Test(t, func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.PSIEventDriven = true
		cfg.PSIMemoryEventDriven = true
		collector := &psiLoopCollector{scanDelay: make(chan time.Duration, 1)}
		manager, err := state.NewManager(cfg, collector, &blackoutCgroups{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		events := make(chan cgroup.PSIEvent, 64)
		ctx, cancel := context.WithCancel(t.Context())
		logger := &psiEventLogger{}
		a := &App{cfg: cfg, ctx: ctx, logger: logger, stateManager: manager,
			psiEvents: events, psiEventDriven: true, configReloaded: make(chan struct{}, 1)}
		loop := &psiLoopTest{t: t, app: a, events: events, manager: manager, scanDelay: collector.scanDelay}
		done := make(chan error, 1)
		go func() { done <- a.runControlLoop() }()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			if logger.observed != loop.sent {
				t.Errorf("recorded %d events out of %d sent", logger.observed, loop.sent)
			}
			if n := len(manager.GetControlHistory(100)); collector.decisions != 2*n {
				t.Errorf("got %d decision reads, want one fresh host and user sample per cycle (%d)", collector.decisions, n)
			}
		}()
		loop.check(1, "initial")
		loop.send("cpu")
		loop.check(2, "psi_system_cpu")
		run(loop)
	})
}

func (l *psiLoopTest) send(kind string) {
	l.sent++
	l.events <- cgroup.PSIEvent{Type: kind}
}

func (l *psiLoopTest) check(want int, trigger string) {
	l.t.Helper()
	synctest.Wait()
	history := l.manager.GetControlHistory(100)
	if len(history) != want || history[want-1].Trigger != trigger {
		l.t.Fatalf("cycles=%d, want %d cycles ending with %s", len(history), want, trigger)
	}
}

func TestPSIControlLoopCadence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		repeats int
	}{{"isolated", 0}, {"single trailing wake", 1}, {"sustained pressure", 29}} {
		t.Run(tc.name, func(t *testing.T) {
			testPSILoop(t, func(l *psiLoopTest) {
				for second := 1; second < 30; second++ {
					<-time.After(time.Second)
					if second <= tc.repeats {
						l.send("io")
						l.send("cpu")
					}
					l.check(2, "psi_system_cpu")
				}
				<-time.After(time.Second)
				want := 2
				if tc.repeats > 0 {
					want++
					l.check(want, "psi_system_io")
				} else {
					l.check(want, "psi_system_cpu")
				}
				<-time.After(31 * time.Second)
				l.send("memory")
				l.check(want+1, "psi_system_memory")
			})
		})
	}
}

func TestPSIPendingWakeReload(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interval int
		disable  bool
	}{{"shorter", 10, false}, {"longer", 45, false}, {"already due", 2, false}, {"disable", 30, true}} {
		t.Run(tc.name, func(t *testing.T) {
			testPSILoop(t, func(l *psiLoopTest) {
				l.send("memory")
				l.check(2, "psi_system_cpu")
				<-time.After(5 * time.Second)
				cfg := config.DefaultConfig()
				cfg.PSIEventDriven = !tc.disable
				cfg.PSIMemoryEventDriven = !tc.disable
				cfg.PSIMinInterval = tc.interval
				l.manager.UpdateConfig(cfg)
				if err := l.app.applyReloadedConfig(cfg); err != nil {
					l.t.Fatal(err)
				}
				if tc.disable {
					l.check(2, "psi_system_cpu")
					<-time.After(30 * time.Second)
					l.check(3, "ticker")
					return
				}
				if tc.interval > 5 {
					<-time.After(time.Duration(tc.interval-5)*time.Second - time.Nanosecond)
					l.check(2, "psi_system_cpu")
					<-time.After(time.Nanosecond)
				}
				l.check(3, "psi_system_memory")
				<-time.After(time.Minute)
				l.check(3, "psi_system_memory")
			})
		})
	}
}

func TestPSIPendingWakeDoesNotBlockFallbackOrShutdown(t *testing.T) {
	testPSILoop(t, func(l *psiLoopTest) {
		<-time.After(290 * time.Second)
		l.send("cpu")
		l.check(3, "psi_system_cpu")
		l.send("io")
		l.check(3, "psi_system_cpu")
		<-time.After(10 * time.Second)
		l.check(4, "ticker")
	})
}

// Reproduce two wake sources per second while a decision scan takes 1.4 s.
// The next scan is due 30 seconds from completion even if the stream stops.
func TestPSIWakeDuringSlowDecision(t *testing.T) {
	testPSILoop(t, func(l *psiLoopTest) {
		<-time.After(time.Minute)
		l.scanDelay <- 1400 * time.Millisecond
		for second := range 30 {
			l.send("cpu")
			synctest.Wait()
			l.send("io")
			synctest.Wait()
			<-time.After(time.Second)
			if second > 0 {
				l.check(3, "psi_system_cpu")
			}
		}
		<-time.After(1400*time.Millisecond - time.Nanosecond)
		l.check(3, "psi_system_cpu")
		<-time.After(time.Nanosecond)
		l.check(4, "psi_system_io")
		<-time.After(time.Minute)
		l.check(4, "psi_system_io")
	})
}
