package state

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/fdefilippo/resman/cgroup"
	resmanmetrics "github.com/fdefilippo/resman/metrics"
)

const (
	decisionActivate   = "ACTIVATE_LIMITS"
	decisionMaintain   = "MAINTAIN_CURRENT_STATE"
	decisionDeactivate = "DEACTIVATE_LIMITS"
)

const minimumEligibleCPUShareForLoadOwnership = 0.5

type cpuLoadAttribution struct {
	measurable    bool
	eligibleShare float64
}

// ThresholdTracker tracks a threshold crossing over time.
type ThresholdTracker struct {
	firstOverThresholdTime time.Time // First threshold crossing.
	overThresholdCycles    int       // Cycles above threshold.
	totalCycles            int       // Total cycles.
	mu                     sync.RWMutex
}

type UserStabilityTracker struct {
	mu                  sync.RWMutex
	belowThresholdSince map[int]time.Time
}

func (m *Manager) makeDecision(metrics *SystemMetrics) (string, string) {
	cfg := m.GetConfig()
	m.mu.RLock()
	limitsActive := m.limitsActive || m.resourceLimitsActive
	limitsAppliedTime := m.limitsAppliedTime
	if m.resourceLimitsAppliedTime.After(limitsAppliedTime) {
		limitsAppliedTime = m.resourceLimitsAppliedTime
	}
	m.mu.RUnlock()

	// Get configuration values atomically to prevent inconsistency during reload
	minActiveTime := cfg.GetMinActiveTime()
	cpuReleaseThreshold := cfg.GetCPUReleaseThreshold()
	cpuThreshold := cfg.GetCPUThreshold()
	ignoreSystemLoad := cfg.GetIgnoreSystemLoad()
	cpuThresholdDuration := cfg.GetCPUThresholdDuration()

	// Evaluate activation thresholds independently for every resource. CPU
	// thresholds are percentages of the host, so the eligible per-core sum is
	// compared only after normalization by the online CPU count.
	cpuHostPercent, cpuMeasurable := eligibleHostCPUPercent(metrics)
	cpuExceeded := cpuMeasurable && cpuHostPercent >= float64(cpuThreshold)

	ramExceeded := false
	ramCoverageIncomplete := cfg.RAMEnabled && metrics.RAMEligibleUnavailableProcesses > 0
	if cfg.RAMEnabled && cfg.RAMThreshold > 0 && metrics.TotalMemoryMB > 0 {
		limitedRAMMB := float64(metrics.RAMEligibleUsageBytes) / (1024 * 1024)
		ramPercent := (limitedRAMMB / metrics.TotalMemoryMB) * 100
		ramExceeded = ramPercent >= float64(cfg.RAMThreshold)
	}

	ioPolicy := cfg.GetIODecisionPolicy()
	byteCoverageIncomplete := (byteRateLimit(ioPolicy.ReadBPS) > 0 || byteRateLimit(ioPolicy.WriteBPS) > 0) &&
		metrics.IOEligibleUnavailableProcesses > 0
	blockIOPSCoverageIncomplete := (ioPolicy.ReadIOPS > 0 || ioPolicy.WriteIOPS > 0) &&
		metrics.IOBlockIOPSUnavailableUsers > 0
	ioCoverageIncomplete := ioPolicy.Enabled && ioPolicy.Threshold > 0 &&
		(byteCoverageIncomplete || blockIOPSCoverageIncomplete)
	ioActivationPressure := evaluateIOPressure(ioPolicy, metrics, ioPolicy.Threshold)
	ioExceeded := ioActivationPressure.exceeded()
	ioThresholdPending := false

	// An activation delay must never bypass the release checks of an
	// active plan. Even a brief burst interrupts release stability.
	if !limitsActive && ioPolicy.ThresholdDuration > 0 && ioExceeded {
		ioTrackerReady := m.ioThresholdTracker.ShouldActivateLimits(
			ioActivationPressure.maxPercent,
			float64(ioPolicy.Threshold),
			time.Duration(ioPolicy.ThresholdDuration)*time.Second,
		)
		if !ioTrackerReady {
			// I/O is above threshold but has not remained there long enough.
			ioExceeded = false
			ioThresholdPending = true
		}
	} else {
		// Incomplete coverage cannot prove continuous pressure, so it resets the
		// duration guard even though it does not count as a below-threshold sample.
		m.ioThresholdTracker.Reset()
	}

	anyExceeded := cpuExceeded || ramExceeded || ioExceeded
	if !anyExceeded && ioThresholdPending {
		m.thresholdTracker.Reset()
		remaining := time.Duration(ioPolicy.ThresholdDuration)*time.Second - m.ioThresholdTracker.GetElapsed()
		return decisionMaintain, fmt.Sprintf(
			"IO threshold exceeded, waiting %s before activating limits (peak %.1f%% >= %d%%)",
			remaining.Round(time.Second),
			ioActivationPressure.maxPercent,
			ioPolicy.Threshold,
		)
	}

	// Evaluate release thresholds independently for every resource.
	cpuBelow := cpuMeasurable && cpuHostPercent < float64(cpuReleaseThreshold)

	ramBelow := true
	if cfg.RAMEnabled && cfg.RAMReleaseThreshold > 0 && metrics.TotalMemoryMB > 0 {
		limitedRAMMB := float64(metrics.RAMEligibleUsageBytes) / (1024 * 1024)
		ramPercent := (limitedRAMMB / metrics.TotalMemoryMB) * 100
		ramBelow = ramPercent < float64(cfg.RAMReleaseThreshold)
	}

	ioReleasePressure := evaluateIOReleasePressure(ioPolicy, metrics, ioPolicy.ReleaseThreshold)
	ioBelow := !ioCoverageIncomplete && !ioReleasePressure.exceeded()

	allBelow := cpuBelow && ramBelow && ioBelow

	// Active limits may be released only when all resource conditions allow it.
	if limitsActive {
		// All-or-nothing release protects the most recently activated
		// enforcement family from immediate release and reactivation.
		if time.Since(limitsAppliedTime) < time.Duration(minActiveTime)*time.Second {
			return decisionMaintain, "Limits active, waiting for minimum activation time from the most recent enforcement epoch"
		}

		if ioCoverageIncomplete || ramCoverageIncomplete {
			if m.stabilityTracker != nil {
				m.stabilityTracker.Reset()
			}
			if ramCoverageIncomplete {
				return decisionMaintain, ramCoverageReason(metrics, "current limits cannot be released safely")
			}
			return decisionMaintain, ioCoverageReason(metrics, blockIOPSCoverageIncomplete, "current limits cannot be released safely")
		}

		// Deactivate only when every resource is below its release threshold.
		if allBelow {
			if m.stabilityTracker == nil {
				m.stabilityTracker = newUserStabilityTracker()
			}

			// Only users with an authoritative applied CPU plan participate in
			// release stability. Configuration eligibility alone is not runtime state.
			m.mu.RLock()
			limitedUsers := make([]int, 0, len(m.activeUsers))
			for uid := range m.activeUsers {
				limitedUsers = append(limitedUsers, uid)
			}
			m.mu.RUnlock()
			// Release stability must consume the same authoritative sample used
			// for this decision, never a second observation scan.
			allUserMetrics := metrics.UserMetrics
			if allUserMetrics == nil {
				allUserMetrics = make(map[int]*resmanmetrics.UserMetrics)
			}

			// Preserve the historical three-poll cool-down as wall-clock time.
			// PSI-triggered cycles therefore cannot shorten the release guard.
			stabilityDuration := 3 * time.Duration(cfg.GetPollingInterval()) * time.Second
			// Per-user EMAs are per-core percentages; express the host release
			// threshold in that unit. cpuBelow guarantees a positive core count.
			stable := m.stabilityTracker.AllBelowThreshold(
				limitedUsers,
				allUserMetrics,
				float64(cpuReleaseThreshold)*float64(metrics.TotalCores),
				stabilityDuration,
				time.Now(),
			)

			if !metrics.SystemUnderLoad && stable {
				m.thresholdTracker.Reset()
				m.ioThresholdTracker.Reset()
				return decisionDeactivate, m.buildDeactivateReason(cpuHostPercent, cpuReleaseThreshold)
			}
			if !stable {
				return decisionMaintain, "Resources below thresholds but waiting for stability (cool-down period)"
			}
			return decisionMaintain, "Resources below thresholds but system still under load"
		}

		if m.stabilityTracker != nil {
			m.stabilityTracker.Reset()
		}
		if !cpuMeasurable {
			return decisionMaintain, cpuUnmeasurableReason
		}
		return decisionMaintain, "Limits active, at least one resource still above release threshold"
	}

	// When inactive, activate if any enabled resource exceeds its threshold.
	if anyExceeded {
		// Suppress only when measured CPU activity is primarily external to the
		// population that CPU enforcement can affect. Load average alone cannot
		// establish that attribution.
		if !ignoreSystemLoad && metrics.SystemUnderLoad {
			attribution := measureCPULoadAttribution(metrics)
			if !attribution.measurable {
				return decisionMaintain, "Threshold exceeded while system load attribution is unavailable because the host CPU sample is unavailable"
			}
			if attribution.eligibleShare < minimumEligibleCPUShareForLoadOwnership {
				return decisionMaintain, fmt.Sprintf(
					"Threshold exceeded while system load is primarily external: CPU-eligible users account for %.1f%% of measured CPU activity",
					attribution.eligibleShare*100,
				)
			}
		}

		// Apply the CPU duration guard only when CPU is the sole exceeded resource.
		if cpuExceeded && cpuThresholdDuration > 0 {
			shouldActivate := m.thresholdTracker.ShouldActivateLimits(
				cpuHostPercent,
				float64(cpuThreshold),
				time.Duration(cpuThresholdDuration)*time.Second,
			)
			if !shouldActivate && !ramExceeded && !ioExceeded {
				// CPU alone is above threshold but has not stayed there long enough.
				elapsed := m.thresholdTracker.GetElapsed()
				remaining := time.Duration(cpuThresholdDuration)*time.Second - elapsed
				return decisionMaintain, fmt.Sprintf(
					"CPU threshold exceeded, waiting %s before activating limits (CPU %.1f%% of host >= %d%%)",
					remaining.Round(time.Second),
					cpuHostPercent, cpuThreshold,
				)
			}
		}

		return decisionActivate, m.buildActivateReason(
			cpuExceeded,
			ramExceeded,
			ioExceeded,
			cpuHostPercent,
			cpuThreshold,
			ioActivationPressure,
			ioPolicy.Threshold,
		)
	}

	// No measured resource proves activation. Partial sums are lower bounds.
	m.thresholdTracker.Reset()
	m.ioThresholdTracker.Reset()
	if ramCoverageIncomplete {
		return decisionMaintain, ramCoverageReason(metrics, "zero pressure is not established")
	}
	if ioCoverageIncomplete {
		return decisionMaintain, ioCoverageReason(metrics, blockIOPSCoverageIncomplete, "zero pressure is not established")
	}
	if !cpuMeasurable {
		return decisionMaintain, cpuUnmeasurableReason
	}
	return decisionMaintain, "All resources within normal range"
}

