package metrics

import "testing"

func TestProcessOnlyPrometheusObservationDoesNotInventSliceAccounting(t *testing.T) {
	exporter := newCPUPointsTestExporter(t)
	unavailable := "unavailable"
	exporter.UpdateUserSnapshot(UserExporterMetrics{UID: 1002, Username: "service", CPUUsagePercent: 40, MemoryUsageBytes: 32 << 20, ProcessCount: 3,
		CPUPoints: CPUPointsUserSnapshot{UID: 1002, Username: "service", ConfiguredClass: "best_effort", CPUEnforcementRequested: true,
			LifecycleState: CPUPointsLifecycleEligibleInactive, ProcessCoverage: CPUPointsCoverageUnavailable, ObservedProcessCount: 3,
			CPUAuthorityCoverage: &unavailable, RAMCoverage: &unavailable, IOCoverage: &unavailable}})
	if gatheredMetricValue(t, exporter, "resman_user_cpu_usage_percent") != 40 || gatheredMetricValue(t, exporter, "resman_user_process_count") != 3 {
		t.Fatal("process-only observation disappeared")
	}
	for _, name := range []string{"resman_user_cpu_points_applied_weight", "resman_user_cpu_points_programmed_weight", "resman_user_cpu_points_observed_weight", "resman_user_ram_cgroup_memory_current_bytes", "resman_user_cpu_points_leaf_usage_microseconds_delta"} {
		if hasMetricFamily(t, exporter, name) {
			t.Fatalf("fabricated slice series: %s", name)
		}
	}
	assertGaugeLabelValue(t, exporter, "resman_user_cpu_points_lifecycle_state", "state", "eligible_inactive", 1)
	assertGaugeLabelValue(t, exporter, "resman_user_cpu_points_process_coverage", "coverage", "unavailable", 1)
	assertGaugeLabelValue(t, exporter, "resman_user_ram_cgroup_coverage", "coverage", "unavailable", 1)
	assertGaugeLabelValue(t, exporter, "resman_user_io_coverage", "coverage", "unavailable", 1)
}

func TestFlatSliceWithoutProcessSampleDoesNotPublishZeroUIDUsage(t *testing.T) {
	exporter := newCPUPointsTestExporter(t)
	weight := uint64(3300)
	class := "root"
	coverage := "complete"
	snapshot := CPUPointsUserSnapshot{UID: 0, Username: "root", ConfiguredClass: class, LifecycleState: CPUPointsLifecycleApplied, AppliedClass: &class, AppliedWeight: &weight, ObservedWeight: &weight, AppliedToProcesses: true, ProcessCoverage: CPUPointsCoverageComplete, IOCoverage: &coverage}
	exporter.UpdateUserSnapshot(UserExporterMetrics{UID: 0, Username: "root", CPUUsagePercent: 30, CPUPoints: snapshot})
	snapshot.ProcessObservationUnavailable = true
	exporter.UpdateUserSnapshot(UserExporterMetrics{UID: 0, Username: "root", CPUPoints: snapshot})
	for _, name := range []string{"resman_user_cpu_usage_percent", "resman_user_memory_usage_bytes", "resman_user_process_count", "resman_user_cpu_points_observed_processes", "resman_user_cpu_points_enforceable_processes", "resman_user_io_read_bytes_total", "resman_user_io_write_bytes_total", "resman_user_cpu_limit_active"} {
		if hasMetricFamily(t, exporter, name) {
			t.Fatalf("unavailable process sample exported as zero: %s", name)
		}
	}
	if got := gatheredMetricValue(t, exporter, "resman_user_cpu_points_observed_weight"); got != 3300 {
		t.Fatalf("slice weight disappeared: %v", got)
	}
	snapshot.AppliedToProcesses = false
	if got := gatheredMetricValue(t, exporter, "resman_user_cpu_points_programmed_weight"); got != 3300 {
		t.Fatalf("programmed slice weight disappeared: %v", got)
	}
	exporter.UpdateUserSnapshot(UserExporterMetrics{UID: 0, Username: "root", CPUPoints: snapshot})
	if hasMetricFamily(t, exporter, "resman_user_cpu_points_applied_weight") || !hasMetricFamily(t, exporter, "resman_user_cpu_points_programmed_weight") {
		t.Fatal("programmed and currently verified weights were conflated")
	}
	exporter.UpdateUserSnapshot(UserExporterMetrics{UID: 0, Username: "root"})
	if hasMetricFamily(t, exporter, "resman_user_cpu_points_observed_weight") || hasMetricFamily(t, exporter, "resman_user_io_coverage") || hasMetricFamily(t, exporter, "resman_user_cpu_points_programmed_weight") {
		t.Fatal("departed slice retained native observations")
	}
	exporter.UpdateUserSnapshot(UserExporterMetrics{UID: 0, Username: "root", CPUPoints: snapshot})
	exporter.CleanupUserMetrics(map[int]bool{})
	if hasMetricFamily(t, exporter, "resman_user_cpu_points_observed_weight") || hasMetricFamily(t, exporter, "resman_user_io_coverage") || hasMetricFamily(t, exporter, "resman_user_cpu_points_programmed_weight") {
		t.Fatal("cleanup retained native observations")
	}
}

func TestPrometheusPartialMemory(t *testing.T) {
	exporter := newCPUPointsTestExporter(t)
	for _, tc := range []struct {
		name    string
		bytes   uint64
		missing bool
	}{
		{"complete", 8192, false},
		{"partial", 1024, true},
		{"entirely missing", 0, true},
		{"known zero", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exporter.UpdateUserSnapshot(UserExporterMetrics{UID: 1000, Username: "alice", MemoryUsageBytes: tc.bytes, MemoryUnavailable: tc.missing, ProcessCount: 2, CPUUsagePercent: 35})
			exporter.UpdateSystemSnapshot(SystemExporterMetrics{
				ObservedUsersMemoryUsage: tc.bytes, ObservedUsersMemoryUnavailable: tc.missing,
				CPUEligibleUsersMemoryUsage: tc.bytes, CPUEligibleUsersMemoryUnavailable: tc.missing,
				RAMEligibleUsersMemoryUsage: tc.bytes, RAMEligibleUsersMemoryUnavailable: tc.missing,
			})
			for _, name := range []string{"resman_user_memory_usage_bytes", "resman_all_users_memory_usage_bytes", "resman_cpu_eligible_users_memory_usage_bytes", "resman_ram_eligible_users_memory_usage_bytes"} {
				if tc.missing {
					if hasMetricFamily(t, exporter, name) {
						t.Errorf("%s still exports partial or stale data", name)
					}
				} else if value := gatheredMetricValue(t, exporter, name); value != float64(tc.bytes) {
					t.Errorf("%s = %v, want %d", name, value, tc.bytes)
				}
			}
			if gatheredMetricValue(t, exporter, "resman_user_cpu_usage_percent") != 35 || gatheredMetricValue(t, exporter, "resman_user_process_count") != 2 {
				t.Fatal("lost unrelated observations")
			}
		})
	}
}
