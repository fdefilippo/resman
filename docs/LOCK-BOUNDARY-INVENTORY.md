# Lock-boundary inventory

This inventory is the review record required by Rule 15. State mutexes protect only
in-memory fields. Slow operations that must remain ordered use
`internal/operationgate.Gate`, a channel-based coordinator whose wait does not block
unrelated state access. A gate may span I/O; a `sync.Mutex` or `sync.RWMutex` may not.

| Component | Synchronization-bearing types | State synchronization | Ordered-operation gate | Reviewed boundary |
| --- | --- | --- | --- | --- |
| `config.Config` | `config.Config`<br>`config.EditorConfigCandidate` | `mu`, `regexCache` | shared `saveGate` | Config snapshots are copied under `mu`; legacy setters and revision-bound editor writes share `saveGate`, and source confirmation plus atomic persistence run while it is held. |
| `config.Watcher` | `config.Watcher` | `mu`, wait groups | `reloadGate` | Lifecycle/digest state is copied under `mu`; candidate parsing uses the captured bytes; file reads and the apply callback run after unlock. |
| `internal/configepoch.Barrier` | `internal/configepoch.Barrier` | `mu` and `sync.Cond` | epoch admission itself | The barrier unlocks before returning control to component callbacks. |
| `internal/processactivity.Tracker` | `internal/processactivity.Tracker` | `mu` | collector scan gate | Updates, bounded eviction, restored totals and copied query results use only in-memory state under the mutex. Procfs reads, database restore/persistence and MCP serialization run outside this mutex; query sorting uses copied entries after unlock. |
| `internal/app.App` | `internal/app.App`<br>`internal/app.shutdownDeadlineState` | `cfgMu`, `psiMu`, phase atomic, shutdown deadline mutex and wait group | component gates, `reportGate` | Component start/stop and filesystem probes run after snapshotting pointers. `reportGate` keeps the configuration read and its application to the report socket together; it is entered before the server gate and never while a state mutex is held. It also orders opening and closing the report history reader, which request handlers read through an atomic pointer without entering the gate. The shutdown mutex protects only deadline ownership and the current stage; timer waits, logging and forced exit run after unlock. |
| `internal/systemdunit.Adapter` | `internal/systemdunit.Adapter` | operation-owned lease and recovery maps only | `opGate` | Discovery and exact topology confirmation, durable lease-journal replacement, runtime-only D-Bus mutation, readback, cgroup verification, the exact `IODeviceWeight` keyed-reset completion, identity-stable accounting, CPU coverage scans and compare-before-restore are serialized by the gate; no state mutex is held across external I/O. |
| `cgroup.Manager` | `cgroup.Manager` | `cfgMu` | none | The manager verifies the read-only cgroup observation boundary and publishes immutable host-authority status. It never owns a hierarchy or changes PID membership. |
| `cgroup.PSIWatcher` | `cgroup.PSIWatcher` | `mu`, wait group | `opGate` | Monitor lists and descriptors are snapshotted under `mu`; open, write, close, wake and poll run after unlock. Started monitor descriptors retire only between poll snapshots; the operation gate orders idempotent start/stop, and stop joins the poll owner before final close. Wake writes are nonblocking; a full pipe already carries a pending signal. |
| `database.DatabaseManager` | `database.DatabaseManager` | immutable `db` and `dbPath` | `dbGate` | SQLite's one-connection lifecycle is serialized without a state mutex; `Path` remains available during database I/O. All context-taking history, process-activity and rollup methods use cancellable gate admission, so deadlines also bound the wait behind another operation. `ReportReader` holds no lock or gate of its own: for a file database it reads through a separate two-connection read-only pool and never enters `dbGate`; for `:memory:` it shares the manager's connection and enters `dbGate` with its query deadline. |
| `logging.Logger` | `logging.loggerState` | `state.mu` for level; `healthMu` for bounded sink health | `writeGate` | The process singleton is published with an atomic pointer and one initialization. Sink writes, close, rotation including file/directory sync, and direct stderr fallback are ordered by the gate; health publication performs no I/O, and runtime level/health reads never wait for the sink. |
| `mcp.Server` | `mcp.Server` | `mu`, wait group, atomics | `lifecycleGate` | Lifecycle intent and the readiness-provider pointer are published under `mu`; the provider is invoked only after unlock. Listener creation, serving and shutdown run after unlock. |
| `internal/reportsocket.Server` | `internal/reportsocket.Server` | `mu`, atomics, history slots | `lifecycle`, `usageGate` | The access policy, listener settings and state are copied under `mu`. Directory checks, listening, HTTP shutdown and socket removal run under the gate only. Request handlers never enter the gate, so closing cannot wait on itself; collection, JSON encoding, account lookup and logging hold no lock. History requests take a slot without waiting and hold it, but no lock, until they are answered. |
| `internal/reportsocket.usageCache` | `internal/reportsocket.usageCache` | `mu` | server `usageGate` | Entries, caller counts and results are updated under `mu`. The database query runs in its own goroutine under the gate only, so one usage query runs at a time; callers wait on a channel with their own deadline, hold neither, and the last one to leave cancels the query and waits for it to end. |
| `internal/nodereport/session.Store` | `internal/nodereport/session.Store` | `mu` | none | Bounded in-memory sessions are created, updated and removed under `mu`, and callers receive copies. Random bytes and the clock are read before the lock; no I/O or logging happens under it. |
| `internal/nodereport/session.Throttle` | `internal/nodereport/session.Throttle` | `mu` | none | Bounded in-memory failure counts only; keys are hashed under the lock, and nothing else is called. |
| `internal/nodereport/web.statusCache` | `internal/nodereport/web.statusCache` | `mu` | one shared request, through `flights` | `mu` protects the last answer of the daemon. The socket request and logging run without it. |
| `internal/nodereport/web.flights` | `internal/nodereport/web.flights` | `mu` | one goroutine per key | `mu` protects the map of running calls. Each call, which can be a socket request or an account check, runs in its own goroutine without the lock; callers wait on a channel with their own context. |
| `metrics.Collector` | `metrics.Collector`<br>`metrics.procCache`<br>`metrics.emaCache`<br>`metrics.hostCPUSamplingState` | `mu`, cache/EMA/process/username and per-stream host CPU mutexes | `userMetricsScan` | Cleanup cancellation uses `sync.Once`; every stop caller joins the cleanup completion channel. Cache and sampling state mutations are local; `/proc/stat` counters are read before the decision or observation baseline is locked, and procfs scans and database writes run after state unlock. |
| `metrics.DBWriter` | `metrics.DBWriter` | `mu` | database manager gate | The mutex protects enablement, independent observation/history/process-activity write outcomes and timestamps only; database calls use a prior snapshot. |
| `metrics.PrometheusExporter` | `metrics.PrometheusExporter` | `mu` for lifecycle state | `metricsGate`, per-run channels | Metric deltas/label cleanup are serialized without the lifecycle mutex; HTTP listen/shutdown and Prometheus collector calls do not hold `mu`. |
| `internal/blockiops.KernelSource` | `internal/blockiops.KernelSource` | none | `gate` | The operation gate serializes registration, integrity checks, counter reads and descriptor closure, including kernel syscalls. No state mutex is held. Calls enter after the manager operation gate; the source never calls back into the manager or systemd adapter. |
| `state.Manager` | `state.Manager`<br>`state.ThresholdTracker`<br>`state.UserStabilityTracker`<br>`state.controlHistory` | `mu`, `hookMu`, history/tracker mutexes, epoch barrier | `opGate`, hook wait group | Control/enforcement and policy-reload operations remain ordered. History copies the bounded recent/pending entries and loss count under its own mutex; delivery and database reads run after unlock, with delivery ordered by `opGate`. Readiness copies the bounded latest cycle outcome under `mu`; it performs no collection or reconciliation. Systemd-native reconciliation snapshots state under `mu`, releases it, then enters adapter operations; it reconfirms topology and authority before publishing under `mu`. Collectors, cgroups, D-Bus, kernel reads, database, exporter, logger and hooks run without state mutexes. |
| `state.PatternDetector` | `state.PatternDetector` | component mutexes | state-manager gate | Pattern classification is observational; configuration is resolved before locking and logging runs after unlock. |

The `Synchronization-bearing types` column is machine-read by `make verify-contracts`.
Each production named struct that directly declares `sync.Mutex`, `sync.RWMutex`, or
`operationgate.Gate` must occur exactly once. Test-only and generated Go files are
excluded explicitly; a justified exceptional omission must use the stale-checked
`scripts/verify-contracts/lock-boundary-inventory.allowlist` instead of changing the
scanner.

When adding a mutex or gate, update this table in the same change. Review must trace
every call made between lock and unlock, including logger calls, injected test hooks,
standard-library filesystem/database/network calls and third-party metric methods.

When both epoch admission and an ordered manager operation are used, the
systemd-native lock order is `configepoch.Barrier`, then `state.Manager.opGate`, then
one operation at a time through `internal/systemdunit.Adapter.opGate`. Direct policy
reconciliation enters the manager gate inside the reload epoch. `state.Manager.mu`
may be acquired before or after those operations only to copy or publish in-memory
state; it must never be held while entering the adapter gate. The adapter does not
call back into `state.Manager`.