// cpuUnmeasurableReason names why the CPU dimension neither activated nor
// released instead of reporting a measured state it could not establish.
const cpuUnmeasurableReason = "CPU thresholds cannot be evaluated because the online CPU count is unavailable"

// eligibleHostCPUPercent expresses the CPU-eligible process sum, an aggregate
// per-core percentage in which 100 is one fully busy CPU, as a percentage of the
// whole host. CPU_THRESHOLD and CPU_RELEASE_THRESHOLD are host percentages
// (1-100), so comparing the raw sum made a 16-CPU host activate at 0.75 of a
// CPU and practically never release (resman-fz0). Without a positive core count
// the CPU dimension is unmeasurable: it can neither activate nor release.
func eligibleHostCPUPercent(metrics *SystemMetrics) (float64, bool) {
	if metrics == nil || metrics.TotalCores <= 0 {
		return 0, false
	}
	return metrics.CPUEligibleCPUUsage / float64(metrics.TotalCores), true
}

// measureCPULoadAttribution compares host and eligible-user CPU in the same
// aggregate per-core percentage unit. Per-process sampling can exceed the host
// sample slightly because the windows are not identical, so the eligible value
// is clamped to the measured host total before calculating the share.
func measureCPULoadAttribution(metrics *SystemMetrics) cpuLoadAttribution {
	if metrics == nil || metrics.TotalCores <= 0 || !metrics.HostCPUUsageAvailable {
		return cpuLoadAttribution{}
	}

	hostAggregate := metrics.TotalCPUUsage * float64(metrics.TotalCores)
	if hostAggregate == 0 {
		return cpuLoadAttribution{measurable: true, eligibleShare: 1}
	}
	eligibleCPU := metrics.CPUEligibleCPUUsage
	if eligibleCPU < 0 {
		eligibleCPU = 0
	}
	if eligibleCPU > hostAggregate {
		eligibleCPU = hostAggregate
	}

	return cpuLoadAttribution{
		measurable:    true,
		eligibleShare: eligibleCPU / hostAggregate,
	}
}

