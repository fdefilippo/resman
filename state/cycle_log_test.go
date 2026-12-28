package state

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/metrics"
)

type cycleCapture struct {
	failingCompletionLogger
	debug, info, warn []string
	fields            map[string]interface{}
	failure           string
}

func (l *cycleCapture) DebugChecked(msg string, _ ...interface{}) error {
	l.debug = append(l.debug, msg)
	return nil
}

func (l *cycleCapture) InfoChecked(msg string, fields ...interface{}) error {
	l.info = append(l.info, msg)
	l.fields = make(map[string]interface{})
	for i := 0; i < len(fields); i += 2 {
		l.fields[fields[i].(string)] = fields[i+1]
	}
	if msg == l.failure {
		return errors.New("injected sink failure")
	}
	return nil
}

func (l *cycleCapture) WarnChecked(msg string, _ ...interface{}) error {
	l.warn = append(l.warn, msg)
	return nil
}

func TestRoutineCycleVerbosity(t *testing.T) {
	log := &cycleCapture{}
	m := &Manager{logger: log}
	run := &controlCycleContext{cfg: config.DefaultConfig(), metrics: &SystemMetrics{}, startTime: time.Now()}
	if err := m.stageLogCompletion(run); err != nil {
		t.Fatal(err)
	}
	if len(log.info) != 0 || len(log.warn) != 0 || len(log.debug) != 1 || log.debug[0] != "Control cycle completed" {
		t.Fatalf("unexpected routine logs: %+v", log)
	}
}

func TestFiveMinuteCycleSummary(t *testing.T) {
	log := &cycleCapture{}
	m := &Manager{logger: log}
	start := time.Unix(1000, 0)
	run := &controlCycleContext{metrics: &SystemMetrics{}, duration: 1200 * time.Millisecond, trigger: "psi_system_cpu"}
	for i := range 500 {
		run.startTime = start.Add(time.Duration(i) * run.duration)
		if err := m.reportCycle(run, false); err != nil {
			t.Fatal(err)
		}
		if len(log.info) != (i+1)/250 {
			t.Fatalf("cycle %d: INFO %v", i+1, log.info)
		}
	}
	if log.info[0] != "Control cycle summary" || log.fields["completed"] != 250 || log.fields["psi_cycles"] != 250 ||
		log.fields["max_duration_ms"] != int64(1200) || log.fields["mean_duration_ms"] != int64(1200) {
		t.Fatalf("wrong summary: %+v", log)
	}
	log.failure = "Control cycle summary"
	run.startTime = run.startTime.Add(5 * time.Minute)
	if err := m.reportCycle(run, false); err == nil {
		t.Fatal("lost summary sink failure")
	}
	log.failure = ""
	if err := m.reportCycle(run, false); err != nil || log.fields["completed"] != 2 {
		t.Fatalf("retry: %v %+v", err, log)
	}
}

func TestThresholdsBeforeDurationGuards(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.CPUThreshold = 80
	cfg.CPUThresholdDuration = 90
	cfg.RAMEnabled = true
	cfg.RAMThreshold = 80
	log := &cycleCapture{}
	m, err := NewManager(cfg, &mockMetricsCollector{}, &mockCgroupManager{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.logger = log
	run := &controlCycleContext{cfg: cfg, startTime: time.Now(), metrics: &SystemMetrics{TotalCores: 4, TotalMemoryMB: 100}}
	for _, tc := range []struct {
		name   string
		cpu    float64
		ram    uint64
		events int
	}{
		{"normal", 0, 0, 0}, {"waiting", 320, 0, 1}, {"still waiting", 340, 0, 1},
		{"additional RAM crossing", 340, 90, 2}, {"below", 0, 0, 2}, {"new crossing", 325, 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run.metrics.CPUEligibleCPUUsage = tc.cpu
			run.metrics.RAMEligibleUsageBytes = tc.ram * 1024 * 1024
			if err := m.stageMakeDecision(run); err != nil {
				t.Fatal(err)
			}
			if tc.name == "waiting" && (run.decision != decisionMaintain || !strings.Contains(run.reason, "waiting")) {
				t.Fatal(run.reason)
			}
			if err := m.stageLogCompletion(run); err != nil {
				t.Fatal(err)
			}
			if len(log.info) != tc.events {
				t.Fatalf("events=%v reason=%s", log.info, run.reason)
			}
		})
	}
}

func TestResourceMembershipAndDegradation(t *testing.T) {
	log := &cycleCapture{}
	m := &Manager{logger: log, resourceLimits: map[int]userResourceLimitState{5: {ramApplied: true}}}
	run := &controlCycleContext{cfg: config.DefaultConfig(), startTime: time.Now(), metrics: &SystemMetrics{}, degradedWarnings: []error{errors.New("observation unavailable")}}
	for range 3 {
		if err := m.stageLogCompletion(run); err != nil {
			t.Fatal(err)
		}
	}
	if len(log.warn) != 1 || len(log.info) != 1 || log.fields["ram_limited_users"] != 1 {
		t.Fatalf("%+v", log)
	}
	delete(m.resourceLimits, 5)
	m.resourceLimits[6] = userResourceLimitState{ramApplied: true}
	if err := m.stageLogCompletion(run); err != nil {
		t.Fatal(err)
	}
	delete(m.resourceLimits, 6)
	run.degradedWarnings = nil
	if err := m.stageLogCompletion(run); err != nil {
		t.Fatal(err)
	}
	if len(log.info) != 4 || log.info[3] != "Control cycle recovered" || log.fields["suppressed_since_last_report"] != uint64(3) {
		t.Fatalf("%+v", log)
	}
}

type retryCollector struct {
	mockMetricsCollector
	writer   *metrics.DBWriter
	failure  error
	attempts int
}

func (c *retryCollector) GetDBWriter() *metrics.DBWriter { return c.writer }
func (c *retryCollector) WriteMetricsToDatabase(metrics.PersistenceBatch) error {
	c.attempts++
	return c.failure
}

func TestDatabaseWarningsPreserveAllAttempts(t *testing.T) {
	log := &persistenceObservationLogger{}
	exporter := &mockPrometheusExporter{}
	collector := &retryCollector{writer: metrics.NewDBWriter(nil, 0), failure: errors.New("timeout")}
	m := &Manager{logger: log, metricsCollector: collector, prometheusExporter: exporter}
	for range 5 {
		m.writeDatabaseMetrics(&SystemMetrics{})
	}
	collector.failure = errors.New("disk full")
	m.writeDatabaseMetrics(&SystemMetrics{})
	collector.failure = nil
	m.writeDatabaseMetrics(&SystemMetrics{})
	if collector.attempts != 7 || len(exporter.recordedErrors()) != 6 || len(log.warns) != 2 || len(log.infos) != 1 ||
		log.infos[0] != "Metrics database writes recovered" || logFieldsByKey(t, log.warnFields[1])["suppressed_since_last_report"] != uint64(4) {
		t.Fatalf("attempts=%d errors=%v logs=%+v", collector.attempts, exporter.recordedErrors(), log)
	}
}
