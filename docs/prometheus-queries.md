# Prometheus Query Examples for ResMan

This document provides example PromQL queries for monitoring ResMan metrics.

## Table of Contents

- [System Overview](#system-overview)
- [Per-User Metrics](#per-user-metrics)
- [Memory Analysis](#memory-analysis)
- [Process Analysis](#process-analysis)
- [Limit Status](#limit-status)
- [Certified Block IOPS](#certified-block-iops)
- [Weighted I/O Policy](#weighted-io-policy)
- [Performance Metrics](#performance-metrics)
- [Error Tracking](#error-tracking)
- [Alerting Queries](#alerting-queries)

---

## System Overview

### Total CPU Usage
```promql
# Current total CPU usage percentage
resman_cpu_total_usage_percent
```

### CPU Usage Trend (1 hour)
```promql
# Total CPU usage over time
resman_cpu_total_usage_percent[1h]
```

The total CPU gauge is the observation stream. An unavailable refresh preserves its
last valid value; it is never overwritten with a fabricated zero. Check the
observation-owned availability before treating the value as fresh:

```promql
# Latest observation refresh produced a comparable host CPU sample
resman_observation_host_cpu_sample_available

# Bounded causes of unavailable observation samples
sum by (reason) (increase(resman_observation_host_cpu_sample_unavailable_total[1h]))
```

Use the separate decision-owned availability series when diagnosing system-load
attribution:

```promql
# Latest control cycle could compare the host CPU jiffy sample
resman_control_cycle_host_cpu_sample_available

# Bounded causes of unavailable decision samples
sum by (reason) (increase(resman_control_cycle_host_cpu_sample_unavailable_total[1h]))
```

### User CPU Usage vs Total
```promql
# Compare total vs user CPU usage
resman_cpu_total_usage_percent
resman_all_users_cpu_usage_percent
```

### System Load Average
```promql
# Current system load (1 minute average)
resman_system_load_average
```

### Load per CPU Core
```promql
# Normalized load per core
resman_system_load_average / resman_cpu_total_cores
```

---

## Per-User Metrics

### Top 5 Users by CPU Usage
```promql
topk(5, resman_user_cpu_usage_percent)
```

### Top 10 Users by Memory Usage
```promql
topk(10, resman_user_memory_usage_bytes)
```

### CPU Usage for Specific User
```promql
# By username
resman_user_cpu_usage_percent{username="francesco"}

# By UID
resman_user_cpu_usage_percent{uid="1000"}
```

### Memory Usage for Specific User
```promql
resman_user_memory_usage_bytes{username="francesco"}
```

### All Users Sorted by CPU (Descending)
```promql
sort_desc(resman_user_cpu_usage_percent)
```

### Users with CPU > 50%
```promql
resman_user_cpu_usage_percent > 50
```

### CPU Usage Rate of Change (5 min)
```promql
# Positive = increasing, Negative = decreasing
deriv(resman_user_cpu_usage_percent[5m])
```

### CPU Usage Average (1 hour) per User
```promql
avg_over_time(resman_user_cpu_usage_percent[1h])
```

---

## Memory Analysis

A user with incomplete process memory has no memory series for that sample.
The all-user total and each policy total are omitted independently when any
contributing process lacks a measurement. A sum of the remaining user series
may understate usage. Use the complete total for each host below.

### Total Memory Used by All Users
```promql
resman_all_users_memory_usage_bytes
```

### Total Memory in GB
```promql
resman_all_users_memory_usage_bytes / 1024 / 1024 / 1024
```

### Memory Distribution Among Users
```promql
# Percentage of total user memory per user
resman_user_memory_usage_bytes
/ ignoring(uid, username) group_left() resman_all_users_memory_usage_bytes * 100
```

### Memory Growth Rate (per minute)
```promql
# Positive = growing, Negative = shrinking
deriv(resman_user_memory_usage_bytes[5m]) * 60
```

### Users Using More Than 1GB Memory
```promql
resman_user_memory_usage_bytes > 1073741824
```

### Users Using More Than 2GB Memory
```promql
resman_user_memory_usage_bytes > 2147483648
```

### Memory per User (Human Readable)
```promql
# In MB
resman_user_memory_usage_bytes / 1024 / 1024
```

---

## Process Analysis

### Total Processes Across All Users
```promql
sum(resman_user_process_count)
```

### Processes per User
```promql
resman_user_process_count
```

### Users with Most Processes
```promql
sort_desc(resman_user_process_count)
```

### Users with More Than 100 Processes
```promql
resman_user_process_count > 100
```

### Average Processes per Active User
```promql
avg(resman_user_process_count)
```

### Process Count Trend (1 hour)
```promql
# Change in process count over time
delta(resman_user_process_count[1h])
```

---

## Limit Status

### Users with CPU Limits Currently Active
```promql
# Returns 1 for users with active limits
resman_user_cpu_limit_active == 1
```

### Count of CPU-Limited Users
```promql
count(resman_user_cpu_limit_active == 1)
```

### CPU-Limited Users with High CPU
```promql
resman_user_cpu_usage_percent > 50 and resman_user_cpu_limit_active == 1
```

### CPU Limits Activation Status
```promql
# 1 = CPU limits active, 0 = inactive
resman_cpu_limits_active
```

### Confirmed Limit Activations (Last Hour)
```promql
increase(resman_cpu_limits_activated_total[1h])
```

### Confirmed Limit Deactivations (Last Hour)
```promql
increase(resman_cpu_limits_deactivated_total[1h])
```

### Limit Activation Rate
```promql
# Activations per minute
rate(resman_cpu_limits_activated_total[5m]) * 60
```

---

## Weighted I/O Policy

Weighted I/O activation is asynchronous and independent from CPU, RAM and hard-I/O
enforcement. Read the one-hot lifecycle before interpreting the application gauges:

```promql
# Current lifecycle and bounded reason
resman_io_device_weight_state == 1
resman_io_device_weight_reason == 1
resman_io_device_weight_mechanism == 1
resman_io_device_weight_programming_state == 1
resman_io_device_weight_readback_state == 1
```

`refused_observation` is re-evaluated automatically. Only
`refused_intervention` requires host correction followed by a reload or restart.

```promql
# Functional proof versus complete production application
resman_io_device_weight_functionally_accepted
resman_io_device_weight_programmed
resman_io_device_weight_read_back

# Retained controlled-contention qualification; never an authorization gate
resman_io_device_weight_effect_qualified
resman_io_device_weight_effect_qualification_info == 1

# Programmed slices whose UID workload coverage is partial
resman_io_device_weight_partial_users
resman_io_device_weight_complete_users
resman_io_device_weight_unavailable_users
resman_io_device_weight_authority_coverage == 1

# Current sibling denominator and exact values along the programming path
resman_io_device_weight_sibling_slices
resman_io_device_weight_total_points
resman_io_device_weight_value
resman_io_device_weight_nominal_share

# Time since request and time remaining until the scheduled retry
resman_io_device_weight_requested_seconds
resman_io_device_weight_next_retry_seconds

# Keep read-only classification separate from mutating transient probes
increase(resman_io_device_weight_classification_attempts_total[10m])
increase(resman_io_device_weight_probe_attempts_total[10m])
```

Production observation of the delivered share is intentionally not inferred from
programming. The current release publishes
`resman_io_device_weight_observed_delivery{state="not_measured"} == 1`.

---

## Performance Metrics

### Control Cycle Duration (Average)
```promql
# Average duration of control cycles
rate(resman_control_cycle_duration_seconds_sum[5m])
/ rate(resman_control_cycle_duration_seconds_count[5m])
```

### Control Cycle Duration (95th Percentile)
```promql
histogram_quantile(0.95, rate(resman_control_cycle_duration_seconds_bucket[5m]))
```

### Control Cycles per Minute
```promql
rate(resman_control_cycle_duration_seconds_count[5m]) * 60
```

### Active Users Count
```promql
resman_all_users_count
```

### CPU-Limited Users Count
```promql
resman_cpu_actively_limited_users_count
```

### System Memory Usage
```promql
resman_memory_usage_megabytes
```

---

## Error Tracking

### Processes Missing Required Procfs Access
```promql
resman_procfs_unavailable_processes > 0
```

The bounded `access` label is `executable_identity` or `io_decision`. A non-zero
value means process policy or I/O decisions are operating conservatively.
An executable can be unavailable after the main thread exits even when the
remaining threads are active. A failed I/O read invalidates both the current
interval and the next interval while the collector rebuilds its baseline.

### Error Rate by Component
```promql
sum by (component) (rate(resman_errors_total[5m]))
```

### Total Errors (Last Hour)
```promql
sum(increase(resman_errors_total[1h]))
```

### Errors by Type
```promql
sum by (error_type) (rate(resman_errors_total[1h]))
```

### Error Rate Trend
```promql
# Compare current vs previous hour
sum(rate(resman_errors_total[1h]))
- sum(rate(resman_errors_total[1h] offset 1h))
```

---

## Alerting Queries

### High CPU Usage Alert
```promql
# User CPU > 90% for 5 minutes
resman_user_cpu_usage_percent > 90
```

### High Memory Usage Alert
```promql
# User memory > 4GB for 10 minutes
resman_user_memory_usage_bytes > 4294967296
```

### Too Many Processes Alert
```promql
# User has > 500 processes for 5 minutes
resman_user_process_count > 500
```

### System Overload Alert
```promql
# Load per core > 2 for 5 minutes
(resman_system_load_average / resman_cpu_total_cores) > 2
```

### CPU Limits Not Activating Alert
```promql
# High CPU but limits not active
resman_all_users_cpu_usage_percent > 80 and resman_cpu_limits_active == 0
```

### Frequent CPU Limit Toggling Alert
```promql
# More than 5 confirmed state changes in 10 minutes
(increase(resman_cpu_limits_activated_total[10m])
 + increase(resman_cpu_limits_deactivated_total[10m])) > 5
```

### Control Cycle Too Slow Alert
```promql
# Average cycle > 10 seconds
(rate(resman_control_cycle_duration_seconds_sum[5m])
 / rate(resman_control_cycle_duration_seconds_count[5m])) > 10
```

### High Error Rate Alert
```promql
# More than 10 errors in 5 minutes
sum(increase(resman_errors_total[5m])) > 10
```

---

## Grafana Panel Examples

### CPU Usage by User (Time Series)
```promql
resman_user_cpu_usage_percent
```
- **Visualization**: Time series
- **Legend**: `{{username}} (UID: {{uid}})`
- **Unit**: Percent (0-100)

### Memory Usage by User (Time Series)
```promql
resman_user_memory_usage_bytes
```
- **Visualization**: Time series
- **Legend**: `{{username}}`
- **Unit**: Bytes

### User Resource Table
```promql
# Current CPU
resman_user_cpu_usage_percent

# Current Memory
resman_user_memory_usage_bytes

# Current Processes
resman_user_process_count
```
- **Visualization**: Table
- **Columns**: username, CPU%, Memory (MB), Processes

### Limits Status Panel
```promql
resman_user_cpu_limit_active
```
- **Visualization**: Stat
- **Color mode**: Value
- **Thresholds**: 0=green, 1=red

---

## Useful Combinations

### CPU Efficiency (CPU per Process)
```promql
# CPU usage divided by process count
resman_user_cpu_usage_percent
/ on(uid, username) group_left() resman_user_process_count
```

### Memory per Process
```promql
# Average memory per process
resman_user_memory_usage_bytes
/ on(uid, username) group_left() resman_user_process_count
```

### Users with High CPU and Memory
```promql
# Both CPU > 50% AND Memory > 1GB
(resman_user_cpu_usage_percent > 50)
and
(resman_user_memory_usage_bytes > 1073741824)
```

### Resource Score (CPU + Normalized Memory)
```promql
# Combined score: CPU% + (Memory/1GB * 10)
resman_user_cpu_usage_percent
+ (resman_user_memory_usage_bytes / 1024 / 1024 / 1024 * 10)
```

---

## Recording Rules (Optional)

For better query performance, consider adding recording rules:

```yaml
groups:
- name: resman_recording
  interval: 30s
  rules:
  - record: job:resman_user_cpu_usage:avg1h
    expr: avg_over_time(resman_user_cpu_usage_percent[1h])

  - record: job:resman_user_memory:avg1h
    expr: avg_over_time(resman_user_memory_usage_bytes[1h])

  - record: job:resman_limits:activation_rate
    expr: rate(resman_cpu_limits_activated_total[5m])
```

---

## See Also

- [Prometheus Documentation](https://prometheus.io/docs/prometheus/latest/querying/basics/)
- [Grafana Documentation](https://grafana.com/docs/)
- [ResMan Man Page](resman.8)
- [Alerting Rules](alerting-rules.yml)

## Certified Block IOPS

```promql
# Keep device, direction and bound separate. Do not sum layered devices.
resman_io_eligible_block_operations_per_second_bound

# 1 means a valid interval may include unresolved origins, not a source failure.
resman_io_block_iops_attribution_uncertain

# Requested policy, latest decision source integrity, and incomplete users.
resman_io_block_iops_source_required
resman_io_block_iops_source_available
resman_io_block_iops_unavailable_users

# Evidence age and its runtime-cadence budget (polling or active PSI fallback).
time() - resman_io_block_iops_decision_timestamp_seconds
resman_control_decision_max_age_seconds
```

Activation uses the certified minimum; release uses the maximum. A missing maximum
is unavailable, not zero. Bounds remain distinct from exact historical IOPS series.
Source availability certifies only the last decision sample. Always inspect its age;
observation refreshes do not renew it. Alerts require an enabled IOPS policy and
separate source failure, incomplete coverage and stale evidence. Attribution
uncertainty alone does not alert. Blackout deliberately suspends decision sampling. The decision-suspension end timestamp
suppresses these alerts without renewing historical evidence.

## CPU Activation Diagnostics

```promql
# Eligible host percentage used by the decision engine (100 = all online cores).
resman_cpu_eligible_users_host_cpu_percent

# Authoritative request and complete CPU-plan readback, independently of RAM/I/O.
resman_control_cpu_activation_requested
resman_control_cpu_activation_applied

# Freshness of these decision-owned fields.
time() - resman_control_decision_timestamp_seconds
```

The historical `resman_cpu_eligible_users_cpu_usage_percent` remains a sum of
per-core percentages: 100 is one busy core, or 25% on a four-core host. The new
host percentage is absent when the core count is unknown. Do not compare the raw
sum with a host threshold. `ResManCPULimitsNotActivating` uses the actual native
CPU request and verified completion, so configured thresholds, duration and load
attribution are decided once by the engine. Observation-only mode is excluded.
A resource-triggered activation can legitimately request a CPU plan too. A RAM or
I/O failure alone does not imply a CPU-plan failure. Blackout suspends decisions;
stale decision evidence cannot trigger this activation alert.

```promql
# Published blackout end; zero means the last attempt was not suspended.
resman_control_decision_suspended_until_timestamp_seconds > time()
```

After blackout ends, alerts allow one normal decision freshness budget for the
next scheduled fallback tick. This avoids false alarms across adjacent blackout
windows with long PSI fallback intervals. An old suspension cannot silence a
stalled loop indefinitely.

## Control stage timing

Per-host p95 by executed stage and outcome (seconds):

```promql
histogram_quantile(0.95,
  sum by (le, hostname, stage, outcome) (
    rate(resman_control_stage_duration_seconds_bucket[5m])
  )
)
```

Mean time per executed stage (seconds):

```promql
sum by (hostname, stage, outcome) (rate(resman_control_stage_duration_seconds_sum[5m]))
/
sum by (hostname, stage, outcome) (rate(resman_control_stage_duration_seconds_count[5m]))
```

Labels come from a fixed stage/outcome inventory. Skipped work is absent rather
than zero duration. A cancelled in-flight stage is measured; a stage skipped after
cancellation is not. `record_history` covers terminal history and optional database
delivery after protective work, even for failed or suspended cycles. Hook dispatch
measures enqueueing, not asynchronous script/webhook execution. Do not add stage
quantiles to estimate total-cycle p95; use the total-cycle histogram directly.


## System kernel pressure

Pressure gauges are sampled on the decision cycle, independently of event-driven
mode. Values are already percentages; do not multiply by 100. The fixed windows
are 10, 60 and 300 seconds. CPU system `full` is undefined and omitted; an absent
optional full line or an unavailable source is not a measured zero.

```promql
resman_psi_pressure_percent{scope="system", type="memory", stall="some", window_seconds="10"}
```

Compare source availability and the age of the sampling attempt. A failed attempt
updates its timestamp but removes its percentage series; observation refreshes do
not renew either. Deliberate blackout leaves the prior decision snapshot aging.

```promql
resman_psi_pressure_available{scope="system", stall="some"}
```

```promql
time() - resman_psi_pressure_sample_timestamp_seconds{scope="system"}
```

```promql
resman_psi_pressure_source_status{scope="system", reason!="none"} == 1
```

An opt-in memory wake event increments
`resman_psi_events_total{type="memory",scope="system"}` and runs the normal control
cycle. Neither the event nor these gauges introduces a new RAM enforcement signal.