func ramCoverageReason(metrics *SystemMetrics, consequence string) string {
	return fmt.Sprintf("RAM coverage incomplete for %d enforceable processes; %s", metrics.RAMEligibleUnavailableProcesses, consequence)
}

func ioCoverageReason(metrics *SystemMetrics, blockIOPSIncomplete bool, consequence string) string {
	if blockIOPSIncomplete && metrics.IOEligibleUnavailableProcesses > 0 {
		return fmt.Sprintf("I/O decision coverage incomplete: block IOPS unavailable for %d users and %d enforceable process samples unavailable; %s", metrics.IOBlockIOPSUnavailableUsers, metrics.IOEligibleUnavailableProcesses, consequence)
	}
	if blockIOPSIncomplete {
		return fmt.Sprintf("I/O decision coverage incomplete: block IOPS unavailable for %d users; %s", metrics.IOBlockIOPSUnavailableUsers, consequence)
	}
	return fmt.Sprintf("I/O decision coverage incomplete for %d enforceable processes; %s", metrics.IOEligibleUnavailableProcesses, consequence)
}

func (m *Manager) buildActivateReason(
	cpuExceeded, ramExceeded, ioExceeded bool,
	cpuHostPercent float64,
	cpuThreshold int,
	ioActivationPressure ioPressure,
	ioThreshold int,
) string {
	cfg := m.GetConfig()
	reasons := []string{}
	if cpuExceeded {
		reasons = append(reasons, fmt.Sprintf("CPU %.1f%% of host >= %d%%", cpuHostPercent, cpuThreshold))
	}
	if ramExceeded {
		reasons = append(reasons, fmt.Sprintf("RAM >= %d%%", cfg.RAMThreshold))
	}
	if ioExceeded {
		reasons = append(reasons, ioActivationPressure.reason(ioThreshold))
	}
	return fmt.Sprintf("Threshold exceeded: %s", strings.Join(reasons, ", "))
}

