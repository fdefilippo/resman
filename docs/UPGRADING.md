# Upgrading from ResMan 1.25.x through 1.50.0 to ResMan 1.51.0

Current metrics schema: 12. Schemas 7 through 11 migrate through transactional, versioned steps.

This guide applies when moving from any ResMan release from 1.25.x through 1.50.0 to
ResMan 1.51.0. This guide covers the post-1.25.1 audit remediation, the CPU Points
cutover and systemd-native enforcement, and intentionally breaks
incorrect or ambiguous contracts. The CPU Points cutover itself moved installations
from releases through 1.30.8 to ResMan 1.31.1; version 1.32.0 suspended migration
on systemd hosts. Version 1.34.0 restores enforcement through systemd itself.
Except for the explicit schema-7-through-12 migrations below, it does not migrate older
database schemas, accept removed configuration keys, preserve old MCP shapes, or alias
renamed metrics.

ResMan 1.38.0 validates the systemd-native
interfaces used by enabled resource policies. CPU enforcement requires `cpu.max`;
enabled RAM enforcement requires `memory.high` and `memory.max`; enabled strong I/O
enforcement requires the `io` controller and `io.max`. If one is unavailable, startup
fails permanently with the enabled feature, controller, and interface named instead
of running with an enforcement policy that the host cannot apply. On systemd 239 the
startup probe first asks systemd to materialize the I/O controller with its neutral
weight before it verifies `io.max`, then proves a non-default weight against either
the direct or scaled BFQ kernel representation. A real user slice may still lack
`io.max` until its first I/O property is applied; after complete workload-authority
verification, ResMan permits that one absent interface to be materialized by the
transactional systemd write. On systemd 239 the immediate parent may also omit `io`
from `cgroup.controllers` until that write enables the controller through the slice
hierarchy; ResMan therefore requires root support before the write and acknowledges
the limit only after exact kernel readback from the target slice.
These checks do not enable the new weighted-I/O policy or change configured strong I/O limits.

The weighted-I/O capability probe uses `/usr/bin/sleep`, supplied by the declared
`coreutils` dependency. A failure to start that executable is reported as a probe
failure with its path, separately from a missing controller or cgroup interface. The
startup capability probe starts no process: it writes runtime values to `user.slice`
and restores them before readiness.

Read this document before installing the new package. Complete the required actions
while ResMan is stopped; otherwise the service can correctly refuse startup before the
operator-authored configuration has been recovered.

## Sign-in page of the report (1.51.0)

The sign-in page has the address of the project, a contact address and the licence. No
configuration edit is required, and the metrics schema stays the same. The upgrade restarts a
running report, which ends its sessions.

## Waiting notice in the report (1.50.0)

When an answer takes longer than 0.3 seconds, the report covers the page with a notice, on the
sign-in page too. After a CSV download the browser gets a cookie with a random value, by which the
page learns that the file has arrived.

