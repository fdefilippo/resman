# ResMan Architecture

## Control Flow

ResMan uses a single control cycle that runs every `POLLING_INTERVAL` seconds:

```
1. collectSystemMetrics()
   ├─ Scan /proc for CPU, RAM, process counts
   ├─ Read cgroup stats (memory.events, io.stat)
   └─ Compute all-user and independent CPU/RAM/I/O eligibility aggregates

2. evaluateDecision()
   ├─ cpuExceeded  = CPUEligibleCPUUsage >= CPUThreshold
   ├─ ramExceeded  = RAM% of RAM-eligible users >= RAMThreshold
   ├─ ioExceeded   = IO% of I/O-eligible users >= IOThreshold
   │
   ├─ attribute host load from eligible CPU share when load average is high
   ├─ ACTIVATE if:  cpuExceeded OR ramExceeded OR ioExceeded,
   │                unless external CPU is the measured majority
   ├─ DEACTIVATE if: cpuBelow AND ramBelow AND ioBelow
   └─ MAINTAIN otherwise

3. executeDecision()
   ├─ ACTIVATE_LIMITS   → activateLimits()
   └─ DEACTIVATE_LIMITS → deactivateLimits()
```

## Observational boundaries

Decision samples read system CPU, I/O and memory pressure and freeze bounded process
identity/activity observations from the same completed process scan. Pressure gauges
remain independent of event-driven wake mode, and host-only refreshes cannot renew
their timestamp or advance decision/process activity baselines. A missing mandatory
process source fails the authoritative sample; an unavailable optional PSI source is
reported without changing resource policy.

Memory pressure can opt into the existing owned PSI watcher and wake the ordinary
control cycle. It does not add an activation/release dimension. See
[PRESSURE.md](PRESSURE.md) and [PROCESS-ACTIVITY.md](PROCESS-ACTIVITY.md).

SQLite stores terminal decisions separately from raw observation cadence, plus
sampled process summaries. Retention atomically compacts expired raw observations
into UTC-hour sufficient statistics; MCP exposes those trends separately from raw
history. [Rollups](METRICS-ROLLUPS.md) retain known/unknown counts without filling
gaps. Optional [HTTP hook retries](LIMIT-HOOKS.md) stay inside the bounded owned job
deadline and never change the outcome of applied enforcement.

## Node report

The included `resman-report` service shows the state and the history of one host in a
browser. It runs outside the daemon, in two other processes:

- `resman-report.service` serves HTTPS as a user without privileges;
- `resman-report-auth@.service` checks one account, as root, and ends: the password through
  PAM, the groups through the name service.

Both read the daemon through the Unix socket `/run/resman-report/daemon.sock`, which answers
only UID 0 and the user `resman`. The daemon opens it only while
`REPORT_ALLOWED_GROUPS` names a group. The socket has no operation that changes
configuration, limits or history. A failure of the report or of its socket does not affect
enforcement, and a request never starts a decision sample. See the
[operator guide](NODE-REPORT.md) and the [design](NODE-REPORT-DESIGN.md).

## Relationship with systemd-oomd