func (m *Manager) buildDeactivateReason(cpuHostPercent float64, cpuReleaseThreshold int) string {
	return fmt.Sprintf(
		"All resources below release thresholds (CPU %.1f%% of host < %d%%)",
		cpuHostPercent, cpuReleaseThreshold,
	)
}

func enforcementPolicyIntent(decision string) (cgroup.EnforcementPolicyIntent, error) {
	switch decision {
	case decisionActivate:
		return cgroup.EnforcementPolicyIntentActivate, nil
	case decisionDeactivate:
		return cgroup.EnforcementPolicyIntentDeactivate, nil
	case decisionMaintain:
		return cgroup.EnforcementPolicyIntentMaintain, nil
	default:
		return cgroup.EnforcementPolicyIntentNone, fmt.Errorf("unknown decision %q", decision)
	}
}

func appliedEnforcementAction(intent cgroup.EnforcementPolicyIntent) cgroup.AppliedEnforcementAction {
	switch intent {
	case cgroup.EnforcementPolicyIntentActivate:
		return cgroup.AppliedEnforcementActionActivate
	case cgroup.EnforcementPolicyIntentDeactivate:
		return cgroup.AppliedEnforcementActionDeactivate
	case cgroup.EnforcementPolicyIntentMaintain:
		return cgroup.AppliedEnforcementActionMaintain
	default:
		return cgroup.AppliedEnforcementActionNone
	}
}