No configuration edit is required, and the metrics schema stays the same. The upgrade restarts a
running report, which ends its sessions. See [the guide](NODE-REPORT.md#first-sign-in).

## Causes of degraded cycles in the report (1.49.0)

The report shows why a control cycle was degraded or failed. The CSV file of the Decisions page
has a new column, `failure_cause`, after `failure_kind`: adapt programs that read the columns by
position. The MCP history has a field of the same name. Cycles recorded before the upgrade do not
have a cause.

No configuration edit is required, and the metrics schema stays the same. The upgrade restarts a
running report, which ends its sessions. See [the guide](NODE-REPORT.md#what-degraded-means).

## Users of the report (1.48.0)

The table "Now" on the Users page of the report can be sorted by every column. No configuration
edit is required. The upgrade restarts a running report, which ends its sessions.

## Decisions of the report (1.47.4)

The Decisions page of the report has one row for each change of state, no longer one for each
control cycle. Its CSV file has the same rows, with two new columns: `first_finished_at` comes
first and `cycles` third. Adapt programs that read the columns by position or expect a row for
every cycle. The metrics database and the MCP history still have every cycle.

No configuration edit is required. The upgrade restarts a running report, which ends its
sessions. See [the guide](NODE-REPORT.md#when-the-decisions-changed).

## Report access through NSS groups (1.47.3)

**Check who is in the allowed groups before you upgrade a host with the report enabled.**
Until 1.47.2 the report also ran the account rules of PAM. On hosts whose SSSD has no rule
that admits the service `resman-report`, they refused every user after the right password,
with `stage=pam_account` in the journal. Now PAM verifies only the password, and
membership in a group of `REPORT_ALLOWED_GROUPS`, as NSS lists it, decides alone.

What changes for people who are in an allowed group:

- Rules of SSSD, FreeIPA (HBAC) or `pam_access` no longer keep them out of the report. If you
  used such a rule to restrict the report, use the groups instead.
- An expired local account (`chage -E`) or an expired password no longer prevents a sign-in or
  ends a session. Remove the account from the group.
- On Enterprise Linux with `pam_faillock`, a successful sign-in to the report no longer clears
  the count of failures.

No configuration edit is required. Entries for `resman-report` and `resman-report-recheck` in
`sssd.conf` or in FreeIPA are no longer needed. The upgrade removes
`/etc/pam.d/resman-report-recheck`; a changed copy stays as `.rpmsave` or `.dpkg-bak`. A
changed `/etc/pam.d/resman-report` stays as it is, and its `account` lines have no effect.
The upgrade restarts a running report, which ends its sessions. See
[the guide](NODE-REPORT.md#who-may-sign-in).

## Report sign-in test (1.47.2)

Upgrading from 1.47.1 requires no configuration changes. The new offline test
runs from the source tree with `make test-functional-node-report-auth`.
Report access still required PAM authentication, PAM account approval and
membership in an allowed group. Version 1.47.3 changes that.

## Report certificate repair (1.47.1)

On EL8, OpenSSL 1.1.1k could add the host CA profile to a generated report
certificate. The resulting duplicate basic constraints (OID `2.5.29.19`)
prevented `resman-report` from starting.

The upgrade repairs affected certificates in `/etc/resman/report/tls` when
both files still match the package's `.managed` record. It keeps the private
key. Check the new certificate fingerprint before updating any pinned copy.
To repeat the check after upgrading, run `sudo /usr/lib/resman/setup-report-tls`.
If you use the report, run `sudo systemctl restart resman-report` to load the
replacement. The report remains disabled by default. For an imported or
custom certificate with duplicate extensions, request a corrected certificate
from its issuer.

## Bounded PSI wakeups (1.47.0)

On busy hosts running 1.46.0, events arriving during each process scan could
keep the daemon scanning continuously. With an active PSI watcher, the first
wake after idle still starts a fresh decision immediately. Further wakes share
one pending decision, eligible `PSI_MIN_INTERVAL` seconds after the previous
PSI cycle finishes. The default is 30 seconds. Expect fewer decision samples
and potentially slower detection of subsequent workload changes. Check
`resman_control_cycle_triggers_total` alongside `resman_psi_events_total`.

The watcher also terminates the trigger line so kernels that reserve the last
byte of a procfs write receive the complete `PSI_WINDOW_US` value. On hosts
using the `/proc/pressure` fallback, verify monitor activation after the upgrade.

No configuration edit or database reset is required. Polling installations
keep their existing cadence. To tune the pause after upgrading, set a positive
whole number of seconds and reload. Remove the new key before downgrading to
an older daemon. See [pressure monitoring](PRESSURE.md) for timer behavior.

## Cycle diagnostics and queued PSI events (1.46.0)

The default `INFO` level now reports transitions and a summary on the first
completed cycle at or after each five-minute window. Logging every PSI cycle
at INFO shortened the time covered by rotated logs on busy hosts. To retain
the full `Control cycle completed` records for log consumers such as
`scripts/analyze-control-cycles.sh`, set `LOG_LEVEL=DEBUG` dynamically and
accept the DEBUG prefix. The detailed fields are unchanged. Restore INFO after
diagnosis. WARN also hides the summaries, limit transitions and recovery messages.

Repeated identical process activity restore and metrics write warnings report
the first failure, changes, five-minute reminders and recovery. Each reminder
counts repetitions suppressed since the preceding report. Retries and error
metrics continue independently. A partial write indicates whether raw metrics
committed. Cycle summaries describe protective work. Separate warnings track database health.

With PSI enabled, events already waiting when the loop handles a wake share one
fresh sample. The first event identifies the trigger in history and cycle metrics.
Each consumed event still contributes to `resman_psi_events_total`. In 1.46.0, events arriving
during sampling could wake the next cycle immediately. Version 1.47.0 bounds
these repeated wakeups. No threshold, fallback timer, database schema
or retention setting changes.

## One package and a private report key (1.45.0)

Install only the new `resman` RPM or DEB. It replaces the former `resman-report`
package. The daemon still runs as root. The web service runs as the local system
user `resman`. Reserve that account for the service and resolve any name conflict
before upgrading. The package now requires PAM, OpenSSL and ACL support even on
hosts where the report stays off.

Keep your configuration and local PAM rules when prompted. Setup copies an existing
root-owned `server.crt` and `server.key` from `/etc/resman-report/tls` into
`/etc/resman/report/tls` when the new pair is absent. The old default paths in
a preserved configuration resolve to the new locations. Update certificate renewal
jobs and check the new files before removing the old copies. The old user and group
remain for any files owned by them. For custom paths outside these defaults, grant
`resman` traversal of each parent and read access to both files yourself.
Check the journal for a TLS setup warning if a file is missing, linked or unsafe.

On the first migration APT stops the previous service before unpacking the new
package. The installer starts the report only if enabled at boot. Start a previously
manual instance again with `systemctl start resman-report`. RPM preserves the
running and enabled states separately. Check `systemctl status resman resman-report`
after upgrading. If you later purge the residual `resman-report` package on Debian,
its old removal script disables the unit. Run `systemctl enable resman-report` again
if needed. New installations leave the report off.

## Enforcement corrections (1.44.1)

No configuration or database migration is needed. Review the CPU, RAM and I/O
include lists before upgrading. During an active limiting episode, a newly
eligible workload can now receive its limit even if that resource had no
eligible users at activation. A failed removal is retried on subsequent cycles.
Blackout releases recovered limits before any CPU plan can be programmed.

An unavailable host memory total blocks automatic threshold-based release
when RAM control is enabled. A policy reload discards incompatible threshold
history, so a new activation may take a full duration window. After a rejected
scan, byte rates use the interval of the process counters. Prometheus receives
the accumulated observed growth for continuing users at the next publication.

Through 1.44.0 an observation refresh could overwrite both Prometheus
`resman_io_eligible_users_{read,write}_bytes_per_second` gauges with zero.
In 1.44.1 refreshes retain the last decision rates. The series are omitted
while a baseline is missing or process I/O coverage is incomplete. This
distinguishes unknown activity from a measured zero. Dashboards should
display missing data as unavailable and use the decision timestamp for age.

## Updated Go libraries (1.44.0)

ResMan now builds with newer libraries for systemd, D-Bus, SQLite, MCP, Prometheus and
JSON Web Tokens. SQLite is version 3.55.0; the database schema does not change. When an
MCP resource cannot be read, for example because a user has no metrics, the JSON-RPC error
code is now `-32603` instead of `0`. The message is unchanged. No action is needed.

## Limit release timing (1.44.0)

Through 1.43.1 a second CPU limiting episode could reuse the previous
episode's stability window. A brief I/O burst during an activation delay
could also leave that window intact. ResMan now requires fresh stability
in each episode and checks release pressure throughout active enforcement.
Limits can therefore remain active longer. No configuration change is needed.

## Prometheus per-user I/O counters (1.44.0)

Through 1.43.1 a missing or incomplete process read could inflate the next
increment and hide concurrent I/O by another process. A new series still
starts with the readable totals. Subsequent increments count only growth
between successful consecutive reads of the same process lifetime.
New and recovered processes establish a baseline while readable peers
continue contributing. Metric names and labels are unchanged.

## NEW: optional web report of one host, disabled by default (1.44.0)

**Visible change.** The web report shows the state and the history of one
host in a browser. `/etc/resman/resman.conf` accepts five new keys: `REPORT_ALLOWED_GROUPS`,
`REPORT_BIND_HOST`, `REPORT_BIND_PORT`, `REPORT_TLS_CERT_FILE` and `REPORT_TLS_KEY_FILE`.
Nothing changes until `REPORT_ALLOWED_GROUPS` names a group. It is empty by default, and
ResMan then opens no socket for the report.

The Overview chart selects up to three users by mean CPU use over known samples
across the entire period. The table still lists the first 1,000 users by CPU sum.
A user with a high average over few samples can appear only in the chart.

**Cause.** Reading the history of a single host needed Prometheus, Grafana or an MCP client.

**Action.** None, if you do not want the report. Otherwise follow the
[operator guide](NODE-REPORT.md) or `man resman-report`.
An older release refuses the new keys, so remove them before a downgrade.

## Corrected process accounting after main thread exit (1.44.0)

**Visible change.** When a process's main thread exits, the remaining threads
still contribute CPU, memory and I/O to decisions. ResMan can report the
executable identity as unavailable. Missing memory or I/O can delay release
when the corresponding decision input is enabled.

**Cause.** Linux can remove access to the leader's executable and address
space before the process has finished. Earlier scans dropped the whole PID.

**Action.** No configuration change is required. Check the process activity
memory source and the decision reason when investigating incomplete coverage.
Earlier samples are unchanged.

**Incomplete memory observations.** Development builds after 1.43.1 could
publish a partial process sum. A numeric zero would look like measured idle
memory, and retaining the last value would hide a gap. ResMan now writes SQL
`NULL` for missing user memory and omits the affected Prometheus series until
the next complete sample. The SQLite schema stays at version 12.

MCP clients should accept JSON `null` for missing user memory, for memory
statistics in a period without complete samples, and for the current average
and peak when any user has incomplete data. Complete observations keep their
numeric representation. No migration or reset is needed.

## ADDED: operational diagnostics (1.43.0)

`resman --check --config FILE` now validates a required regular source with startup
configuration semantics and shared policy loaders, without daemon initialization.
See [PREFLIGHT.md](PREFLIGHT.md) for verified/invalid/unverified findings and exit
codes. Unverified operational capabilities do not imply successful enforcement.
Existing startup behavior for a missing configuration file remains unchanged.

The MCP HTTPS listener adds public aggregate `/readyz` and bearer-protected
`/readyz/details`; `/health` preserves its liveness payload and uses DEBUG logging.
Readiness includes supported degraded operation and intentional observation/blackout,
but rejects startup, shutdown, unavailable core decisions and stale evidence.

Shipped IOPS assets show certified per-device bounds and missing coverage without
inventing an exact value or a zero maximum. Source alerts require the enabled policy
and fresh decision evidence; stale evidence has its own alert. Intentional blackout
suppresses these alerts; expiry allows the normal freshness budget for the next
scheduled tick. An expired suspension cannot mask a stalled loop indefinitely.
Attribution uncertainty alone is not an alarm.

`ResManCPULimitsNotActivating` now diagnoses an authoritative native CPU-plan request
that lacks complete verified application. It no longer compares the all-user CPU
sum against a fixed threshold. Additive decision metrics distinguish request and
application, export eligible host CPU percentage, and carry decision timestamps and
an age budget derived from three effective fallback control intervals. Observation
refreshes never renew these values; historical per-core percentage gauges retain
their existing meaning. Reload the shipped alert rules and import the updated
operations dashboard when adopting these diagnostics. These diagnostics add no public
configuration keys. Terminal history below adds schema 11.

## ADDED: durable decisions and stage timing (1.43.0)

The optional metrics database adds `control_history` in schema 11. Migration from
schema 10 creates an empty history table and preserves existing observations;
older supported schemas pass through their existing versioned migrations first.
No decisions are fabricated for historical observation rows. Schema 11 is refused
by older releases: stop ResMan and preserve the database outside the live path
before downgrading, then use a separate compatible store with the older daemon.

`get_control_history` retains its existing entry fields and adds terminal outcome,
restart-safe session/cycle identity, first failed stage, classified failure kind,
sample availability, coverage and separate requested intent/applied action. It merges
recent memory with durable history once per identity. Persistence is optional;
responses explicitly report disabled or unavailable storage, pending entries and
retry-window loss. See [METRICS-DATABASE.md](METRICS-DATABASE.md#terminal-control-history)
for retention, delivery and crash boundaries.

`resman_control_stage_duration_seconds{stage,outcome}` measures executed stages,
including errors, cancellation and blackout checks. Skipped stages are absent.
The terminal `record_history` stage also measures persistence after the protective
pipeline, including failed or suspended attempts. Import the operations dashboard
for per-stage p95/mean duration; no PID, UID or raw-error labels are introduced.

## ADDED: pressure, sampled process activity and longer trends (1.43.0)

System CPU, I/O and memory PSI averages are now sampled with each authoritative
decision, independently of `PSI_EVENT_DRIVEN`. Host-only observation refreshes do
not renew pressure timestamps. Missing sources are explicit, and system CPU `full`
is omitted because the kernel defines it as undefined. Import the updated dashboard
and use availability together with sample age. No policy threshold changes. See
[PRESSURE.md](PRESSURE.md).

`PSI_MEMORY_EVENT_DRIVEN=false` preserves the existing CPU/I/O wake sources. Opting
in also requires `PSI_EVENT_DRIVEN=true`; `PSI_MEMORY_STALL_THRESHOLD` defaults to
50000 microseconds and must be positive and no larger than `PSI_WINDOW_US`.
These settings reload dynamically. A missing requested source degrades readiness;
the remaining monitors and polling fallback remain available. Memory PSI wakes the
normal cycle, without adding a RAM activation dimension or selecting OOM victims.

Schema 11 migrates transactionally to schema 12, adding `process_activity` and
`metric_rollups` without reconstructing old process lifetimes or filling sample gaps.
Older supported schemas first pass through their existing migrations. Older releases
refuse this newer schema: preserve the store outside its live path before downgrading
and use a separate compatible database with the older daemon.

`get_process_activity` queries bounded actual boot/PID/kernel-start identities from
completed decision scans and, when enabled, retained summaries. Runtime is distinct
from covered CPU/RAM intervals; gaps, missing samples and restart are not continuous
activity. It works without persistence and reports storage status. A failed mandatory
process identity/stat read now fails the authoritative sample instead of producing a
complete user with fabricated zero usage. Expected process exits remain tolerated.
Collection shares verified stat data across CPU/start/RSS reads while keeping memory
fresh and preserving independent decision/observation baselines. A bounded pool of
`min(4, GOMAXPROCS)` workers brackets UID/executable/PSS/I/O with exact start-tick
checks and joins before publication. `runtime_available` distinguishes an unreadable
or invalid uptime/lifetime from measured zero; positive lifetime filters require it.

Expired raw observation rows now compact into UTC-hour sufficient statistics before
deletion in the same transaction. `METRICS_DB_ROLLUP_RETENTION_DAYS=365` is dynamic;
the effective retention is the maximum of raw retention and this configured value,
so longer existing raw windows remain valid. Startup and periodic cleanup use it.
`get_metrics_rollups` returns compacted data only, with known/unknown sample counts
and sample-weighted averages. Raw-history tools retain their existing meaning;
Prometheus retention is independent. See [METRICS-ROLLUPS.md](METRICS-ROLLUPS.md).

`get_user_summary` adds `cpu_limit_active_sample_percent`, the frequency of active
CPU limits among retained raw samples. The previous `cpu_limit_active_time_percent`
remains a deprecated alias with exactly the same value; neither represents a
duration-weighted percentage of elapsed time.

## ADDED: bounded selective HTTP hook retries (1.43.0)

`LIMIT_HOOK_HTTP_MAX_ATTEMPTS=1` preserves one-shot delivery; values 2 through 5
enable selective transient HTTP retries within the original job deadline. The
setting reloads dynamically and is captured at job admission. Scripts remain
single-attempt. Each notification now has an additive `event_id` and HTTP attempts
share its `Idempotency-Key`; receivers must deduplicate side effects when needed.
Admission remains bounded and volatile, so neither retries nor idempotency keys
guarantee delivery or exactly-once effects.

`resman_limit_hook_attempts_total{hook_type,outcome}` counts attempts separately
from terminal jobs; a later success does not hide earlier failed attempts. Existing
redirect behavior is preserved. See [LIMIT-HOOKS.md](LIMIT-HOOKS.md) for retryable
statuses, cancellation, transport accounting and receiver requirements.

## CHANGED: HTTP deadlines and credential comparison (1.43.0)

Prometheus HTTP/HTTPS listeners now enforce 10-second header, 30-second request,
30-second response and 60-second idle deadlines. Scrapes that exceed the response
budget must be investigated rather than relying on an indefinitely open response.
MCP retains its existing header/request deadlines, adds a 60-second idle deadline
and keeps `WriteTimeout=0` for streaming responses. Idle deadlines do not terminate
an active response. Bearer and Basic credentials use constant-time comparisons of
fixed-length SHA-256 digests; authentication roles and JWT validation are unchanged.

## CHANGED: certified IOPS source and per-device bounds (1.42.0)

**Visible change.** Enabled `IO_READ_IOPS` or `IO_WRITE_IOPS` requires the qualified
kernel source before readiness. Activation uses certainly selected operations;
release uses complete possibly selected maxima. The previous collector never
produced those IOPS and could indefinitely retain CPU/RAM episodes. Kernel-source
failure now stops decisions and attempts safe restoration of owned properties.

**Cause.** Slice totals cannot exactly apply `PROCESS_EXCLUDE_LIST` to shared
writeback. Nor can syscall counts represent block operations. The approved
conservative interval contract preserves selection without fabricating precision.

**Action.** Check the exact builds and capabilities in
[BLOCK-IOPS-SOURCE-DESIGN.md](BLOCK-IOPS-SOURCE-DESIGN.md) before enabling IOPS.
Unsupported builds fail explicitly; CPU/RAM and bandwidth-only policies do not
require BPF. Keep the packaged `CAP_BPF`/`CAP_PERFMON` capabilities. A new kernel
build needs qualification, not an automatic version-family match. No configuration
key is removed and no bandwidth migration is applied automatically.

Migrate exact aggregate IOPS dashboards/alerts to
`resman_io_eligible_block_operations_per_second_bound{device,direction,bound}`.
Use `minimum` for activation and `maximum` for release, with
`resman_io_block_iops_unavailable_users` and
`resman_io_block_iops_attribution_uncertain`. A missing upper series is unknown.
Never sum layered devices. Historical exact series are absent unless exact idle
is measured; this is required to avoid silently presenting a bound as an exact
number. There is no metrics database schema migration.

## FIXED: every control cycle decides on a fresh process scan

**Visible change.** Each control cycle now scans user processes itself. With a
`POLLING_INTERVAL` below `METRICS_CACHE_TTL`, or with PSI-triggered cycles, new or
stopped workloads are seen by the next cycle instead of up to `METRICS_CACHE_TTL`
later. On a 4-CPU guest with `POLLING_INTERVAL=5`, CPU-bound users started at the same
moment were measured and limited after 10 s instead of 40 s, and the eligible CPU value
no longer repeats across consecutive cycles.

**Cause.** Through 1.41.3 the decision process sample was cached for
`METRICS_CACHE_TTL` (default 15 s), although `METRICS_CACHE_TTL` is documented as an
observation setting and the host CPU sample of the same cycle was always fresh.

**Action.** None with the default `POLLING_INTERVAL=30`. Hosts with a short polling
interval or PSI-driven cycles scan `/proc` once per cycle; watch **Control cycle
duration** after the upgrade.

## FIXED: user slices without a delegated cpu controller are not counted as errors

**Visible change.** Outside a limits episode,
`resman_errors_total{component="enforcement_observation"}` no longer grows by one per
user slice per cycle. On a guest with ten user slices it had reached 143 in about 85
cycles of a healthy run.

**Cause.** Outside an episode systemd may stop delegating the `cpu` controller below
`user.slice`. The slices then expose no `cpu.weight`, and their accounting read failed;
for slices outside the CPU Points plan that failure was logged only at Debug but still
counted as an error.

**Action.** None. Alerts or panels on that counter now reflect genuine read failures.
Per-slice delivered cores remain absent outside an episode on such hosts.

## FIXED: limit hooks run again when a user is newly limited

**Visible change.** `LIMIT_HOOK_SCRIPT` and `LIMIT_HOOK_URL` are delivered again when a
user is newly limited: at the start of a limits episode, or when the user's slice joins
an episode already running. Each user is notified once per episode, at the end of the
control cycle that confirmed the CPU Points plan. `resman_limit_hook_executions_total`
has series again.

**Cause.** Retiring the non-systemd PID relocation backend in 1.36.6 removed the only call
that dispatched hook deliveries, so from 1.36.6 through 1.41.2 no hook ever ran.

**Action.** Review the hook script or webhook receiver before upgrading: it receives
deliveries again with the documented payload. Hosts with `LIMIT_HOOK_ENABLED=false`
are unaffected.

## FIXED: memory.high breaches are exported, dead cgroup gauges are removed

**Visible change.** `resman_user_memory_high_breaches_total{uid,username}` exists again
for every authoritative user slice in `systemd_native`, accumulated from the slice's
`memory.events` over decision intervals. `resman_cgroup_memory_usage_bytes`,
`resman_cgroup_cpu_quota_microseconds` and `resman_cgroup_cpu_period_microseconds` are
removed.

**Cause.** Since 1.36.6 none of these four series was ever written: the breaches counter
was fed a value that was never assigned, and the three cgroup gauges described per-user
cgroups that systemd-native enforcement no longer creates.

**Action.** Use `rate(resman_user_memory_high_breaches_total[...])` for memory.high
pressure. Replace `resman_cgroup_memory_usage_bytes` with
`resman_user_ram_cgroup_memory_current_bytes`; user slices carry a CPU Points weight,
not a per-user quota, so the quota and period gauges have no replacement. The shipped
dashboard already uses the live series.

## CHANGED: control cycle durations are resolved up to 600 s

**Visible change.** `resman_control_cycle_duration_seconds` adds buckets at 20, 30, 60,
120, 300 and 600 s, so its quantiles can show a cycle approaching `POLLING_INTERVAL` or
`PSI_FALLBACK_INTERVAL`.

**Cause.** The client default buckets ended at 10 s, below the default 30 s polling
interval, so `histogram_quantile` could never report a slower cycle.

**Action.** None for queries that use `histogram_quantile` or `_sum`/`_count`. Recording
rules or alerts that select specific `le` values must be reviewed.

## FIXED: a failed CPU Points reload counts as one error

**Visible change.** A configuration reload whose CPU Points reconciliation fails adds one
to `resman_errors_total{component="cpu_points_reconciliation"}` instead of two.

**Cause.** The reload path recorded a failure that the reconciliation had already
recorded.

**Action.** None. Alerts on that counter may fire less often after a failed reload.

## FIXED: releasing CPU limits reloads systemd once

**Visible change.** The control cycle that releases CPU limits now restores every
owned user slice and `user.slice` with a single systemd manager reload instead of one
reload per slice. On a 4-CPU guest with 45 user slices, the release cycle dropped
from 14.1 s to 3.6 s. The release of owned properties before observation-only mode
uses the same batch. It now continues past a unit that cannot be restored and reports
every failure, where it previously stopped at the first one. Leased user slices that
disappear together, for example when many users log out at once, are also cleaned
with a single reload, both while the daemon runs and at startup.

**Cause.** Through 1.41.1 each slice paid `RevertUnitFiles`, a complete systemd
`Reload` and several durable journal writes on its own. On a production host with 47
user slices the release cycle took 19 s, about three quarters of it in reloads. The
cleanup of departed slices had the same per-slice reload.

**Action.** None. Each slice keeps its own compare-before-restore transaction and
readback, and a slice that fails keeps its lease for the next cycle or startup
recovery. During the release and the cleanup of departed slices, systemd now logs
one `Reloading` line instead of one per slice.

## CHANGED: the CPU Points plan is fully verified once per POLLING_INTERVAL

**Visible change.** While CPU limits are active, the complete verification of the
CPU Points plan, which rereads every owned lease, the user-slice topology and every
user slice, runs at most once per `POLLING_INTERVAL` instead of in every control
cycle. Cycles in between reuse the confirmed plan. With weighted I/O disabled, the
I/O stage no longer rereads the owned slices that the CPU stage already verified in
the same cycle. On a 4-CPU guest with 45 user slices and PSI-triggered cycles, a
cycle with limits active dropped from about 1.4 s to about 0.55 s.

**Cause.** PSI events trigger a control cycle about once per second on a busy host,
and through 1.41.0 every cycle repeated the complete verification: on a production
host with 47 user slices, cycles with limits active took 1.19 s on average, so ResMan
was inside a cycle most of the time and kept PID 1 answering hundreds of property
reads per second.

**Action.** None. External changes to the properties ResMan owns, and a user slice
that appears while limits are active, are now handled within one `POLLING_INTERVAL`
(30 s by default) instead of at the next cycle. Activation, release, configuration
changes and any incomplete or degraded plan still run the complete verification
immediately. Lower `POLLING_INTERVAL` if a shorter bound is needed.

## CHANGED: ResMan alone rotates its log file

**Visible change.** ResMan is now the only rotator of `LOG_FILE`
(`/var/log/resman.log` by default). At `LOG_MAX_SIZE` the file becomes
`resman.log.1`, older copies are compressed as `resman.log.2.gz` through
`resman.log.<n>.gz`, and copies above `n` are removed. A new restart-required key,
`LOG_MAX_BACKUPS` (default 7, 1-100), sets `n`; with the default 10 MiB size the
log and its copies stay within about 80 MiB before compression. The packaged
logrotate rule no longer touches `LOG_FILE`. With `USE_SYSLOG=true` the packaged
rsyslog rule now writes `/var/log/resman-syslog.log`, and the logrotate rule
rotates only that file, by rename and an rsyslog `HUP` instead of `copytruncate`.

**Cause.** Through 1.41.0 two rotators owned the same file. The logger renamed it to
`resman.log.1` at `LOG_MAX_SIZE`, overwriting the previous `.1`, while the daily
logrotate rule copied and truncated it into `resman.log-<date>`. Each mechanism
moved records the other did not know about: on a production host the hours between
a size rotation and the nightly logrotate run were missing from `resman.log` and
`resman.log.1`, a day that crossed `LOG_MAX_SIZE` twice lost the older part for
good, and `copytruncate` can drop records written between its copy and its
truncation. The rsyslog rule wrote the same path, so it could not get a rotator of
its own.

**Action.** Set `LOG_MAX_BACKUPS` if 7 copies of `LOG_MAX_SIZE` do not fit the
retention you need. Copies that logrotate left as `resman.log-<date>` or
`resman.log-<date>.gz` are no longer managed: archive or delete them when you no
longer need them. If you use `USE_SYSLOG=true`, read ResMan records in
`/var/log/resman-syslog.log` (or in the journal). A locally modified
`/etc/rsyslog.d/resman.conf` is kept and the new version is installed as
`.rpmnew` (dpkg asks); move its output path to `/var/log/resman-syslog.log` by
hand. A locally modified `/etc/logrotate.d/resman` is replaced on RPM hosts and
saved as `.rpmsave`; carry over any local option without pointing the rule back
at `LOG_FILE`.

Rotation now syncs the old active log before closing it, the new active file,
and the containing directory after backup renames, removals and creation. Directory
sync is attempted after partial failures too. Sync failures use the checked logging
error, bounded health and direct-stderr fallback paths. This makes a successful
rotation durable on filesystems honoring fsync; it does not sync each ordinary log
record or promise recovery of records written after the last sync. Initial file or
syslog construction failures already report an explicit error on stderr before
falling back there.

## CHANGED: cycle_id is a per-run sequence

**Visible change.** The `cycle_id` field of the control-cycle log records is now a
sequence that starts at 1 when the daemon starts and increases by one for every
control cycle. It no longer carries the cycle's start time in Unix seconds.

**Cause.** Through 1.41.0 the identifier was the start second, so a ticker cycle and
a PSI-triggered cycle started in the same second shared it: one day of logs on a
production host contained 406 duplicated values, and the field could not correlate
the records of one cycle.

**Action.** Correlate records by `cycle_id` within one daemon run, and use the
record timestamp for time. A query that converted `cycle_id` to a time must read the
timestamp instead. The value restarts at 1 after every restart of `resman`.

## CHANGED: CPU thresholds are percentages of the host

**Visible change.** `CPU_THRESHOLD` and `CPU_RELEASE_THRESHOLD` are now compared with
the CPU of CPU-eligible users divided by the online CPU count, so they mean what their
1-100 range and the example configuration say: a share of the whole host. On a 16-CPU
host the default `CPU_THRESHOLD=75` now activates when eligible users keep 12 CPUs
busy, and `CPU_RELEASE_THRESHOLD=40` releases below 6.4 CPUs. The release cool-down
compares each limited user's CPU EMA with the same share of the host. Decision
reasons print the compared value as `CPU <n>% of host`, and the control-cycle
completion record adds `cpu_eligible_users_host_cpu_percent` next to the unchanged
`cpu_eligible_users_cpu_usage`, which stays an aggregate per-core percentage in the
log, MCP and the `resman_cpu_eligible_users_cpu_usage_percent` metric. A single-CPU
host behaves as before.

**Cause.** Through 1.40.0 the thresholds were compared with the raw per-core sum, in
which 100 is one busy CPU. On a host with N CPUs the effective activation point was
`CPU_THRESHOLD / N` of the host: 0.75 of one CPU on 16 CPUs, about 4.7% of the host.
Release required every eligible user together to fall below 0.4 of one CPU, which a
busy multi-user host practically never reaches, so limits stayed active for hours
while the host was 20-30% busy, and status, metrics and alerts reported every eligible
user as limited. Keeping the per-core unit was rejected: it would have needed a
validation range of 1 to 100 × N that changes with the host, and the documented 1-100
meaning would have stayed false. No compatibility key is offered, because preserving
the old comparison would preserve the defect.

**Action.** Review `CPU_THRESHOLD` and `CPU_RELEASE_THRESHOLD` on multi-CPU hosts.
Values tuned for the old unit activate much later now: to keep an old effective point,
divide the old value by the online CPU count (`nproc`), with a minimum of 1. The
defaults are intended as host percentages and need no change. Log or dashboard queries
that compared `cpu_eligible_users_cpu_usage` with a threshold should use
`cpu_eligible_users_host_cpu_percent`, or divide by `total_cores`. Alert rules shipped
with ResMan do not use either value.

## CHANGED: the systemd adapter talks to PID 1 directly at boot

**Visible change.** The adapter now reaches systemd over PID 1's private socket
`/run/systemd/private` instead of the system bus. The packaged unit already starts
before `sysinit.target` and before `vcs.service`, so on a cold boot ResMan now
establishes systemd-native enforcement before ordinary services start, instead of
failing to connect. Enforcement no longer depends on dbus-daemon or on polkit, and a
restart of the system bus no longer drops the adapter's connection. The startup
capability probe no longer creates transient units: it writes runtime values to
`user.slice` itself and restores them before readiness, because systemd orders every
child of `user.slice` after `systemd-user-sessions.service`, which would make a probe
slice wait for ResMan itself at boot.

**Cause.** `dbus.socket` is ordered after `sysinit.target`, and ResMan before it, so
the system bus never existed when the adapter opened. Through 1.39.2 the early start
therefore established nothing: the adapter failed with `bus_unavailable` and the
host observed for its whole uptime. PID 1 serves the same `org.freedesktop.systemd1`
objects on its private socket from the first instant of boot, which is also what
`systemctl` uses when run as root.

**Action.** None for an ordinary host. On an EL8 node running a realtime service
such as Veritas Cluster Server, read the next section before upgrading.

## NEW: realtime admission protection with REALTIME_PROTECTED_UNITS

**Visible change.** A new restart-required key, `REALTIME_PROTECTED_UNITS` (default
`vcs.service`), names services that request realtime scheduling themselves. On a
kernel with `CONFIG_RT_GROUP_SCHED=y` and a limited `kernel.sched_rt_runtime_us`,
while such a unit, or any service whose `CPUSchedulingPolicy` is `fifo` or `rr`, is
loaded and the root cgroup does not already delegate `cpu`, ResMan no longer enables
the cpu controller. Under `systemd_native` it refuses to start with status 78 and
`failure_class=realtime_admission_protected`, naming the unit. Under `auto` it
observes with the reason `realtime_admission_protected`. A host without a protected
unit is unaffected.

**Cause.** Enabling the cgroup v2 cpu controller at the root gives `system.slice`
and every other child a task group with zero realtime runtime, and cgroup v2 has no
knob to raise it. Veritas Cluster Server's `had` then fails its own
`sched_setscheduler(SCHED_FIFO)` with `EPERM` (engine log `V-16-1-16002`) and runs
without realtime priority. ResMan's CPU limits keep the controller enabled at the
root while they are applied, so a `vcs.service` start or restart in that window,
including `hastart`, which restarts the unit, would bring `had` back without
realtime priority, without anyone deciding so. An idle boot does not cause it: the
startup probe restores `user.slice` before readiness, and on the EL8 cold boots
systemd withdraws the controller again before `vcs.service` starts. The EL9 and
EL10 distribution kernels lack realtime group scheduling, so there nothing can be
revoked and nothing is protected.

**Action.** Decide per host before upgrading.

- To keep `had` realtime (the default), leave the key as shipped. Set
  `ENFORCEMENT_MODE=auto` to keep metrics, Prometheus and MCP running while the host
  observes; under `systemd_native` the unit stays failed with status 78.
- To accept that `had` runs without realtime priority, which is already the case
  when another component such as Microsoft Defender enables the cpu controller
  before `vcs.service`, set an empty value and restart:

```bash
printf 'REALTIME_PROTECTED_UNITS=\n' >> /etc/resman/resman.conf
```

Check what a VCS node does today before choosing:

```bash
grep -h 'V-16-1-16002' /var/VRTSvcs/log/engine_A.log* | tail -n 3
ps -eLo pid,tid,cls,rtprio,comm | awk '$5 == "had" || $5 == "hashadow"'
```

`cls` `FF` with a realtime priority means `had` is realtime and the default
protects it; `TS` together with `V-16-1-16002` entries means it has already lost
realtime scheduling.

## CHANGED: an unset SYSTEM_UID_MAX no longer hides high UIDs

**Visible change.** When `SYSTEM_UID_MAX` is absent from the configuration and the
environment, ResMan 1.40.0 monitors every UID from `SYSTEM_UID_MIN` to `4294967294`,
the largest valid UID. Through 1.39.2 the default was the host's
`/proc/sys/kernel/pid_max`, with `60000` when that file could not be read. An
explicit `SYSTEM_UID_MAX` keeps exactly its previous meaning.

**Cause.** PIDs and UIDs are unrelated identifier spaces, so the old default
was an arbitrary, host-dependent cut: 32768 on one host, 4194304 on another.
Directory accounts routinely sit above it, because sssd ID mapping, Active
Directory and FreeIPA allocate UIDs in the millions. Their processes were never
scanned. On a saturated 32-core Enterprise Linux 8 host whose heavy consumers had
UIDs between 23 and 123 million, ResMan measured 0.55 cores of user load and
never requested enforcement. Nothing reported that those users were invisible.

**What changes on upgrade.** On a host with UIDs above the old bound, the users
that were previously invisible now:

- appear in per-user Prometheus series, the metrics database and MCP, so series
  cardinality and database rows grow with them;
- count towards host-load attribution, so a load that was attributed to "other
  factors" can now be attributed to users;
- become eligible for RAM and I/O limiting when those include lists are empty,
  because an empty RAM or I/O include list selects every non-excluded user;
- become eligible for CPU limiting only if `USER_INCLUDE_LIST` matches them, because
  an empty CPU include list still selects nobody.

A host whose UIDs all lie below its `pid_max` sees no difference.

**Why this is not kept compatible.** Preserving the old default would preserve
incorrect semantics: a UID bound derived from the PID space that silently hides
real workloads. Three alternatives were rejected. A warning that keeps the bound
would leave enforcement blind. A fixed bound such as 60000 would hide the same
directory accounts on every host instead of on some. A new key to opt into the
correct behaviour would add a knob whose only purpose is to keep a defect.

**Action.** Before upgrading, list the UIDs currently running above the old
bound:

```bash
ps -eo uid= | sort -un | awk -v max="$(cat /proc/sys/kernel/pid_max)" '$1 > max'
```

Empty output means nothing changes on this host at the moment of the check.

To keep the previous population instead, record the current bound before
upgrading and set it explicitly:

```bash
printf 'SYSTEM_UID_MAX=%s\n' "$(cat /proc/sys/kernel/pid_max)" >> /etc/resman/resman.conf
```

`SYSTEM_UID_MAX` is dynamic, so after the upgrade a later change applies on the
next configuration reload without a restart.

## FIXED: an adapter failure no longer leaves enforcement silently off

**Visible change.** With `ENFORCEMENT_MODE` set to `systemd_native` (the default) or
`auto`, a failure to open the systemd adapter at startup now stops the daemon. A
missing mandatory capability keeps its previous outcome: status 78 under
`systemd_native`, a published `mandatory_capability_unavailable` observation under
`auto`. Every other failure, such as the connection to systemd, a timeout, an
authorization refusal or an unreadable lease journal, exits with status 1. The
packaged unit retries it after 10 seconds, at most three times per minute, and then
leaves the unit failed. The journal names the cause with `failure_class`.

**Cause.** Through 1.39.2 such a failure was logged once as a warning, and the daemon
kept running in `observation_only` for its whole lifetime under the pre-adapter
reason `systemd_owns_host_workloads`, which names the opposite of the truth.
`ENFORCEMENT_MODE` is restart-required, so nothing ever retried. A host whose daemon
started before the system bus was available could therefore run for days without
enforcement while every cycle reported `enforcement_block_reason=none`. This also
contradicted the documented `auto` behaviour, which already promised that an
unavailable bus or a timeout refuses to start.

**Action.** None is required. After upgrading, a host that shows
`enforcement_mode=observation_only` with reason `systemd_owns_host_workloads` while
`ENFORCEMENT_MODE` declares enforcement no longer exists: the daemon either enforces
or is failed with its cause in the journal. Inspect a failed unit with:

```bash
systemctl status resman
journalctl -u resman -b | grep 'Failed to initialize systemd-native enforcement'
```

A host that should never enforce declares `ENFORCEMENT_MODE=observation_only`, which
never opens the adapter.

The supported rootful Podman container is unaffected in behaviour: it shares the
host PID namespace but cannot see the systemd runtime, so it never opens the
adapter and keeps observing. Its published reason changes from
`systemd_owns_host_workloads` to `systemd_runtime_unreachable`, which states why. A
dashboard or alert that matched the old reason value on a container should match
the new one.

## FIXED: a host that cannot delegate the cpu controller can run again

**Compatibility regression, with the default unchanged.** From version 1.35.1 the
startup capability probe is mandatory and fail-closed: a host that cannot provide
`cpu.max` exits with status 78, and `RestartPreventExitStatus=78` keeps the unit
failed. No configuration could reduce the scope, so such a host lost not only
enforcement but also metrics history, Prometheus and MCP. Releases through 1.34.x
ran there with the private migrated-PID model, which needed no delegated cpu
controller. The behaviour changed without a decision and without a release note;
this is that note.

**The condition.** On a kernel built with `CONFIG_RT_GROUP_SCHED=y`, the cgroup v2
cpu controller cannot distribute realtime bandwidth, so the kernel refuses `+cpu`
in the root `cgroup.subtree_control` with `EINVAL` while any realtime task lives
outside the root cgroup. No descendant can then expose `cpu.max`. The Enterprise
Linux 8 distribution kernel enables that option; the EL9 and EL10 distribution
kernels measured by the early-boot qualification (5.14 and 6.12) do not. A cluster
agent such as Veritas Cluster Server keeps SCHED_FIFO threads inside
`system.slice`, which is enough.
Confirm it on an affected host with:

```bash
grep CONFIG_RT_GROUP_SCHED "/boot/config-$(uname -r)"
ps -eLo tid,cls,rtprio,cgroup --no-headers | awk '$2 == "FF" || $2 == "RR"'
cat /sys/fs/cgroup/cgroup.subtree_control
```

A realtime thread whose cgroup is not the root, with `cpu` absent from the root
delegation set, is the condition. A kernel thread reports the root cgroup and is
never the cause.

**The remedy.** `ENFORCEMENT_MODE` declares what such a host does. It is
restart-required and defaults to `systemd_native`, so no installed host changes
behaviour on upgrade.

| Value | Behaviour |
| --- | --- |
| `systemd_native` | Unchanged: an unavailable mandatory capability is a permanent startup error with status 78. |
| `observation_only` | This host never enforces. No capability probe runs, no transient unit is created and no limit is applied. Properties owned by an earlier enforcing run are released first. |
| `auto` | Enforce when possible; observe when the kernel structurally refuses. An unavailable bus, a timeout or a probe that could not run still refuses to start. |

On an affected host, set one of the two observing values and restart:

```bash
printf 'ENFORCEMENT_MODE=auto\n' >> /etc/resman/resman.conf
systemctl restart resman
systemctl show resman -p ActiveState -p Result
```

The daemon then starts, publishes `enforcement_mode=observation_only` with the
bounded reason `mandatory_capability_unavailable`, names the feature, controller
and interface it could not obtain, and keeps metrics history, Prometheus and MCP
available. Requested-but-not-applied limits stay visible for every resource, so an
operator still sees what the policy wanted. A declared observation is published as
`operator_requested_observation` instead, because a choice must never read as a
defect.

**What this does not do.** It does not enforce where the kernel cannot, does not
change the containment decision on a host whose workloads systemd owns, and does
not promote a host to enforcement without a restart. A host that later gains the
capability begins enforcing only when it is restarted.

**Downgrading instead.** Returning to a release before 1.35.1 also restores
startup on an affected host, but the metrics database is not downgraded: move
`/var/lib/resman/metrics.db` aside first, because the current schema is unreadable
by those releases and history is lost either way.

## NEW: weighted block-I/O policy, disabled by default

**Visible change.** `IO_WEIGHT_DEVICES` enables continuously active relative weights
for authoritative `user-UID.slice` siblings on an explicit list of whole block
devices. The default is empty, so an unchanged installation creates no new weight.
`IO_ROOT_WEIGHT` and `IO_DEFAULT_WEIGHT` default to 100. Per-user values come from the
new root-owned mode-0600 `/etc/resman/io-weights.map` file. Existing operator-authored
files are preserved by RPM, Debian, container, and local installation paths.

**Cause.** Weighted I/O is a new, explicitly enabled policy whose live functional
proof can depend on devices and scheduler state that appear after ResMan reaches
system readiness. It therefore uses the narrowly defined asynchronously mandatory
capability lifecycle instead of weakening the existing startup requirements.

**Action.** Leave `IO_WEIGHT_DEVICES` empty to retain the previous behavior. Before
enabling it, install and validate the weight map, select only modeled direct devices,
and arrange BFQ or operator-owned `io.cost.qos` independently. Then monitor the
weighted-I/O lifecycle and reason metrics described below.

**Capability behavior.** Valid configuration no longer makes the whole daemon wait for
a late device or boot-time scheduler selection. ResMan publishes `READY=1`, continues
CPU, RAM, and hard-I/O work, then classifies and probes weighted I/O asynchronously.
Classification and transient probe retries are capped at 30 seconds and are independent
of PSI. `refused_observation` keeps rechecking facts that can settle during boot;
`refused_intervention` stops the configuration generation because an operator must
resolve a post-materialization mismatch, unsafe cleanup, or ownership conflict.
ResMan never changes a device scheduler or enables `io.cost.qos`/`io.cost.model`.

**Semantics.** Weights are relative and work-conserving, not throughput guarantees.
Every unmapped or excluded slice gets its own default weight, so many active default
slices dilute a mapped slice. A mapped 1000 competing with 99 default slices at 100 has
about a 9.17 percent nominal share. Rootless descendants participate inside their user
slice. An authority split is applied only to the known slice and is reported as partial,
never as a UID-wide guarantee.

ResMan acquires `IODeviceWeight` on every participating sibling, including
`user-0.slice` and excluded users, because root and excluded users receive the
configured root/default weights. A pre-existing operator value is therefore an
ownership conflict and is preserved rather than overwritten.

**Composition and recovery.** `IO_WEIGHT_DEVICES` does not alter `IO_DEVICE_FILTER`.
Weights and hard `io.max` caps have separate leases and release independently. Emptying
the selector, blackout, shutdown, a definitive device loss, or removal of a slice
compare-before-restores only owned weights. A recovered weight lease is also cleaned
safely when the new configuration leaves the feature disabled. Only
`evidence_unavailable` receives one successful-control-cadence grace; observation
refusals release immediately.
Reducing a live weighted-device selector clears and replaces the owned
`IODeviceWeight` tuple array within one ordered systemd D-Bus method call; this is
required because a non-empty systemd assignment is additive. Independent hard-I/O
properties on devices removed from the weighted selector remain unchanged.
On systemd 252, clearing the D-Bus array does not itself remove the live cgroup keyed
weight. ResMan now records the exact removed tuple before mutation and completes the
owned reset with the kernel-defined `MAJ:MIN default` token after D-Bus readback.
Identity or value divergence stops cleanup, preserves the lease, and reports an
intervention-required conflict; no user slice is stopped or recreated.

**Persistence and clients.** SQLite schema 7 is migrated atomically through schemas 8
and 9 to schema 10. Old rows receive the historically truthful `disabled` and
`not_measured` weighted-I/O state and qualification provenance `none`; all existing
columns and rows are preserved. Schemas 6 and older remain incompatible. Prometheus
and latest-only MCP add typed weighted-I/O state without
compatibility aliases. See [weighted block-I/O policy](IO-WEIGHTS.md) before enabling
the feature.

`functionally_accepted` means the owned live probe reached the systemd property and
the active kernel file. It does not mean that a controlled contention experiment has
qualified the delivered effect; that separate state is `effect_qualified`. Between
`READY=1` and functional acceptance, sessions deliberately run without ResMan-owned
device weights while CPU, RAM, and hard-I/O policy continue normally.

When independently accepted retained packaged-daemon evidence matches the exact
observed representative and mechanism, Prometheus, SQLite, MCP, and logs may also
publish its bounded provenance. The first accepted coordinate is BFQ on the exact
Oracle Linux 9.8, systemd Manager `252-67.0.1.el9_8.2`, RHCK
`5.14.0-687.46.1.el9_8.x86_64` representative, with provenance
`resman-nq6.40.5-ol9-rhck-20260915`; io.cost remains unqualified. Qualification is
diagnostic only: runtime authorization remains the observed capability classification
plus the owned live probe, and a host without matching retained evidence remains usable
as `functionally_accepted` with provenance `none`.

Development schema-9 databases created by pre-release 1.38.0 packages are migrated
atomically to schema 10. The migration rebuilds only `system_metrics`, preserves every
row, retained row ID, and the maximum historical AUTOINCREMENT sequence, recreates the
timestamp index, and widens the bounded qualification-provenance CHECK.

Schema 10 is not readable by older ResMan releases. Before downgrading, archive the
schema-10 database outside ResMan and start the older release with a new database; do
not point an older daemon at the schema-10 history.

## CHANGED: systemd process authority is sampled once per decision

**Visible change.** CPU, RAM, and I/O authority for one decision sample now derives
from one process inventory. ResMan no longer repeats process-membership inspection
after applying RAM or I/O properties. Live unit, topology, lease, D-Bus property, and
effective-kernel confirmation still run before acknowledgement.

**Cause.** A second `/proc` pass only moved the membership race to the instant after
that pass while multiplying work on process-dense hosts. The control contract is
sampled and convergent: the inventory spans one traversal and is frozen afterward,
not an atomic kernel snapshot. It is bound to the sample epoch, and each observation is
bound to an exact UID and systemd unit identity. Unrelated session churn does not
invalidate an unchanged target, while an old inventory still cannot authorize a new,
missing, or recreated target.

**Action.** Size the convergence window deliberately. Polling normally reclassifies a
late process within `POLLING_INTERVAL` plus cycle processing. With an active PSI
watcher, reclassification follows the next eligible PSI wake or occurs by
`PSI_FALLBACK_INTERVAL` plus cycle processing. Failed reconciliation can take longer.
A new descendant inherits existing `memory.high`, `memory.max`, `memory.swap.max`, and
`io.max` values until then; any resulting OOM or OOM kill is irreversible. Reduce the
relevant interval if that risk is unacceptable. A process that appears and disappears
entirely between samples may remain unobserved.

If the persistence-phase D-Bus discovery fails before the process capture starts,
reconciliation reports that failure without restoring already-applied resources. A
`/proc` capture failure remains an authority refusal and restores the affected owned
RAM/I/O properties.

## BREAKING: the packaged service runs in a bounded systemd sandbox

**Visible change.** The packaged `resman.service` still runs as root, but it now has
an explicit capability bounding set, read-only `/usr`, boot directories and `/etc`,
hidden home directories, private temporary directories, restricted namespace creation
and a limited address-family set. Limit hooks inherit the same mount namespace and
capability ceiling. A hook under `/home`, `/root` or `/run/user` is no longer visible;
its `/tmp` and `/var/tmp` are private; and it cannot write below `/etc` outside
`/etc/resman`.

**Cause.** Systemd authorizes unit-property mutation by the root identity through
polkit rather than by a Linux capability. Keeping the root identity while bounding
capabilities and file-system visibility reduces the privilege surface without
weakening systemd-native enforcement. `CAP_SYS_RESOURCE` remains present because PSI
poll-trigger registration requires it; the other retained capabilities each serve
cross-user observation, non-root hook execution, hook process-group termination or
privileged listener ports.

**Action.** Install hook programs under a system path such as `/usr/local/libexec`,
use `/etc/resman` for configuration writes, and do not use host `/tmp` as an exchange
directory. Review service drop-ins and hooks for dependencies on home-directory
visibility, namespace creation, unsupported address families or capabilities outside
the documented set. Do not add `PrivateDevices`, `ProtectControlGroups`, `ProtectProc`
or `ProtectKernelTunables`: each disables a supported observation or I/O path. Do not
add `NoNewPrivileges` or `RestrictSUIDSGID` while using the shipped mail hook example,
because either can neutralize its setgid submission helper. See `docs/LIMIT-HOOKS.md`
and the `SERVICE PRIVILEGE BOUNDARY` section of `resman(8)`.

## BREAKING: non-systemd PID relocation is removed

**Visible change.** `systemd_native` is the only mode that can apply CPU, RAM or
I/O limits. A host without an authoritative systemd adapter reports
`observation_only`; it remains observable but applies no limits. The
`migration_enabled` mode, ResMan-owned cgroup hierarchy, PID relocation,
process-origin tracking and recovery cgroups no longer exist. The metrics schema
is version 7 because the associated history fields were removed.

**Cause.** Moving a process through `cgroup.procs` changes cgroup membership
without preserving the workload manager's ownership semantics. Maintaining a
second backend also duplicated policy, recovery, accounting and verification for
an operating model that the packaged Enterprise Linux service does not support.
There are no deployed legacy relocation installations that require a compatibility
drain, so 1.35 ships no restoration-only path.

**Action.** Run ResMan under systemd and confirm `systemd_native` in
`resman_enforcement_mode`, MCP status and the control-cycle log before expecting
enforcement. On another init system, treat ResMan as observation-only. Remove the
retired `CGROUP_BASE`, `CREATED_CGROUPS_FILE`, `CGROUP_OPERATION_TIMEOUT`, pattern
RAM quota and I/O remediation keys: each is rejected with a replacement remedy.
Stop ResMan and archive or delete the schema-6 metrics database together with its
WAL and SHM sidecars before starting 1.35. No origin or recovery file needs to be
migrated, and 1.35 never reads or writes one.

Control-cycle results now distinguish `requested_policy_intent` from
`applied_enforcement_action`. In `observation_only`, a requested activation or
deactivation is reported with applied action `none` and a bounded
`enforcement_block_reason`; the cycle's `outcome=success` means that the observation
pipeline completed, not that a limit was applied. Prometheus exposes the same tuple
through `resman_enforcement_action_state`, and MCP system and limits status use the
same three fields.

## BREAKING: commas inside regex-list patterns are rejected

**Visible change.** Startup exits with status 78 when any regex-list key contains a
comma inside one pattern, including a bounded quantifier such as `{2,4}`. A hot
reload or MCP editor candidate with the same value is refused atomically while the
previous effective configuration remains in force.

**Cause.** A comma is the list separator for `USER_INCLUDE_LIST`,
`USER_EXCLUDE_LIST`, `PROCESS_EXCLUDE_LIST`, `RAM_USER_INCLUDE_LIST`,
`RAM_USER_EXCLUDE_LIST`, `IO_USER_INCLUDE_LIST` and `IO_USER_EXCLUDE_LIST`.
Earlier releases silently split a bounded quantifier into multiple valid but
unintended regular expressions, so an include or exclusion policy could match
nothing without an error.

**Action.** Before upgrading, inspect all seven keys and remove commas from each
individual pattern. Expand a bounded quantifier into comma-free alternatives; for
example, replace `^svc[0-9]{2,4}$` with
`^(?:svc[0-9]{2}|svc[0-9]{3}|svc[0-9]{4})$`. Do not quote or escape the comma:
ResMan 1.34.1 intentionally introduces no alternate regex-list grammar.

## BREAKING: systemd-native enforcement and flat CPU Points

**Visible change.** ResMan 1.34.0 selects `systemd_native` when the authoritative
systemd adapter is available. PIDs stay in their original session/service units;
CPU enforcement programs a finite `user.slice` parent and weights on its active
`user-UID.slice` children. RAM and I/O act in place only with complete independent
resource authority. Unlike 1.32.0, a previously observational policy can now apply.

**Cause.** Moving processes out of systemd units severed session and service
ownership. A flat hierarchy preserves that ownership but changes CPU scheduling
and the meaning of exclusions; it cannot preserve the former class-priority topology.

**Action.** Review the complete compatibility-break inventory before starting:

| Contract | Change and operator action |
|---|---|
| Enforcement mode | Confirm `systemd_native` through `resman_enforcement_mode`, MCP and the cycle log. `observation_only` is the safe fallback when authority is unavailable; it is not successful enforcement. No PID-relocation backend remains. |
| Flat lending | Surplus is work-conserving among all runnable siblings, without guarantee-first lending. CPU Points are scheduling entitlements implemented as weights, not absolute CPU floors; realized share depends on thread placement. |
| Root sessions | `CPU_ROOT_POINTS=100` is a lendable scheduling entitlement, not a ceiling. ResMan never writes CPUQuota on `user-0.slice`. The reserve protects capacity outside `user.slice`, including `system.slice`, not an unbounded root login shell. |
| Excluded users | `USER_EXCLUDE_LIST` still controls individual CPU eligibility, but excluded active user slices remain inside the parent quota and share aggregate best effort. Excluded no longer means CPU-unbounded. |
| Rootless inheritance | Rootless descendants spend their UID slice entitlement and inherit the parent quota. No container PID is acquired or migrated. Nested runtime ownership refuses RAM and I/O as `runtime_owned_descendant`; CPU can remain applied. |
| Split authority | A UID spanning unrelated parents has partial CPU coverage. RAM and I/O refuse `authority_split` and restore previously owned resource limits; an external conflict remains visible instead of being overwritten. An observed UID without a user slice remains observable with unavailable slice fields. |
| History reset | The current schema version is 7. Stop the daemon and archive/reset prior databases with their WAL/SHM sidecars. No schema migration or aliases are provided. |
| Telemetry replacement | Three-level domain columns/metrics and the lending-state field are removed without aliases. Use flat sibling weights, denominator state, root points, per-resource coverage and measured delivery; update MCP decoders, queries, dashboards and alerts. |
| Measurement | Use synchronized exported intervals, not independently timed file reads or nominal quota. Kernel jitter and bias depend on host and workload; the functional gate's same-run reference tolerances are not operator thresholds. |
| Reload | Native active class changes reconcile weights in place, without PID movement or lost memory charges. Source validation, topology reconfirmation and kernel readback precede acknowledgement. Non-systemd hosts remain observation-only. |
| Durable ownership | Preserve `/var/lib/resman/systemd-property-leases.json` (root:root, 0600, private parent). It is a recovery journal, not metrics history or a cache. Never remove it as part of a database reset. |

Restoring a live slice first resets owned device I/O properties to their recorded
baselines through systemd, with durable intent and readback. Revert and reload alone
can forget the device list while an old kernel limit remains under an active I/O
controller; waiting longer cannot repair that state. Only after the explicit reset
does ResMan recheck ownership and remove its runtime drop-ins. A restart completes
an interrupted baseline-only reset instead of retaining inactive ownership.
ResMan rechecks exact kernel values within the adapter's existing operation
deadline and retains the journal on failure; removal means verified completion,
not merely a successful reload. Cancellation of an in-flight cycle by shutdown is
reported as an informational canceled outcome, not a reconciliation error. Any
independent failure remains an error, and shutdown still verifies restoration.

The default root entitlement assigns 100 of the 1000 nominal budget points to
active administrative sessions. This is a scheduling entitlement, not an absolute
CPU floor or a measured delivery minimum. It is represented as a weight, not physical isolation from affinity restrictions, realtime
tasks or other host workloads. Inactive root capacity is available to other siblings.
The default budget is reserve 100 + root 100 + best effort 100 + at most 700 named
guarantee points. Review existing limits before enabling the upgraded service.

### Rebalance a previously valid 750-point map

With the shipped reserve=100 and best-effort=100, version 1.32.0 allowed up to 800
mapped points. Adding root=100 makes every mapped total **701–800 with the defaults**
invalid, not only a fully allocated old budget. For example, this existing map was
valid in 1.32.0 (750 + 100 <= 900):

```ini
[resman-cpu-points-map-v1]
alice=400
bob=350
```

Assuming those exact NSS accounts exist, the new candidate with default root points
is refused atomically before any systemd mutation. The complete diagnostic is:

```text
CPU Points policy overcommits available pool 900 (1000 - reserve 100): configured guarantees 750 + root 100 + best effort 100 = 950
```

Choose one of these explicit alternatives; ResMan chooses none automatically:

| Operator choice | Mapped total | CPU_RESERVE_POINTS | CPU_ROOT_POINTS | CPU_BEST_EFFORT_POINTS | Pool |
|---|---|---|---|---|---|
| Reduce mapped guarantees (alice=400, bob=300) | 700 | 100 | 100 | 100 | 900 |
| Reduce reserve | 750 | 50 | 100 | 100 | 950 |
| Reduce aggregate best effort | 750 | 100 | 100 | 50 | 900 |
| Reduce root entitlement | 750 | 100 | 50 | 100 | 900 |

Each choice weakens a different protection. Keep root and best effort positive.
An old fully allocated 800-point map is also rejected (800 + 100 + 100 > 900).
The packaged map is empty except for commented examples: new installations start
with no named guarantees. Upgrades preserve both operator files; do not replace an
existing map with that empty default to make validation pass.

### Weight cardinality and configuration lifecycle

Let `M` be the largest configured entitlement among root, aggregate best effort and
all mapped guarantees. The common exact scale is `floor(10000 / M)`; the active
best-effort slice count must not exceed `CPU_BEST_EFFORT_POINTS * floor(10000 / M)`.
The default empty map allows 10000 slices; a 700-point guarantee with best effort 100
allows 1400. Best-effort leaf weights differ by at most one and sum exactly to the
aggregate weight. A larger topology is rejected before mutation with
`best_effort_cardinality`, not weight zero or silent rounding of a
public entitlement.

Reserve, root, best effort and map contents are dynamic and validated as one epoch.
`CPU_POINTS_FILE` is restart-required. The complete lifecycle is in
[CONFIGURATION.md](CONFIGURATION.md); removed-key remedies are listed below under
configuration loading. An environment override wins
over an authored file (`default < file < environment`) and requires process restart
to remove. No new setting enables PID migration on a systemd host.

### No PID-relocation state is migrated

There are no deployed legacy PID-relocation installations to preserve. ResMan 1.35
therefore does not read a created-cgroup list, process-origin file, recovery hierarchy,
or schema-6 relocation lifecycle. Stop any experimental pre-1.35 build before
upgrading and remove its private test hierarchy manually only after confirming it has
no live processes. The 1.35 daemon will neither adopt nor alter it.

## Pre-upgrade checklist

1. Stop ResMan and retain a protected copy of the operator-authored configuration.
2. Compare that configuration with [`CONFIGURATION.md`](CONFIGURATION.md), remove all
   rejected keys, and account for corrected defaults and list semantics.
3. Install the authoritative configuration as a regular mode-`0600` file at
   `/etc/resman/resman.conf` and prepare the packaged regular mode-`0600`
   `/etc/resman/cpu-points.map` below a root-owned `/etc/resman` directory with traversal for the report user.
4. Remove or securely archive every legacy configuration artifact described below.
5. Archive or delete the pre-1.34.0 metrics database. It cannot be opened by the new
   schema.
6. If MCP uses HTTP, provision its certificate and key, update clients to HTTPS and
   MCP revision 2026-07-28, and update the health probe.
7. Update Prometheus queries, alert names, MCP decoders, and limit-hook consumers for
   the removed fields listed below.
8. Verify the cgroup interfaces required by enabled features and, for containers,
   adopt the supported rootful Podman topology.
9. Install the package, inspect `journalctl -u resman`, and start the service. If the
   systemd start limit is reached, repair the reported cause before running
   `systemctl reset-failed resman` and starting it again.

### MCP write credentials are separated

**Visible change.** HTTP deployments with `MCP_ALLOW_WRITE_OPS=true` must configure
a non-empty `MCP_EDITOR_AUTH_TOKEN` distinct from `MCP_AUTH_TOKEN`. The existing
operator token retains enabled control tools. The editor token is restricted to
revision-bound configuration editing and observed-state reads, and cannot activate
or deactivate limits or invoke the user-filter setters.

**Cause.** An independent operator console needs enough authority to edit the two
configuration sources without inheriting every MCP control capability. A positive
allowlist also prevents future tools from becoming reachable through that credential
by default.

**Action.** Generate a separate high-entropy editor token, store both tokens only in
the protected configuration or its authoritative environment source, restart ResMan,
and configure the independent editor client with only `MCP_EDITOR_AUTH_TOKEN`. Do not
reuse the operator token in a browser-facing client. Stdio remains a local operator
transport and does not use bearer authentication.

## Filesystem layout and persisted state

### Configuration moves below `/etc/resman`

**Visible change.** The default configuration moves from `/etc/resman.conf` to
`/etc/resman/resman.conf`. Startup rejects the old file, an RPM-created
`/etc/resman.conf.rpmsave`, `/etc/resman.conf.backup`, `/etc/resman.conf.tmp`, and
every `/etc/resman.conf.backup_*` entry, even when the new file already exists.
Timestamped backups created by 1.25.1 can be mode `0644` and contain
`MCP_AUTH_TOKEN`.

**Cause.** Configuration and its rolling backup are now secret-bearing state below a
root-owned mode-`0700` directory. The startup guard prevents an upgrade from silently
using a package default while leaving the authored configuration or credential copies
orphaned in `/etc`.

**Action.** Stop ResMan. Choose the authoritative contents from `/etc/resman.conf` or
`/etc/resman.conf.rpmsave`, install them as a regular root-owned mode-`0600`
`/etc/resman/resman.conf`, and remove both legacy source files. Move any needed
operator-managed `backup_*` copy into a protected archive outside the legacy path;
securely remove generated or unneeded matching copies, `.backup`, and `.tmp`. A custom
explicit `--config` path is exempt from the default-layout guard.

### Configuration persistence is stricter

**Visible change.** MCP filter writes preserve the source mode and owner, use one
rolling backup, and reject symbolic links, including dangling links. A process that
cannot reproduce the source ownership receives an actionable failure instead of a
more-permissive replacement. Cleanup beside a custom configuration removes only exact
historical names of the form `.backup_YYYYMMDD_HHMMSS` and the exact `.tmp` file;
operator-named prefix matches are retained.

**Cause.** Previous releases produced unbounded, potentially world-readable copies of
the configuration and followed a link while replacing a different inode. Persistence
is now atomic, durable, bounded, and fail-closed.

**Action.** Select the real target with `--config` or replace the link with a regular
file. Ensure the service can preserve the file UID:GID without weakening its mode. If
an error says the persistence coordinator is unusable, stop ResMan, restore
`<config>.backup` (or remove a newly created file when instructed), verify the active
contents, and restart. Do not retry writes in the same process after an unconfirmed
rollback.

### Metrics history moves and requires a reset

**Visible change.** The default database moves from `/etc/resman/metrics.db` to
`/var/lib/resman/metrics.db`. Unversioned, schema-version-2, schema-version-3,
schema-version-4, and other incompatible stores are rejected; the current schema version is 7.
The immediate parent must be a
real, process-owned mode-`0700` directory. The database and pre-existing `-wal` and
`-shm` sidecars must be regular, process-owned mode-`0600` files. Replaceable or
symbolic-link ancestors are rejected. Failure disables historical persistence with an
explicit remedy while resource enforcement remains active.

**Cause.** Persisted fields now distinguish CPU Points configured guarantees, class,
applied weight, common interval identity, delivered parent/slice bandwidth,
throttling, topology resets, PID-namespace coverage, RAM cgroup charges and memory
events in addition to CPU enforcement, RAM/I/O enforcement, and the active-user union. Reinterpreting old rows would
silently corrupt history, and relying on SQLite defaults or the service umask could
expose per-user data.

**Action.** Stop ResMan and archive or delete the old database; it is not migrated.
Create a stable, non-symlink hierarchy with a service-owned mode-`0700` immediate
parent. Set any retained database and sidecars to the service UID and mode `0600`, or
let ResMan create a new store. The `:memory:` database is unchanged.

### Historical runtime-state and log path change

**Visible change.** Created-cgroup state moves from `/var/run/resman-cgroups.txt` to
`/run/resman-cgroups.txt`; the process-origin state follows that base. File logs and
packaged rsyslog/logrotate output are mode `0600`. Existing regular logs lose execute
bits and all permissions for other users; symbolic-link and non-regular log targets
are rejected.

**Cause.** Boot-scoped state now uses the canonical `/run` path, while logs can contain
user names, errors, and previously unredacted endpoint material and are therefore
treated as secret-bearing state.

**Action.** Update tooling that reads the runtime-state path. Log collectors that need
shared access must use an intended group and a group-only mode such as `0640`; access
for other users is no longer supported.

## Systemd-native accounting: schema 7

The current archive format is schema 7. Prior archives, including schema 6,
are rejected and require the established archive-or-delete procedure below.
The domain columns and class-priority lending telemetry are removed. Root points,
flat programmed/observed sibling weights, denominator state, enforcement mode and
independent CPU/RAM/I/O coverage replace them without aliases. The matching
[observation contract](CPU-POINTS-OBSERVABILITY.md) applies to SQLite, MCP and
Prometheus and explains why missing data must not be read as zero.

## Configuration loading and reload

### Corrected outer-quote parsing in 1.42.0

One matching outer pair of single or double quotes is removed. Interior quotes and
quoted whitespace remain literal, subject to field-specific validation. Unmatched
opening quotes are rejected with file, line and key context. The configuration
editor uses the same parser; environment values remain literal and are not unquoted.

Earlier releases stripped any number of either quote character from both ends and
trimmed the resulting whitespace. Keeping that interpretation would silently discard
literal data; accepting an unmatched opening quote as literal would hide malformed
configuration. Review values with repeated, mixed or unmatched surrounding quotes:
use unquoted `SERVER_ROLE=worker` or one pair, `SERVER_ROLE="worker"`, for the old
unquoted result. To preserve literal double quotes, use `SERVER_ROLE='"worker"'`.
No automatic rewrite is performed. Check affected file values before restarting;
a malformed reload is refused while the applied configuration remains active.

Reload now parses the captured configuration bytes before confirming the source
again. Configuration persistence and editor source reads use a non-symlink regular
file descriptor for both content and metadata, rejecting concurrent path replacement
rather than following a substituted link. Parent directories must remain trusted;
these checks do not grant an untrusted writer safe concurrent access to configuration.

### CPU capacity becomes a strict CPU Points policy

**Visible change.** CPU capacity is normalized to 1000 points. The package now
installs and preserves `/etc/resman/cpu-points.map` as a root-owned regular mode-`0600`
configuration file below the private `/etc/resman` directory. The main configuration selects
the nominal reserve, the one aggregate best-effort entitlement, and that map path.
The map starts with `[resman-cpu-points-map-v1]` and contains direct exact
`username=points` records; `john.smith=200` refers to the complete dotted NSS name.
The old keys `MIN_SYSTEM_CORES`, `CPU_QUOTA_NORMAL`, `CPU_QUOTA_LIMITED`,
`CPU_DEFAULT_POINTS`, `BATCH_NIGHT_CPU_QUOTA`, `INTERACTIVE_CPU_QUOTA`,
`PSI_BOOST_WEIGHT`, and `PSI_BOOST_DURATION` are rejected without aliases. One
startup attempt reports every distinct removed key found in the file, in file order,
with its first line number and replacement guidance; remove the complete reported set
before restarting rather than discovering one key per service start.

**Cause.** The previous contract mixed a core reserve, raw quotas, pattern-selected
ceilings, and PSI weight mutation. CPU Points instead programs one finite parent pool
and gives users scheduling entitlements through a flat systemd-owned
hierarchy. Active unmapped and excluded user slices partition one aggregate best-effort
entitlement. Root has a dedicated entitlement. Unused capacity is available to
all runnable siblings; the previous class-priority borrowing contract is removed.

**Action.** Stop ResMan before conversion. For an old reserve of `m` cores on a host
with `N` online CPUs and `m < N`, set
`CPU_RESERVE_POINTS=ceil(1000*m/N)`. This is the only conversion that preserves at
least the previous nominal headroom. For example, two reserved cores on an eight-CPU
host become 250 points. When `m >= N`, no exact CPU Points equivalent exists: leave
`USER_INCLUDE_LIST` empty to disable CPU enforcement, or deliberately select the
minimum representable finite parent pool and accept the changed semantics. With the
100000-microsecond period, the kernel minimum is `ceil(10/N)` points. The public
configuration additionally requires a pool of at least 10 points (reserve at most
990), and root plus best effort must fit even with an empty map. Do not use the
kernel bound alone as a configuration limit.

Choose a positive `CPU_BEST_EFFORT_POINTS`, populate the shipped map, and ensure
`sum(all mapped guarantees) + CPU_ROOT_POINTS + CPU_BEST_EFFORT_POINTS <= 1000 - CPU_RESERVE_POINTS`.
The newly shipped map file is a preserved operator configuration file, so package
upgrades do not overwrite local assignments.
There is no numeric conversion for the old normal quota, global limited quota,
pattern quotas, default-points proposal, or PSI boost weight/duration: remove them and
review the new behavioral contract. A zero reserve does not remove bandwidth control;
it still programs a finite full-capacity `cpu.max`, which may throttle and deliver less
than nominal capacity. The reserve is nominal headroom outside the ResMan parent, not
exclusive physical isolation against arbitrary host workloads.

Systemd-native CPU Points apply to authoritative user slices without moving PIDs.
Rootless descendants inherit the UID envelope. Coverage is partial for a UID split
across unrelated parents. RAM and I/O authority are checked independently.
See [CPU Points observability](CPU-POINTS-OBSERVABILITY.md) for the schema-7 reset,
replacement fields, synchronized measurement procedure and coverage semantics.

Reserve, root, best-effort, and map-content reload as one confirmed epoch. Active
class and guarantee changes reconcile the flat plan in place. Changing the map path
requires a restart. A custom map path must be absolute and clean, name a
root/daemon-owned regular mode-`0600` file, and traverse only trusted non-symlink
ancestors that are not group/other writable except for a root-owned sticky directory.

The following placement restriction applies only to the non-systemd migration backend.
Moving a live process does not transfer existing cgroup v2 memory charges. Dynamic
first ingress therefore constrains post-ingress charges only: process-derived UID
memory stays complete while managed-cgroup RAM coverage is partial. CPU activation
from standalone RAM enforcement, and CPU release across a parent while RAM remains
active, are refused. Release or disable RAM, let reconciliation complete, then retry.
I/O-only placement changes remain safe through the logical `io.stat` ledger. With the
normal `memory.high < memory.max` composition, no swap and no reclaimable pages can
leave a process alive but effectively stalled at high indefinitely: high events rise
while max, OOM, OOM-kill, and OOM-group-kill remain zero. Raise or disable high,
provide reclaimable capacity or swap, or release RAM enforcement. An explicit
high-equals-max control is a separate max/OOM experiment and requested allocation size
alone never promises termination.

### Removed and unknown keys now fail startup

**Visible change.** Unknown file keys fail with file, line, and key. The following
removed keys are explicitly rejected in files and environment overrides:

- `CPU_QUOTA_LIMITED`
- `RAM_QUOTA_LIMITED`
- `METRICS_CACHE_FILE`
- `PROMETHEUS_FILE`
- `PROMETHEUS_JWT_EXPIRY`
- `CONFIG_FILE`
- `PROMETHEUS_HOST`
- `PROMETHEUS_PORT`
- `USER_WHITELIST`

**Cause.** These keys were inert, misleading aliases, or duplicated a contract owned
elsewhere.

**Action.** Remove them. Select the file with `--config`; use
`PROMETHEUS_METRICS_BIND_HOST`, `PROMETHEUS_METRICS_BIND_PORT`, and
`USER_EXCLUDE_LIST` where applicable. JWT lifetime comes from each signed `exp` claim.

### Defaults and eligibility semantics are explicit

**Visible change.** The Prometheus exporter default bind is `127.0.0.1`, not
`0.0.0.0`. An unset `SYSTEM_UID_MAX` applies no upper UID bound; see
[the 1.40.0 change](#changed-an-unset-system_uid_max-no-longer-hides-high-uids).
An empty `USER_INCLUDE_LIST` selects nobody for CPU
limiting; empty RAM and I/O include lists select every non-excluded user. The shipped
example now matches runtime defaults, including empty exclusion lists,
`IGNORE_SYSTEM_LOAD=false`, and empty credential fields.

**Cause.** Earlier shipped references disagreed with runtime, and CPU eligibility was
incorrectly reused for RAM and I/O.

**Action.** Compare authored configuration with `CONFIGURATION.md`. Use
`USER_INCLUDE_LIST=.*` when all non-excluded users must be CPU-eligible. Treat a
deliberate Prometheus `0.0.0.0` bind as remote exposure requiring TLS, authentication,
firewall restrictions, and an explicit configuration entry.

### Reload has one authoritative lifecycle

**Visible change.** A reload that changes a restart-required key returns an error
listing key names without values and preserves the active values. Dynamic changes in
the same file are applied atomically as one epoch. Configuration persistence snapshots
values without holding the live configuration lock across filesystem I/O, so slow
backup or directory sync no longer blocks control-cycle getters. A pure restart-required
outcome now emits one structured `WARN` with `rejected_fields` and `processed=true`;
the previous per-field warning, partial-apply warning, and duplicate error records are
not emitted. A genuine or mixed failure emits one `ERROR` and is never downgraded merely
because it also contains rejected restart-required fields. Identical automatic failures
for the same candidate are retried but logged only once; changed content, a changed cause,
or an intervening successful reload makes the next terminal record visible again.

**Cause.** Previous reloads could publish a new configuration while constructed
components still used old listener, storage, logging, or security settings.

**Action.** Restart after changing cgroup or storage paths, database enablement/path or
write interval, Prometheus or MCP listener/security settings, logging backend, or
`SERVER_ROLE`. Treat the reload rejection as proof that the old values remain active.
`METRICS_DB_RETENTION_DAYS` remains dynamic; `USERNAME_CACHE_TTL` applies at startup
and reload even when the database is disabled. Log-based monitoring should match the
single terminal record and consume `rejected_fields` instead of the former `field` key.
`systemctl reload resman` confirms only that systemd delivered `SIGHUP`; its zero exit
status does not acknowledge the candidate. Check the one-hot
`resman_config_reload_state{state="never|applied|refused|failed"}` series and the
`resman_config_reload_last_attempt_timestamp_seconds` and
`resman_config_reload_last_success_timestamp_seconds` gauges instead. `refused` means
the file on disk is pending while the previous acknowledged epoch remains active.

### Cache TTL validation and retention change

**Visible change.** `METRICS_CACHE_TTL` below one second is rejected. Values above five
minutes retain their full configured lifetime, and active PID/start-time CPU and I/O
baselines are pruned by completed scans rather than a fixed five-minute timer.

**Cause.** A generic cleanup timer previously shortened unrelated cache and sampling
contracts; non-positive TTLs silently disabled reuse.

**Action.** Configure at least one second. No action is required for longer values;
sustained activity may now keep a valid baseline where 1.25.x periodically reset it.

## MCP clients and probes

### MCP is revision-2026-07-28, stateless, and HTTPS-only

**Visible change.** Both HTTP and stdio accept only MCP revision `2026-07-28`.
Pre-2026 revisions, `initialize`/`initialized` legacy lifecycle flows, legacy session
identifiers, and compatibility flags are rejected. HTTP is protocol-stateless,
defaults to `127.0.0.1:1969`, requires TLS, and defaults to TLS 1.3. Missing or invalid
certificate/key material makes the configured MCP service fail startup. `/health`
shares the same HTTPS listener and, when `MCP_TLS_CA_FILE` is set, requires a client
certificate just like `/mcp`.

**Cause.** The server now implements one current protocol boundary without session or
transport compatibility state, and bearer credentials never travel in clear text.

**Action.** Upgrade every client to revision 2026-07-28 and remove initialization and
session handling. Use `https://`, trust the configured CA or server certificate, and
update health probes. Generate local certificates with `generate-tls-certs.sh` or use
`MCP_TRANSPORT=stdio` for local integrations that do not need a network listener.
MCP TLS keys use the same literal default paths as Prometheus but do not inherit
Prometheus overrides. Setting `MCP_TLS_CA_FILE` enables mTLS in addition to the bearer
token.

### Filter-write tools have a synchronous contract

**Visible change.** `set_user_include_list` and `set_user_exclude_list` reject the
removed `reload` argument. Success reports `persisted=true` and `applied=true` only
after the watcher has validated and applied the requested policy. Concurrent MCP write
calls are rejected. A failure can report persisted and applied state separately.

**Cause.** The old flag had no truthful setting, and a fixed sleep acknowledged reload
before the watcher could complete.

**Action.** Remove `reload` from calls and handle the two result fields. On watcher
failure, deadline, or concurrent file replacement, reconcile the persisted file with
the reported runtime state before retrying.

### Status and resource payloads are resource-specific

**Visible change.** The following ambiguous or nonexistent fields are absent:
`total_user_cpu_usage`, `user_cpu_usage`, `active_users_count`, `active_users`,
`limits_active`, and `limits_applied_time`. Clients must use:

- `observed_users_cpu_usage` and `observed_users_count` for observation;
- `actively_limited_users_count` and `actively_limited_users` for the enforcement
  union;
- `cpu_actively_limited_users_count` and `cpu_actively_limited_users` for CPU;
- `cpu_limits_active`, `resource_limits_active`, and `any_limits_active` for state;
- `cpu_limits_applied_time` and `resource_limits_applied_time` for activation epochs.

`resman://users/active` changes from a bare `[{"uid":...}]` array to the typed object
returned by `get_active_users`, including `hostname`, `server_role`, and users with
`uid` and `username`. `get_configuration` and `resman://config` now share the complete
CPU/RAM/I/O policy schema. `resman://users/{uid}/metrics` shares the tool projection;
optional zero numeric values can be omitted under the existing `omitempty` contract.

**Cause.** Metrics, runtime state, and sibling MCP surfaces formerly used duplicated
string maps and incompatible projections.

**Action.** Update typed decoders to the documented shared schemas. Do not interpret a
missing old field as zero or alias it to a new resource-specific field.

### Cgroup information uses typed availability and reasons

**Visible change.** `get_cgroup_info` and `resman://cgroups/{uid}` use underscore names
such as `cpu_max`, `cpu_weight`, and `memory_current`; the resource no longer emits raw
dotted keys. Optional values are omitted when unreadable. Each has a `*_available`
gate, including `cpu_max_available`, `cpu_weight_available`, and
`memory_current_available`, and, when unavailable, a bounded
`*_unavailable_reason`: `not_present`, `permission_denied`, or `read_error`.

**Cause.** Empty strings and absent raw-map keys conflated `max`, missing controllers,
permission failures, and transient reads.

**Action.** Make `*_available` authoritative. For `not_present`, first verify that the
managed cgroup exists and only repair a controller when the enabled feature requires
that interface. For `permission_denied`, restore the documented root/delegation model.
For persistent `read_error`, inspect ResMan and kernel logs. Never interpret an empty
or absent value as `max`.

## Prometheus, alerts, and hooks

### Series identity changes once at upgrade

**Visible change.** Cgroup metrics, counters, and histograms gain constant `hostname`
and `server_role` labels. Pre-upgrade series end and new series begin; counters appear
to restart and `increase()` can under-report for one evaluation window across the
upgrade.

**Cause.** These labels were missing from exactly the series that shipped dashboards
filter by host and role.

**Action.** Expect the one-time discontinuity. Do not diagnose it as a counter reset in
the daemon. `cluster` and `environment` remain scrape-time labels.

### CPU-only metric and alert names are removed

**Visible change.** These Prometheus series are removed without aliases:

- `resman_limited_users_count_filtered`
- `resman_limited_users_cpu_usage_percent`
- `resman_limited_users_memory_usage_bytes`
- `resman_limited_users_count`
- `resman_limits_active`
- `resman_user_cpu_limited`
- `resman_limits_activated_total`
- `resman_limits_deactivated_total`

Queries must use the `resman_cpu_eligible_users_*`,
`resman_cpu_actively_limited_users_count`, `resman_cpu_limits_active`,
`resman_user_cpu_limit_active`, and `resman_cpu_limits_*_total` families as appropriate.
New `ram_eligible_users_*`, `io_eligible_users_*`,
`resman_actively_limited_users_count`, `resman_resource_limits_active`, and
`resman_any_limits_active` series expose RAM/I/O and union state.

Alert identifiers also change:

- `ResManLimitsNotActivating` -> `ResManCPULimitsNotActivating`
- `ResManFrequentLimitToggling` -> `ResManFrequentCPULimitToggling`
- `ResManLimitsActivated` -> `ResManCPULimitsActivated`
- `ResManLimitsDeactivated` -> `ResManCPULimitsDeactivated`

**Cause.** The old generic names described CPU-only eligibility or enforcement and
could not truthfully represent independent RAM and I/O state.

**Action.** Update dashboards, recording rules, alerts, Alertmanager routes, silences,
and automation before upgrading. MCP system-history decoders must likewise replace
the removed `limits_active` and `limited_users_count` fields with the five explicit
resource and count fields.

### CPU Points status replaces the action-core projection

**Visible change.** `resman_cpu_action_cores` is removed without an alias. Prometheus
now exposes the configured reserve and nominal parent pool, the verified live online-CPU
denominator, programmed parent quota/period, synchronized parent/slice usage deltas,
parent throttling, bounded delivery and flat denominator states, optional mapped-user
guarantees, applied class/raw weight, process coverage, and independent native RAM coverage
(post-ingress coverage only on the non-systemd migration backend).
Current MCP system, limits, user-metrics and CPU-report payloads add the corresponding typed
`cpu_points` objects; limits status also includes `cpu_point_users`. Limit-hook JSON and script
environments add typed configured/applied CPU Points and RAM-coverage fields.

**Cause.** The removed series derived a core count from the observation cache, silently clamped
small results to one core, and described the rejected `MIN_SYSTEM_CORES` policy. A programmed
quota or raw weight is not evidence of delivered CPU bandwidth, and an applied host-process
subset is not a guarantee for the complete UID workload.

**Action.** Remove every query for `resman_cpu_action_cores`. Compute allocation ratios from
the synchronized sibling CPU deltas divided by the effective parent usage delta, not
from nominal quota or raw weights. Treat absent optional guarantees and unavailable/reset
interval deltas as unknown rather than zero. Update MCP and hook decoders for the nested typed
objects and bounded lifecycle/coverage states; no compatibility fields are provided.

### Per-user telemetry follows the decision sample

**Visible change.** Observation-only refreshes no longer advance CPU baselines or EMA
used by decisions, and no longer overwrite/remove per-user Prometheus series between
control cycles. Existing per-user series now advance only at decision cadence. Alerts
can fire or clear at different times when `METRICS_REFRESH_INTERVAL` differs from the
control cadence.

**Cause.** Two sampling streams previously wrote one series and shared temporal state,
so monitoring cadence changed enforcement and whichever loop wrote last changed alert
inputs.

**Action.** No configuration change is required. Treat per-user series as
decision-facing telemetry; system-wide observation telemetry can remain fresher.

### Procfs coverage failures are visible and conservative

**Visible change.** Denied or malformed `/proc/PID/exe` and `/proc/PID/io` reads no
longer become trusted names or zero-valued decision inputs. Available I/O remains a
lower bound that may activate limits; incomplete coverage prevents normal-pressure
claims and release. `resman_procfs_unavailable_processes` and the shipped warning alert
report the affected observation kind.

**Cause.** Foreign-process procfs reads require the documented privilege and namespace
model. A zero fallback silently disabled enforcement and allowed process-controlled
`comm` names to spoof exclusions.

**Action.** Restore rootful host-PID/cgroup access and verify both `/proc/PID/exe` and
`/proc/PID/io`. Investigate persistent non-zero coverage before diagnosing limits that
remain active.

### Nested PID namespaces are no longer acquired by UID enforcement

**Visible change.** Processes whose PID namespace differs from ResMan's namespace are
still observed and included in user decision inputs, but are not moved into
ResMan-owned cgroups. Mixed users can therefore have host processes constrained while
their nested-namespace processes remain under the runtime's policy. Skips increment
`resman_cgroup_ingress_skipped_total{reason="pid_namespace_mismatch"}`; an unreadable
namespace uses reason `pid_namespace_unavailable`.

**Cause.** UID-only placement could move a container process out of its runtime-owned
cgroup, destroy the runtime's CPU and memory boundary, and leave no valid origin for
shutdown restoration. ResMan now treats its own `/proc/self/ns/pid` identity as the
mandatory cgroup-ingress boundary.

**Action.** Run resman on the host or use the documented rootful Podman deployment with
`--pid=host`. Investigate either skip reason before assuming that every process of a
limited UID is constrained. A workload deliberately sharing the host PID namespace is
outside this protection and requires explicit exclusion until container-aware policy
is available.

Because observation remains UID-wide, a refused nested workload still contributes to
activation and release decisions. For a mixed UID it can keep host processes limited
while the nested workload runs, even though that restriction cannot reduce the nested
workload's usage. Correlate the bounded `pid_namespace_boundary` warning, which names
the UID and skip counts, with active-limit state. The Prometheus ingress-skip counter
shows the host-level trend but intentionally carries no UID label.

### Limit-hook payloads and completion change

**Visible change.** Webhook/script payload field `cpu_usage` becomes
`enforceable_cpu_usage_percent`, and `limited_users` becomes
`cpu_eligible_users_count`. Environment variables become
`RESMAN_LIMIT_ENFORCEABLE_CPU_USAGE_PERCENT` and
`RESMAN_LIMIT_CPU_ELIGIBLE_USERS_COUNT`. Script stdout/stderr is discarded, and URL
failures expose only `scheme://host[:port]`. Hook deliveries are cancelled and drained
during shutdown and export bounded terminal outcomes. Script delivery now requires an
explicit non-root `LIMIT_HOOK_SCRIPT_USER` and `LIMIT_HOOK_SCRIPT_GROUP`. A fixed
worker pool and bounded queue replace one goroutine per activation; a full queue
reports `saturated` without blocking enforcement. Script and HTTP mechanisms are
separate jobs and each receives its own complete `LIMIT_HOOK_TIMEOUT` deadline.

**Cause.** The old names described generic runtime state while carrying CPU decision
inputs, and hook output or full URLs could leak secrets into logs. Scripts also ran as
the daemon identity, inherited its environment, left descendants behind when only the
direct child was killed, and had no admission bound.

**Action.** Update hook consumers before upgrade. Before enabling a script, create a
dedicated non-root account, install the executable below trusted non-writable
ancestors, and set both identity keys. Select worker and queue bounds for the expected
burst rate and monitor `resman_limit_hook_executions_total{outcome="saturated"}` plus
the three executor gauges. Size `DAEMON_SHUTDOWN_TIMEOUT` for process-group drain. Do
not rely on script output in the daemon log; send intended diagnostics to an
independently protected sink. The executor cleans ordinary descendants with process-
group TERM/KILL escalation but does not claim hard containment of a malicious child
that deliberately escapes the group; see [`LIMIT-HOOKS.md`](LIMIT-HOOKS.md).

### More failures produce degraded or non-zero outcomes

**Visible change.** Database writes, I/O remediation, pattern-policy cgroup writes,
process reconciliation, logger sinks, Prometheus shutdown, and hook completion no
longer disappear behind success logs. Cycles can finish as `degraded`; clean shutdown
can exit non-zero. Logger fallback diagnostics go directly to stderr/journal and do
not copy the failed record.

**Cause.** Side effects were previously logged locally or ignored while their owner
reported successful completion.

**Action.** Keep service stderr/journal observable and update monitoring to treat
degraded cycle outcomes and bounded `resman_errors_total` labels as actionable.

## Enforcement behavior

### CPU, RAM, and I/O eligibility and decisions are independent

**Visible change.** RAM and I/O no longer inherit CPU eligibility. Read bandwidth,
write bandwidth, read IOPS, and write IOPS can independently activate I/O enforcement;
disabling one dimension no longer disables the others. A host can therefore begin
limiting with unchanged configuration where 1.25.x silently ignored a configured
resource or dimension.

**Cause.** One overloaded CPU field and a write-bandwidth-only decision gate coupled
three policy domains and four I/O dimensions.

**Action.** Review each resource's include/exclude lists and all four I/O limits before
upgrade. No compatibility switch restores the ignored behavior.

### Process exclusion and active membership are enforced continuously

**Visible change.** Excluded processes remain in total-user observation but no longer
contribute to CPU, RAM, or I/O decision inputs. Exclusion uses the canonical
`/proc/PID/exe` basename; unreadable identity remains enforceable and is reported.
Every control cycle reconciles newly created or newly eligible processes into an
active user's cgroup and restores newly excluded processes only to an origin captured
for the same PID start time.

**Cause.** Accounting and placement previously used different identities and only
reconciled membership at activation, allowing post-activation sessions to bypass
enforcement or excluded work to trigger it.

**Action.** Review `PROCESS_EXCLUDE_LIST` against executable basenames, not `comm` or
`argv[0]`. When origin is unavailable, the process stays constrained fail-closed;
restart it under its owner or use the clean-shutdown recovery procedure described
above.

### CPU sampling follows the effective control cadence

**Visible change.** A missed tick plus jitter no longer resets valid host CPU usage to
zero. When PSI is configured but its watcher cannot start, staleness follows two
`POLLING_INTERVAL` periods; `PSI_FALLBACK_INTERVAL` applies only while PSI event-driven
mode is actually active. Hosts affected by false-zero baselines can begin enforcing
with unchanged configuration.

**Cause.** Baseline validity was derived first from an unrelated cache TTL and later
from configured PSI intent rather than observed runtime cadence.

**Action.** No configuration change is required. Re-evaluate thresholds on hosts that
previously reported repeated zero CPU samples, especially where PSI is configured but
unavailable.

### Decision host CPU sampling is independent of the observation cache

**Visible change.** `METRICS_CACHE_TTL` no longer controls the host CPU sample used by
load attribution. A control cycle reads its own `/proc/stat` stream on every effective
decision epoch. Its first sample is unavailable while establishing the baseline;
later legitimate zero-percent samples remain available. Prometheus exposes the latest
decision availability and bounded unavailable counts separately from the observational
`resman_cpu_total_usage_percent` gauge.

**Cause.** Host observation refreshes and decisions shared one cached value and one
jiffy baseline. When the observation TTL exceeded the decision cadence, cache expiry
could repeatedly invalidate the decision baseline and prevent enforcement under
`IGNORE_SYSTEM_LOAD=false`.

**Action.** No configuration change is required. Existing high
`METRICS_CACHE_TTL` values still control observation reuse but no longer delay CPU
enforcement. Alert on sustained
`resman_control_cycle_host_cpu_sample_available == 0` and use the bounded
`resman_control_cycle_host_cpu_sample_unavailable_total{reason=...}` counter to
distinguish baseline, read, stale, counter-reset, and zero-delta causes.

The observation stream derives baseline validity from the slower of
`METRICS_CACHE_TTL` and `METRICS_REFRESH_INTERVAL`. An unavailable refresh preserves
the last valid `resman_cpu_total_usage_percent` value instead of fabricating zero.
Use `resman_observation_host_cpu_sample_available` to distinguish that retained value
from a fresh sample, and
`resman_observation_host_cpu_sample_unavailable_total{reason=...}` to diagnose the
bounded cause. MCP status surfaces expose the same distinction through
`total_cpu_usage_available` and `total_cpu_usage_unavailable_reason`.

### High system load is attributed before suppressing enforcement

**Visible change.** With `IGNORE_SYSTEM_LOAD=false`, a host whose CPU-eligible users
produce at least half of measured aggregate CPU activity can now activate limits after
`CPU_THRESHOLD_DURATION`, even while load average reports the host under load. The old
behavior suppressed every activation and reset the duration tracker, so an unchanged
configuration may begin enforcing after upgrade. External-majority load remains
protected; an unavailable host CPU sample delays activation conservatively.

**Cause.** Load average described host pressure but not its owner. The decision engine
previously asserted that high load came from other factors without comparing it with
the already-collected eligible-user CPU aggregate.

**Action.** No compatibility switch restores the circular guard. Review
`USER_INCLUDE_LIST`, `CPU_THRESHOLD`, and `CPU_THRESHOLD_DURATION` before upgrade.
Set `IGNORE_SYSTEM_LOAD=true` only when enforcement must proceed regardless of measured
external CPU activity.

### I/O rates use stable identities and real block operations

**Visible change.** `/proc/PID/io` byte rates are differenced by PID plus start time
before user aggregation, so process exit or PID reuse no longer zeros a user's entire
rate. Finite `IO_READ_IOPS` and `IO_WRITE_IOPS` decisions use certified kernel
operation bounds at the `io.stat` accounting boundary. Page-cache, pipe, socket,
and character-device syscalls no longer count
as block IOPS, while direct block I/O does. The certified kernel source counts at
the existing authoritative user slice; processes remain in their systemd units.

**Cause.** A sum over changing process membership is not monotonic, and syscall counts
measure a different event from the device IOPS controlled by `io.max`.

**Action.** No configuration conversion is required, but expect different activation
and release for the same workload. Use a qualified source profile and ensure systemd can enable `io.max` and
`io.stat`. The first observation sample and any unit/device/policy transition are
incomplete rather than zero. If any eligible user lacks a baseline, available users
can still prove activation but global release waits; continuous eligible-user churn can
therefore prolong active I/O limits.

### Byte-suffixed I/O bandwidth limits now reach the kernel

**Visible change.** `IO_READ_BPS` and `IO_WRITE_BPS` values using the documented
case-insensitive `K`, `M`, `G`, or `T` suffixes are converted to decimal byte counts
before writing `io.max`. An unchanged configuration such as `IO_READ_BPS=100M` that
previously failed every enforcement attempt can now apply its limit.

**Cause.** Configuration validation accepted byte suffixes, but the cgroup writer
forwarded the original string even though the kernel interface accepts only a decimal
byte count.

**Action.** No syntax conversion is required. Review suffixed bandwidth limits before
upgrading because they now enforce the value the configuration already requested.

### Minimum active time protects the newest enforcement

**Visible change.** Global release remains all-or-nothing, but `MIN_ACTIVE_TIME` starts
from the later of CPU activation and aggregate RAM/I/O activation. Staggered activation
can keep all limits active longer than in 1.25.x.

**Cause.** Selecting the older timestamp allowed a newly activated resource to bypass
the anti-flap hold.

**Action.** No configuration change is required. Account for the newer-epoch hold when
investigating delayed release.

## Startup, shutdown, and deployment

### Enabled features require real cgroup interfaces

**Visible change.** On the non-systemd backend, startup creates a real child cgroup and requires `cpu.max`, plus
`memory.max` when `RAM_LIMIT_ENABLED=true` and `io.max` when
`IO_LIMIT_ENABLED=true`. Missing structural capability exits with status 78. `cpuset`
is optional. A hot reload cannot enable a feature whose interface was unavailable at
startup; the effective feature remains disabled and restart is required after host
repair. On systemd-native hosts the adapter verifies the relevant runtime properties
and real controller interfaces before applying each resource. Systemd may enable
controllers on demand, so an idle slice without cpu.max is not itself evidence of
an unsupported kernel.

**Cause.** Controller names alone did not prove that the kernel exposed the file
enforcement writes, while packaging made optional `cpuset` fatal.

**Action.** Repair kernel, delegation, and controller availability or disable the
unsupported feature before upgrade. Restart after changing host capability; reload is
not a capability discovery boundary.

### systemd distinguishes permanent and transient startup failure

**Visible change.** Invalid configuration, structurally missing required cgroup
capabilities, and invalid MCP TLS credentials exit with status 78 and are not retried.
Other failures retry after 10 seconds but stop after three starts in 60 seconds.
Present-controller setup I/O failures, including `cgroup.subtree_control` contention,
remain transient. The packaged unit now waits for an explicit readiness notification;
`systemctl start resman` fails directly when bootstrap is rejected instead of returning
success while the process is about to exit.

**Cause.** `Restart=always` with the former timing retried permanent rejection forever,
hiding the stable cause in an endless start loop.

**Action.** Treat a successful `systemctl start resman` as confirmation that
configuration, capability, and configured listener initialization completed. Repair
status-78 failures, then start the unit. After the transient start
limit, repair the cause and run `systemctl reset-failed resman` before starting it.

### Shutdown restoration and completion are stricter

**Visible change.** When a recorded delegated origin is an internal cgroup that cannot
accept processes, clean shutdown restores same-start-time processes into a ResMan-owned
recovery leaf with normal CPU quota. Every PID start time is revalidated before the
move. Incomplete cleanup propagates to a non-zero daemon exit. CPU-limit operations no
longer return while a detached worker can still move processes; a blocked kernel write
can make the call exceed `CGROUP_OPERATION_TIMEOUT`. Hook and Prometheus shutdown wait
for owned goroutines within their configured bounds.

**Cause.** Returning success while cleanup or asynchronous workers still mutated
membership left processes constrained and made service automation trust a false
completion.

**Action.** Treat non-zero stop as evidence that processes may remain constrained and
inspect the cleanup log before restart. Allow shutdown automation for the configured
hook and HTTP bounds, and diagnose a cgroup write that exceeds the nominal operation
timeout rather than assuming a worker was abandoned.

### Daemon shutdown has its own deadline

**Visible change.** `DAEMON_SHUTDOWN_TIMEOUT` now bounds the complete shutdown
sequence and defaults to 60 seconds. `MCP_SHUTDOWN_TIMEOUT` continues to bound only
the MCP server shutdown step and no longer affects the daemon-wide watchdog. When the
daemon deadline expires, ResMan records the outstanding shutdown stage immediately
before forcing exit. A completed shutdown cancels the watchdog.

The packaged systemd unit sets `TimeoutStopSec=75s`, keeping the service manager's
outer deadline above the default ResMan deadline. A deployment that raises
`DAEMON_SHUTDOWN_TIMEOUT` to 75 seconds or more must also install a systemd drop-in
with a larger `TimeoutStopSec`; otherwise systemd can terminate the service before
ResMan records its own deadline diagnostic.

**Cause.** The former daemon watchdog was derived from twice the MCP-specific
timeout. It therefore applied even when MCP was disabled and could interrupt process
restoration after 20 seconds without identifying the unfinished shutdown stage.

**Action.** Set `DAEMON_SHUTDOWN_TIMEOUT` from the worst-case time needed to restore
all acquired processes. Keep `MCP_SHUTDOWN_TIMEOUT` sized only for the configured MCP
transport, and preserve the ordering `TimeoutStopSec > DAEMON_SHUTDOWN_TIMEOUT`.
`DAEMON_SHUTDOWN_TIMEOUT` is dynamic because the signal handler reads the current
configuration. `MCP_SHUTDOWN_TIMEOUT` is restart-required because the MCP server owns
an immutable validated configuration snapshot; a reload reports and preserves its
previous effective value until restart.

### The supported container is rootful Podman on Oracle Linux 9

**Visible change.** The shipped image changes from static Alpine running as `appuser`
to Oracle Linux 9 built with CGO and running as UID 0. The old `docker-build` and
`docker-run` make targets are removed. Rootless, unprivileged, private PID/cgroup
namespace deployments are unsupported.

**Cause.** ResMan must resolve host NSS identities, read foreign-process procfs data,
and write the host cgroup hierarchy. Image build success or container UID 0 alone does
not provide those capabilities.

**Action.** Use `make container-build` and the `sudo podman` invocation in
[`CONTAINER.md`](CONTAINER.md): host PID and cgroup namespaces, privileged access, host
networking, writable `/sys/fs/cgroup`, persistent state/log mounts, and host NSS files.
Mount `/etc/passwd`, `/etc/group`, and `/etc/nsswitch.conf` for local users; SSSD also
requires `/var/lib/sss/pipes`.

## After starting the upgraded service

Verify all of the following before treating the upgrade as complete:

- `systemctl is-active resman` succeeds and the journal has no startup rejection.
- `/etc/resman/resman.conf` and `/var/lib/resman` have the required ownership and modes.
- MCP HTTP and `/health` negotiate the expected TLS/mTLS contract, or stdio clients use
  revision 2026-07-28.
- Prometheus exposes the renamed CPU, RAM, I/O, and union series with `hostname` and
  `server_role` labels.
- Alertmanager routes and silences use the new CPU alert identifiers.
- The metrics database reports schema version 6 or persistence is deliberately
  disabled with its remedy understood.
- Enabled RAM and I/O features passed their real-interface probes.
- Procfs and block-I/O coverage metrics are zero or their conservative enforcement
  effect is understood.
- Limit-hook receivers accept the new payload names and shutdown leaves no in-flight
  delivery.