ResMan complements rather than replaces
[`systemd-oomd`](https://www.freedesktop.org/software/systemd/man/systemd-oomd.service.html).
`systemd-oomd` protects the host during severe memory or swap pressure by selecting
and terminating an eligible cgroup. ResMan continuously governs and accounts for
per-user CPU, memory, and block-I/O allocation during normal operation.

| Concern | systemd-oomd | ResMan |
|---|---|---|
| Primary goal | Protect the host during severe memory pressure | Govern and account for per-user resource allocation |
| Resources | Memory and swap | CPU, memory, and block I/O |
| Typical action | Select and terminate an eligible cgroup | Assign weights, throttle, or enforce cgroup limits |
| Policy scope | Configured systemd units and descendants | Eligible user slices with verified authority |
| Observability | Monitored cgroups, pressure, and kill events | Decisions, authority, applied state, kernel read-back, and history |

The two services can run together: ResMan governs ordinary contention while
`systemd-oomd` remains an emergency memory-pressure response. ResMan does not select
processes or cgroups to kill, although a configured `MemoryMax` can still cause the
kernel to invoke the cgroup OOM killer.

## Controller Behavior

| Aspect | CPU | RAM | IO |
|--------|-----|-----|-----|
| **Enable flag** | Always on | `RAM_LIMIT_ENABLED` | `IO_LIMIT_ENABLED` |
| **Activation** | `CPUWeight` on systemd user slices | `MemoryMax` + `MemoryHigh` on systemd user slices | systemd per-device I/O maxima |
| **Throttling** | Reduces CPU share proportionally | Kernel reclaim + throttle | Kernel IO throttle |
| **Hard limit** | Quota in `cpu.max` | `memory.max` (OOM killer) | `io.max` (bandwidth/IOPS cap) |
| **Soft limit** | — | `memory.high` (throttle, no kill) | — |
| **User filters** | `USER_INCLUDE_LIST` / `USER_EXCLUDE_LIST` | `RAM_USER_INCLUDE_LIST` / `RAM_USER_EXCLUDE_LIST` | `IO_USER_INCLUDE_LIST` / `IO_USER_EXCLUDE_LIST` |
| **Threshold duration** | `CPU_THRESHOLD_DURATION` (anti-spike) | Immediate | Immediate |

## User Filtering

Each controller has independent user filter lists:

```
CPU:  USER_INCLUDE_LIST      / USER_EXCLUDE_LIST      → IsUserWhitelisted()
RAM:  RAM_USER_INCLUDE_LIST  / RAM_USER_EXCLUDE_LIST  → IsUserWhitelistedForRAM()
IO:   IO_USER_INCLUDE_LIST   / IO_USER_EXCLUDE_LIST   → IsUserWhitelistedForIO()
```

The empty-list contract is resource-specific: an empty CPU include list selects
nobody (fail-safe), while empty RAM and I/O include lists select everybody. An empty
exclude list selects nobody for every resource. Eligibility is evaluated independently;
CPU eligibility never gates RAM or I/O eligibility.

With `IGNORE_SYSTEM_LOAD=false`, high load average suppresses activation only when
CPU-eligible users contribute less than half of measured host CPU activity. Host CPU
is converted from normalized 0-100 percentage to aggregate per-core percentage before
comparison with the process sum. A missing host sample delays activation without
asserting an unmeasured external cause.

## Prometheus Metrics

All per-user metrics use 2 labels: `uid`, `username`.

```prometheus
# Gauges (current state)
resman_user_cpu_usage_percent{uid, username}
resman_user_memory_usage_bytes{uid, username}
resman_user_process_count{uid, username}
resman_user_cpu_limit_active{uid, username}          # 0 or 1

# Counters (cumulative)
resman_user_memory_high_breaches_total{uid, username}
resman_user_io_read_bytes_total{uid, username}
resman_user_io_write_bytes_total{uid, username}
resman_user_io_read_ops_total{uid, username}
resman_user_io_write_ops_total{uid, username}
```

The `*_bytes_total` series report block-device traffic. The Prometheus
`*_ops_total` series expose `/proc/PID/io` `syscr`/`syscw`: read/write-family
syscall counts, not the block-device IOPS used for decisions. When an IOPS
dimension is configured, the decision engine uses the qualified kernel source's
per-device lower and upper block-operation bounds, preserving process selection
even for shared writeback. Slice `io.stat` totals cannot replace that attribution.
See [BLOCK-IOPS-SOURCE-DESIGN.md](BLOCK-IOPS-SOURCE-DESIGN.md).

To show only limited users in dashboards, filter by `resman_user_cpu_limit_active{uid, username} == 1`.

CPU Points observations use one synchronized decision interval for parent and slice
CPU deltas and resource coverage. See [CPU Points observability](CPU-POINTS-OBSERVABILITY.md)
for the CPU Points contract and operator measurement procedure in schema 10.

## Cgroup Hierarchy

Current metrics schema: 12.

On systemd hosts the authoritative topology is flat:

```text
user.slice                 finite parent pool
  user-0.slice             dedicated root entitlement
  user-1000.slice          mapped guarantee
  user-1001.slice          best effort, including excluded users
```

All runnable siblings can borrow unused capacity. Processes retain their original
session/service membership. CPU covers descendants of each user slice, including
rootless containers; a UID split across unrelated units has partial coverage.
RAM and I/O use independent authority checks and are refused when ownership is
incomplete. Without an authoritative systemd adapter ResMan reports
`observation_only` and applies no limits. Measurements use a 60-second window and
effective parent delivery.

## Placement transitions and memory charges

The CPU Points map is a separate strict text contract. Its first physical line is
`[resman-cpu-points-map-v1]`; subsequent assignments are exact
`username=points` records. The entire username is passed to NSS without escaping or
normalization, so dotted identities such as `john.smith` are direct keys. The package
installs `/etc/resman/cpu-points.map` as a root-owned regular mode-`0600` file below
the private configuration directory with a traversal ACL for the report user. Unsafe files or ancestors reject the
complete composite configuration epoch.

Active class changes reconcile weights in place without moving processes or changing
the accounting identity. Reserve, root and best effort default to 100 each,
leaving 700 named points. Root receives CPU_ROOT_POINTS=100 without a leaf CPUQuota;
the reserve protects system.slice, not an unbounded root login shell.

Native memory accounting includes existing slice charges; incomplete authority refuses
RAM and I/O without abandoning CPU scheduling. No resource transition changes process
membership or the accounting identity.

With the normal `memory.high < memory.max` composition and no swap or reclaimable
pages, a process can remain alive but make negligible progress at high indefinitely.
The observable signature is a plateau below max with rising high events and zero max,
OOM, OOM-kill and OOM-group-kill events. This is expected high throttling, not proof
that the max boundary failed. Raising or disabling high, providing reclaimable
capacity or swap, or releasing RAM enforcement are the operator remedies. An explicit
`memory.high = memory.max` control is a separate max/OOM experiment.

## Error Handling

| Context | Behavior |
|---------|----------|
| Cgroup creation failure | `Error` level, propagated, stops processing for that user |
| Limit application failure | `Warn` level, not propagated, best-effort |
| Limit removal failure | `Warn` level, not propagated, best-effort |