func (m *Manager) publishEnforcementCycleState(state cgroup.EnforcementCycleState) error {
	state = cgroup.NormalizedEnforcementCycleState(state, m.enforcementStatus)
	m.mu.Lock()
	changed := state != m.enforcementCycleState
	m.enforcementCycleState = state
	m.mu.Unlock()
	if !changed {
		return nil
	}
	return m.logger.InfoChecked("Enforcement action state changed",
		"enforcement_mode", state.Mode,
		"requested_policy_intent", state.RequestedIntent,
		"applied_enforcement_action", state.AppliedAction,
		"enforcement_block_reason", state.BlockReason,
	)
}

func (m *Manager) executeDecision(decision string, metrics *SystemMetrics) error {
	if m.enforcementStatus.Mode == cgroup.EnforcementModeObservationOnly {
		m.recordObservationOnlyIntent(decision, metrics)
		return nil
	}
	if m.enforcementStatus.Mode == cgroup.EnforcementModeSystemdNative {
		switch decision {
		case "ACTIVATE_LIMITS":
			return m.activateSystemdEnforcement(metrics)
		case "DEACTIVATE_LIMITS":
			return m.restoreSystemdCPUPoints(context.Background())
		case "MAINTAIN_CURRENT_STATE":
			// The first control-cycle stage already reconciled topology and
			// capacity for CPU. Resource authority depends on the freshly
			// collected per-resource eligible sets and is reconciled here.
			m.mu.RLock()
			resourcesRequested := m.systemdResourcesRequested
			m.mu.RUnlock()
			if resourcesRequested {
				return m.reconcileSystemdResources(context.Background(), metrics, m.GetConfig())
			}
			return nil
		default:
			return fmt.Errorf("unknown decision '%s': expected ACTIVATE_LIMITS, DEACTIVATE_LIMITS, or MAINTAIN_CURRENT_STATE", decision)
		}
	}
	return fmt.Errorf("unsupported enforcement mode %q", m.enforcementStatus.Mode)
}

