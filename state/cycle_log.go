package state

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/fdefilippo/resman/logging"
)

type activationThresholds struct {
	cpu, ram, io bool
}

type appliedResources struct {
	ram, io, swap bool
}

// cycleLogState only observes completed work. The control operation gate
// serializes it independently of the logger's dynamically selected level.
type cycleLogState struct {
	thresholds       activationThresholds
	resources        map[int]appliedResources
	blackoutEnd      time.Time
	window           cycleLogWindow
	degraded, writes logging.FailureWindow
}

type cycleLogWindow struct {
	start                    time.Time
	completed, degraded, psi int
	total, longest           time.Duration
}

func (m *Manager) reportCycle(run *controlCycleContext, degraded bool) error {
	now := run.startTime.Add(run.duration)
	log := &m.cycleLog
	var errs []error
	previous := log.thresholds
	current := run.thresholds
	if current.cpu && !previous.cpu || current.ram && !previous.ram || current.io && !previous.io {
		errs = append(errs, m.logger.InfoChecked("Resource activation threshold reached",
			"cycle_id", run.cycleID, "cpu", current.cpu, "ram", current.ram, "io", current.io,
			"decision_reason", run.reason))
	}
	log.thresholds = current
	errs = append(errs, m.reportResourceChanges(run.cycleID))

	if degraded {
		key := fmt.Sprintf("%s/%d/%d/%d", run.failedStage, len(run.deferredErrors), len(run.degradedErrors), len(run.degradedWarnings))
		if report, suppressed := log.degraded.Failure(now, key); report {
			errs = append(errs, m.logger.WarnChecked("Control cycle degraded",
				"cycle_id", run.cycleID, "failed_stage", run.failedStage,
				"deferred_error_count", len(run.deferredErrors)+len(run.degradedErrors),
				"degraded_warning_count", len(run.degradedWarnings), "suppressed_since_last_report", suppressed))
		}
	} else if failures, suppressed := log.degraded.Recovered(); failures > 0 {
		errs = append(errs, m.logger.InfoChecked("Control cycle recovered",
			"cycle_id", run.cycleID, "degraded_cycles", failures, "suppressed_since_last_report", suppressed))
	}

	window := &log.window
	if window.start.IsZero() {
		window.start = run.startTime
	}
	window.completed++
	if degraded {
		window.degraded++
	}
	if strings.HasPrefix(run.trigger, "psi_") {
		window.psi++
	}
	window.total += run.duration
	window.longest = max(window.longest, run.duration)
	if elapsed := now.Sub(window.start); elapsed >= logging.SummaryInterval {
		err := m.logger.InfoChecked("Control cycle summary",
			"window_seconds", int64(elapsed/time.Second), "completed", window.completed,
			"degraded", window.degraded, "psi_cycles", window.psi,
			"mean_duration_ms", window.total.Milliseconds()/int64(window.completed),
			"max_duration_ms", window.longest.Milliseconds(),
			"eligible_users", run.metrics.CPUEligibleUsersCount, "active_limited_users", run.activeLimitedUsers,
			"cpu_eligible_users_host_cpu_percent", eligibleHostCPUPercentLogValue(run.metrics))
		if err == nil {
			*window = cycleLogWindow{start: now}
		} else {
			errs = append(errs, fmt.Errorf("write control-cycle summary: %w", err))
		}
	}
	return errors.Join(errs...)
}

// reportResourceChanges complements CPU plan publication with the observed
// RAM and I/O membership, including replacements at an unchanged user count.
func (m *Manager) reportResourceChanges(cycleID int64) error {
	var current map[int]appliedResources
	var ram, io int
	m.mu.RLock()
	for uid, limits := range m.resourceLimits {
		if !limits.ramApplied && !limits.ioApplied {
			continue
		}
		if current == nil {
			current = make(map[int]appliedResources)
		}
		current[uid] = appliedResources{ram: limits.ramApplied, io: limits.ioApplied, swap: limits.swap}
		if limits.ramApplied {
			ram++
		}
		if limits.ioApplied {
			io++
		}
	}
	m.mu.RUnlock()
	if maps.Equal(m.cycleLog.resources, current) {
		return nil
	}
	m.cycleLog.resources = current
	return m.logger.InfoChecked("Applied resource limits changed", "cycle_id", cycleID,
		"ram_limited_users", ram, "io_limited_users", io)
}