func (m *Manager) recordObservationOnlyIntent(decision string, metrics *SystemMetrics) int {
	m.mu.Lock()

	switch decision {
	case "ACTIVATE_LIMITS":
		m.requestedCPUUsers = make(map[int]bool, len(metrics.CPUEligibleUsers))
		for _, uid := range metrics.CPUEligibleUsers {
			m.requestedCPUUsers[uid] = true
			m.cpuPointsLifecycleEvents[uid] = cpuPointsLifecycleEvent{
				state: resmanmetrics.CPUPointsLifecycleEligibleInactive,
			}
		}
		ramEligible := make(map[int]bool, len(metrics.RAMEligibleUsers))
		for _, uid := range metrics.RAMEligibleUsers {
			ramEligible[uid] = true
		}
		ioEligible := make(map[int]bool, len(metrics.IOEligibleUsers))
		for _, uid := range metrics.IOEligibleUsers {
			ioEligible[uid] = true
		}
		for uid := range metrics.UserMetrics {
			current := m.resourceLimits[uid]
			current.ram = m.cfg.RAMEnabled && ramEligible[uid]
			current.io = m.cfg.IOEnabled && ioEligible[uid]
			if !current.ram && !current.io && !current.ramApplied && !current.ioApplied && !current.swap {
				delete(m.resourceLimits, uid)
			} else {
				m.resourceLimits[uid] = current
			}
		}
	case "DEACTIVATE_LIMITS":
		m.requestedCPUUsers = make(map[int]bool)
		for uid, current := range m.resourceLimits {
			current.ram = false
			current.io = false
			if !current.ramApplied && !current.ioApplied && !current.swap {
				delete(m.resourceLimits, uid)
			} else {
				m.resourceLimits[uid] = current
			}
		}
	}
	m.mu.Unlock()
	return 0
}

func newUserStabilityTracker() *UserStabilityTracker {
	return &UserStabilityTracker{belowThresholdSince: make(map[int]time.Time)}
}

// AllBelowThreshold reports whether every listed user has remained below the
// CPU threshold for the complete required duration.
func (t *UserStabilityTracker) AllBelowThreshold(
	users []int,
	userMetrics map[int]*resmanmetrics.UserMetrics,
	threshold float64,
	requiredDuration time.Duration,
	now time.Time,
) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	currentUsers := make(map[int]struct{}, len(users))
	stable := true
	for _, uid := range users {
		currentUsers[uid] = struct{}{}
		metrics, ok := userMetrics[uid]
		if !ok || metrics == nil || metrics.EnforceableUsage.CPUUsageEMA >= threshold {
			delete(t.belowThresholdSince, uid)
			stable = false
			continue
		}

		since, tracked := t.belowThresholdSince[uid]
		if !tracked || now.Before(since) {
			t.belowThresholdSince[uid] = now
			stable = false
			continue
		}
		if now.Sub(since) < requiredDuration {
			stable = false
		}
	}

	for uid := range t.belowThresholdSince {
		if _, exists := currentUsers[uid]; !exists {
			delete(t.belowThresholdSince, uid)
		}
	}
	return stable
}

// ForgetUsers discards release stability state for users leaving the limited set.
func (t *UserStabilityTracker) ForgetUsers(users []int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, uid := range users {
		delete(t.belowThresholdSince, uid)
	}
}

// Reset discards release stability state from the current limiting epoch.
func (t *UserStabilityTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.belowThresholdSince = make(map[int]time.Time)
}

// Reset clears threshold activation state.
func (t *ThresholdTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.firstOverThresholdTime = time.Time{}
	t.overThresholdCycles = 0
	t.totalCycles = 0
}

// ShouldActivateLimits checks if limits should be activated based on threshold duration.
func (t *ThresholdTracker) ShouldActivateLimits(
	currentCPU float64,
	threshold float64,
	requiredDuration time.Duration,
) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if currentCPU >= threshold {
		t.overThresholdCycles++

		if t.firstOverThresholdTime.IsZero() {
			t.firstOverThresholdTime = time.Now()
		}

		elapsed := time.Since(t.firstOverThresholdTime)
		t.totalCycles++

		// Activate only after the required duration.
		if elapsed >= requiredDuration {
			return true
		}
	} else {
		// Reset after the value falls below the threshold.
		t.firstOverThresholdTime = time.Time{}
		t.overThresholdCycles = 0
	}

	return false
}

// GetElapsed returns the elapsed time since the first threshold crossing.
func (t *ThresholdTracker) GetElapsed() time.Duration {
	t.mu.RLock()
	defer t.mu.RUnlock()

	if t.firstOverThresholdTime.IsZero() {
		return 0
	}
	return time.Since(t.firstOverThresholdTime)
}
