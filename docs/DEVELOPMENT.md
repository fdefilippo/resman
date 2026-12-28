# ResMan Development Guide

Normative rules for extending and changing resman.

`CONTRIBUTING.md` covers **process**: how to fork, branch, name a commit, open a pull
request. `docs/ARCHITECTURE.md` covers **structure**: what the components are and how
control flows between them. This document covers **invariants**: what a change to
resman must never break, regardless of which package it touches.

It exists because of a measured problem. The 2026-08-21 audit (epic `resman-4pw`)
produced 16 findings, and 12 of them are the same few missing invariants repeated in
different packages — not 12 unrelated mistakes. A boolean carrying two meanings, a
configuration key with no consumer, a counter incremented before the thing it counts,
an error swallowed under a success log. Each rule below is written against a defect
that actually shipped, and the appendix maps every rule back to the finding that
motivated it.

The previous audit epic, `resman-ne0`, was closed issue by issue — and the defect class
survived. Of the eleven `resman-4pw` findings traced back to it, two are direct
regressions introduced *while* closing an old issue, seven are prior remediations that
were correct but too local, one was never covered, and one is a latent coupling exposed
by a later, correct change. That is not a diligence problem. It is what happens when
fixes are verified at the level of the function that changed rather than the contract
it belongs to — which is the level these rules operate at.

Read this before your first change. Re-read the checklist in
[Definition of Done](#definition-of-done) before every pull request.

---

## How to read these rules

- **MUST** / **MUST NOT** — a reviewer is expected to block the change.
- **SHOULD** — deviation is allowed but must be justified in the pull request body.
- Rules marked **[checkable]** can be verified mechanically; see
  [Mechanical checks](#mechanical-checks).

Every rule states the invariant first, then *why* it exists, then the concrete defect
it comes from. If a rule ever blocks something legitimate, change the rule in a
dedicated pull request — do not silently make an exception in code.

---

## Baseline quality gates

Before pushing, all of these must pass locally:

```bash
make ci-quality    # the authoritative local, pull-request, main, and release gate
```

`make ci-quality` verifies module tidiness, formatting, build, vet, the mechanical
contracts, every tracked shell script with ShellCheck, the final-matrix failure
semantics, `go test -race -cover ./...`, and golangci-lint without a fallback to vet.
It requires `promtool`, the PAM development headers (`libpam0g-dev` or `pam-devel`, for the
node report) and a locally available golangci-lint; `make lint-install` is a
convenience for installing the project-tested version, not a local version constraint.
A missing local ShellCheck binary produces a visible warning, while CI installs it and
sets `REQUIRE_SHELLCHECK=1` so the gate fails closed if it is unavailable. The reusable
workflow installs the pinned linter and passes that exact binary to the gate. The same
`.github/workflows/quality.yml` definition runs on every pull request, push to `main`,
and release tag, so release validation cannot drift from pull-request CI.

Dependency discovery and vulnerability checks are deliberately non-mutating; use the
`deps-check`, `deps-audit`, or `deps-weekly` targets described in
[`DEPENDENCY-MANAGEMENT.md`](DEPENDENCY-MANAGEMENT.md). The `deps-update` and
`deps-update-core` targets are separate operations that require clean module files and
leave their changes for review.

Go build and inspection targets reject `GOCACHE` or `GOMODCACHE` paths that resolve
inside the repository. Use writable external caches; ignored cache trees under
`build/` are not a fallback. The preparation target also maintains `build/go.mod` as
a generated nested-module boundary so stale or foreign build artifacts cannot enter
the main module's package walk. `make clean` removes this boundary with the rest of
the disposable build directory.

The audit-level semantic closure gate is intentionally separate because it
requires KVM and, when the SmolVM kernel lacks PSI or `io.max`, an explicitly
selected disposable real-kernel host:

```bash
RESMAN_REAL_KERNEL_HOST=root@disposable-test-host make test-functional-final
```

This gate writes a complete required-scenario matrix. Unsupported capabilities
remain `BLOCKED` unless current-revision substitute evidence proves the same
contract; a supported subset can never produce an overall PASS.

Generated-input fuzzing is also separate from the deterministic pull-request gate.
Committed seeds run under the ordinary Go suite, while `.github/workflows/fuzz.yml`
runs `make fuzz FUZZTIME=2m` weekly and on explicit manual dispatch. A crasher fails
that workflow, and the failure artifact retains the command log, generated corpus,
and Go fuzz cache. The local `make fuzz` default remains 30 seconds per target.

---

# Part 0 — Project policy

## Rule 1 — Backward compatibility is the default; silence is never allowed

For changes after release `v1.36.6`, resman **MUST preserve backward compatibility
whenever reasonably possible**. Published database schemas, configuration keys,
metric keys, API fields, and MCP protocol behaviour are operator contracts, not
implementation details.

- Prefer additive evolution, versioned migrations, and documented deprecation periods
  over removal or reinterpretation.
- A compatibility path **MUST** preserve the old contract's meaning, have a real
  runtime consumer, and be covered by upgrade and regression tests. Compatibility
  **MUST NOT** mean retaining inert settings, fabricating values, accepting invalid
  input, or silently giving an old field a new meaning.
- An incompatible change is allowed only when compatibility is technically impossible,
  would preserve incorrect or unsafe semantics, or would impose cost disproportionate
  to the supported use. The change **MUST** record that reason, the alternatives
  considered, the affected versions and surfaces, and the operator migration or reset
  procedure. It also **MUST** use the release increment required by the package identity
  policy.
- An unavoidable break **MUST** fail clearly. Deleting a knob and ignoring it is not a
  breaking change; it is a hidden one.
- Concretely:
  - **Renamed or replaced configuration key** → accept and translate the old key during
    a documented deprecation period when the mapping is exact, and emit an actionable
    warning. If no faithful mapping exists, startup fails with the offending key and
    file named.
  - **Changed persisted schema** → use an explicit, atomic, versioned migration when
    the stored meaning can be preserved. Otherwise refuse to open the store, identify
    the incompatible version, tell the operator what to migrate or reset, and stop. No
    best-effort read or silent reinterpretation is allowed.
  - **Changed API field, metric key, or protocol revision** → prefer an additive field
    or a tested overlap window. If the contracts cannot coexist faithfully, reject the
    unsupported form explicitly and publish the replacement and upgrade path.
- Every affected surface — including `config/resman.conf.example`, `docs/`, the man
  page, public schemas, and upgrade notes — **MUST** change together.

This policy is prospective: it does not retroactively turn inputs already rejected by
`v1.36.6` into supported contracts. Existing explicit support boundaries remain in
force until deliberately revised, but every future change to them must perform this
compatibility assessment.

**Why.** The original no-compatibility policy prevented old names from concealing
broken semantics: an inert `CPU_QUOTA_LIMITED` that still validated, the former
`total_user_cpu_usage` consumer key that never had a producer, and the removed
`reload=false` parameter that did not mean what it said. Those lessons still forbid
false compatibility. Now that resman is released and operated as a stable product,
truthful compatibility is the default and an operator-visible break is the exception
that requires evidence and justification.

**Historical resolution.** `setConfigField` rejects every key absent from
`configFieldHandlers`, so file typos fail with the key, line, and file named. Removed
public keys whose historical behaviour could not be preserved have explicit rejection
tombstones, so environment overrides fail just as clearly; no tombstone parses or
aliases a value.

*Source: epic `resman-4pw` policy; findings `resman-4pw.7`, `resman-4pw.12`*

---

# Part I — Domain invariants

## Rule 2 — Eligibility, intent, and observation are three different things **[checkable]**

For every user and every resource, resman deals with three distinct facts:

| Concept | Question it answers | Source of truth |
|---|---|---|
| **Eligibility** | May policy limit this user for this resource? | configuration (include/exclude lists) |
| **Intent** | Has the control cycle decided to limit them? | decision engine output |
| **Observation** | Is a cgroup limit actually in force right now? | cgroup state / `activeUsers` |

- A single field **MUST NOT** carry more than one of these.
- A field name **MUST** say which one it is: `EligibleForCPU`, `RequestedCPULimit`,
  `CPULimitActive`. A bare `IsLimited` is forbidden in new code.
- A consumer **MUST NOT** re-derive one of these from another. If MCP wants "is this
  user actually limited", it reads the observation, not the config.
- System-wide cycle reporting **MUST** likewise keep the requested policy intent
  separate from an action acknowledged by the enforcement adapter. In
  `observation_only`, an activation or deactivation intent has applied action `none`
  and a bounded block reason; pipeline completion is not enforcement success.
- Repeated publication of the same blocked system-wide intent **MUST NOT** create a
  transition event or increment an enforcement transition counter. A changed intent
  or enforcement mode is a new observable state.
- When a persisted field changes meaning, compatibility **MUST** be assessed under
  Rule 1. A versioned migration is permitted only when it preserves the historical
  meaning and tests prove the conversion. If the old and new meanings cannot be
  distinguished safely, the store refuses to open old data and gives the operator an
  explicit migration or reset procedure. Reading old rows under the new meaning is
  forbidden — historical rows written under the previous semantics would silently
  corrupt every dashboard built on them.

**Why.** Before `resman-4pw.1`, `UserMetrics.IsLimited` was assigned from CPU policy
eligibility in the collector, overwritten with runtime state before database writes,
and still exposed with its original meaning through MCP. The current metrics schema
uses explicit eligibility, requested, and active fields for users and explicit CPU,
RAM/I/O, and any-resource enforcement state for system samples; old stores are rejected
and require an operator reset.

*Findings: resman-4pw.1, resman-4pw.6, resman-6qv*

## Rule 3 — Resource policy lists have one shared, tested contract **[checkable]**

CPU, RAM, and I/O each have their own include and exclude lists. Therefore:

- Eligibility for a resource **MUST** be computed from that resource's own lists.
  Gating RAM or I/O on CPU eligibility is a defect, not a shortcut.
- The **empty-list semantics MUST be documented per resource** and covered by a
  table-driven test. They are deliberately not uniform: an empty CPU include list means
  *nobody* (fail-safe, see commit `404e9f4`), an empty RAM or I/O include list means
  *everybody*. That asymmetry is a product decision and must stay visible in tests, not
  buried in a helper.
- Adding a new limited resource **MUST** add its own `IsUserWhitelistedFor<Resource>`
  and its own row in the empty-list test table.
- `PROCESS_EXCLUDE_LIST` defines which process observations contribute to resource
  decision inputs. Excluded processes **MUST** remain visible in total-user observation,
  but **MUST NOT** contribute to CPU, RAM, or I/O decision inputs. The policy identity is
  the basename resolved from `/proc/PID/exe`; `/proc/PID/comm` is display-only because
  the process can rewrite it. If executable identity is unavailable, the process
  **MUST** remain in decision inputs and the failure **MUST** be reported explicitly.
  PID-decorated display names and user-controlled `argv[0]` values are not policy
  identities. Because systemd-native enforcement acts on an authoritative unit, this
  setting does not exempt one process from a limit applied to its containing user slice.
- Kernel block-IOPS observations with unresolved executable provenance **MUST**
  use certified selection bounds: zero contribution to the activation minimum,
  one operation to the release maximum. This covers mixed-process writeback and
  does not fabricate an exact excluded or included origin. Complete upper bounds
  may authorize release despite attribution uncertainty; missing source coverage
  may not. This IOPS contract preserves process-policy selection without treating
  an unfiltered slice total as an exact enforceable-process measurement.
- Production code **MUST NOT** write `cgroup.procs`, record process origins, create a
  ResMan-owned enforcement hierarchy, or restore PID membership. There is no legacy,
  recovery, or test-only exception. The architectural source gate **MUST** fail when any
  such write or the retired `migration_enabled` vocabulary reappears.
- `systemd_native` is the only mode that may acknowledge CPU, RAM, or I/O enforcement.
  Missing, zero-value, or unverifiable systemd authority selects the bounded
  `observation_only` mode. Observation-only execution leaves intent visible but never
  creates active-limit state or changes a resource-control property.
- Event-driven PSI observation registers poll triggers by writing selector strings to
  kernel `cpu.pressure` and `io.pressure` files. This does not change resource-control
  properties, PID membership, scheduling weights, quotas, or limits and therefore does
  not constitute enforcement.
- The native systemd adapter **MUST** reconcile a complete flat `user.slice` plan
  without PID migration. Root has its explicit lendable entitlement, excluded active
  slices still participate in the parent envelope, and RAM/I/O require independent
  complete authority. Native active class changes modify weights in place. Unavailable
  authority remains observation-only and never selects another enforcement backend.
- Native weighted I/O is a dedicated daemon policy over the typed systemd adapter.
  Production code **MUST NOT** construct a scalar `IOWeight` policy assignment.
  `state/systemd_io_weights.go` is the only production consumer allowed to construct
  typed `IODeviceWeight` assignments, invoke the owned device-weight probe, or select
  that property for compare-before-restore. The hard-I/O restoration inventory remains
  separate and cannot acquire, release, or classify device weights. The AST gate
  rejects raw property names, constant concatenations, aliases and alternate mutation
  paths; read-only status and persistence types may cross package boundaries without
  conveying mutation authority.
- `IODeviceWeight` removal has one narrower kernel exception inside the typed
  adapter. After systemd has acknowledged the exact D-Bus replacement or empty
  baseline, the durable lease may write only `MAJ:MIN default` to the typed active
  `io.weight` or `io.bfq.weight` file. The adapter **MUST** persist the removed path,
  device number, mechanism and expected owned kernel value before the D-Bus call;
  recheck the unit cgroup inode, device identity, D-Bus value, unit-file footprint and
  kernel value around the write; and confirm that the keyed override disappeared.
  Any divergence preserves the lease as an intervention-required conflict. This does
  not authorize a generic raw-cgroup writer, another token, another controller file,
  PID movement, or user-slice stop/recreation. The AST gate **MUST** pin the single
  writer and exact token.
- Startup capability checks **MUST NOT** start a unit. ResMan starts before
  `sysinit.target`, and systemd's `user-.slice.d` drop-in orders every child of
  `user.slice` after `systemd-user-sessions.service`, so a transient probe slice waits
  for ResMan itself until the call timeout. The startup probe writes runtime values to
  `user.slice` through the production Apply, ConfirmApplied and Restore path, requires
  the controller interface, and restores `user.slice` before readiness. It writes only
  values whose baseline restoration also verifies where the interface is absent, so a
  controller the kernel refuses leaves no lease behind.
- The asynchronous weighted-I/O capability check, which runs after readiness while
  `user.slice` may carry live enforcement, may create one transient slice directly below
  `user.slice` and one dedicated, finite-lived probe process inside it solely to make the
  requested controller interface materialize for kernel verification. No existing PID
  may be moved. Both units must be removed synchronously on success and failure; after a
  daemon crash the probe process must terminate by itself. Unit start/stop calls remain
  confined to the two exact transport methods pinned by the architectural gate. This is
  neither an enforcement workload nor a second placement backend. Any external probe
  executable must be an explicit RPM and Debian package dependency. Failure to start that
  payload must be typed and diagnosed separately from a missing controller or cgroup
  interface.

**Why.** Before `resman-4pw.1`, the control cycle aggregated RAM and I/O usage inside
the CPU-eligibility branch. An empty CPU include list therefore selected nobody for
RAM and I/O decisions even though their own empty include lists select everybody.
Independent aggregates and a table-driven policy test now preserve the intended
asymmetry. Process relocation previously severed systemd/logind ownership, could detach
container workloads from their runtime, and required a second origin/recovery model.
The systemd-native design keeps every PID in its authoritative unit and applies only
verified unit properties; the non-systemd relocation backend was retired in
`resman-6w1`.

*Findings: resman-4pw.1, resman-4pw.2, resman-4pw.3, resman-54d, resman-yom, resman-6w1*

## Rule 4 — Every configured decision dimension must be evaluated

If the configuration exposes N dimensions for a resource, the decision engine
**MUST** evaluate all N, or the unevaluated ones **MUST** be removed from the
configuration surface. An inert input has no truthful behaviour to preserve, so it is
removed and rejected explicitly under Rule 1 rather than left in place.

- Each dimension needs explicit activation, maintenance, and release semantics.
- The rule combining dimensions (any-of, all-of, weighted) **MUST** be documented next
  to the code that implements it.
- "Disabled" values (`max`, `0`, `""`) **MUST** be handled per dimension. One dimension
  being disabled **MUST NOT** disable the others.
- Host load average is a pressure signal, not workload attribution. With
  `IGNORE_SYSTEM_LOAD=false`, activation is suppressed only when CPU-eligible users
  account for less than half of measured host CPU activity after both values are
  normalized to aggregate per-core percentage. An exact half is actionable because
  enforcement can relieve a material share. Missing host CPU observation suppresses
  conservatively without claiming an external cause, and a temporary suppression
  **MUST NOT** discard accumulated threshold-duration state.

**Why.** The decision engine previously activated and released I/O limiting from
write bandwidth only. Read bandwidth and read/write operation limits were parsed,
validated, and applied to cgroups but could not trigger enforcement; setting write
bandwidth to `max` disabled the entire I/O decision. The engine now evaluates each
configured dimension independently with any-of activation and all-of release. Before
`resman-w18`, the load-average guard attributed every loaded host to "other factors"
without comparing eligible and total CPU. Managed workload therefore suppressed its
own enforcement and reset the duration tracker forever.

*Findings: resman-4pw.4, resman-w18*

## Rule 5 — No knob without effect **[checkable]**

Every public configuration key **MUST** have a runtime consumer.

- A key is "public" once it appears in a `config:"..."` struct tag, in
  `configFieldHandlers`, in `config/resman.conf.example`, in the man page, or in `docs/`.
- Adding a key **MUST** be done in the same change as the code that reads it. Landing
  the knob first and the behaviour later is forbidden — there is no way for an operator
  to tell the difference between "not implemented yet" and "not working".
- **Validating an inert key is worse than not having it.** Validation is an implicit
  promise that the value matters. A key that validates successfully while doing nothing
  **MUST NOT** exist.
- Renaming or removing a working key follows Rule 1: preserve it through a tested,
  documented deprecation path when its semantics can be translated exactly. A key
  with no runtime effect, or one whose meaning cannot be preserved faithfully, is
  rejected at load with an actionable replacement or removal message. It is never
  silently ignored. The handler, documentation, example config, and man page are
  updated in the same change.

**Why.** Before `resman-4pw.12`, `CPU_QUOTA_LIMITED` and `RAM_QUOTA_LIMITED` were parsed
and validated with no runtime consumer. `METRICS_CACHE_FILE` and `PROMETHEUS_FILE`
were parsed and unused. `PROMETHEUS_JWT_EXPIRY` was logged but did not cap token
validity. The remediation removed and explicitly rejects those keys, and JWT lifetime
now has one contract: the verifier requires the signed `exp` claim chosen by the token
issuer.

*Finding: resman-4pw.12*

---

# Part II — Contracts across boundaries

## Rule 6 — Typed contracts across boundaries, and metrics is not status **[checkable]**

Any structure shared between a producer and a consumer in different packages — metrics
snapshots, runtime status, MCP payloads — **MUST** be a typed DTO or a set of exported
constants referenced by both sides.

- String literals at both ends of a boundary are forbidden. The compiler cannot catch
  a typo, and the failure mode is a silent zero rather than an error.
- **The metrics map and the runtime status map are two different contracts.** They
  carry different keys, are produced by different components, and **MUST NOT** be
  interchangeable at a call site. `state/control_cycle.go:500` publishes the *metrics*
  snapshot; `state/manager.go:283` publishes *runtime status*. A helper that takes
  "a map" and a string is how a consumer ends up reading the right key from the wrong
  map. Give each its own type.
- Counts that mean different things get **different names**: users observed is not
  users eligible is not users actively limited. Do not reuse one key for whichever the
  caller happened to want.
- A key that has no producer is **removed from the consumer**, never fabricated for
  compatibility. A compatibility adapter is valid only when it derives equivalent
  semantics from an authoritative typed source and is tested as required by Rule 1.
- Producer and consumer **MUST** share a test that round-trips the contract, covering
  every sibling tool/resource surface and transport that carries it.

**Why.** MCP formerly read `total_user_cpu_usage`, a key that had no producer, and
reported a hardcoded zero on every status surface. Neighbouring
`active_users_count` lookups mixed an observation snapshot with runtime status. The
fix replaced both string-keyed maps at this boundary with distinct typed contracts;
observed, CPU-eligible, and actively-limited user counts now have separate names.
The same rule applies at the MCP wire boundary: result and resource payloads use typed
DTOs, sibling surfaces share one projection when their semantics agree, and the dynamic
maps required for MCP input-schema metadata never become output payloads.

*Findings: resman-4pw.6, resman-4pw.65*

## Rule 7 — A counter counts what its name says, after it happened

- A `_total` counter **MUST** be incremented only after the operation it names has
  succeeded.
- If attempts are worth measuring, they get their **own** series
  (`..._attempts_total`) or an outcome label. Reusing a success counter for attempts is
  forbidden.
- Every metric declared **MUST** have at least one production call site **[checkable]**.
  A registered metric that nothing updates is indistinguishable, on a dashboard, from a
  system that is idle.
- Help text **MUST** match the semantics, including the unit and whether failures are
  included.
- Error classification **MUST** use unwrapping-aware predicates when wrapped errors
  affect distinct counters or outcomes. A disappeared process is not a namespace
  availability failure merely because its `os.ErrNotExist` was wrapped.

**Why.** Before `resman-4pw.10`, activation and deactivation counters were incremented
before any cgroup operation, while the duration recorders had no production call sites
and `RecordError` initially had none. The remediation observes complete cycles and
collection boundaries, records bounded operational failures, and increments transition
counters only when runtime state actually changes.

*Findings: resman-4pw.10, resman-bdh.2*

## Rule 8 — Never log a success you did not verify

- A function that writes to an external resource (database, cgroup, filesystem,
  network) **MUST** return `error`. A `func (...)` with no error return at such a
  boundary is a design defect.
- The caller owns the success/failure log. A callee **MUST NOT** log a failure and
  return silently, leaving the caller to announce success.
- `Debug` is not a level for failures. Operator-visible failures are `Warn` or `Error`,
  and **SHOULD** also increment an error metric.
- Retry logic **MUST NOT** hide the first failure from observability.
- A logging sink **MUST NOT** be its own failure reporter. Best-effort methods publish
  bounded health state and use a direct stderr fallback that cannot recurse through
  the failed logger; checked variants return the same error. Critical lifecycle and
  control-cycle owners consume checked failures after protective work has completed.
- Every configured component **MUST** declare its startup failure boundary. A failed
  authoritative service or enforcement prerequisite **MUST** abort startup. A
  non-authoritative observation sink **MAY** degrade only when enforcement remains
  safe, the failure and remedy are operator-visible, and no startup success is
  claimed.

**Why.** Before `resman-4pw.11`, `Collector.WriteMetricsToDatabase` returned nothing
and logged a failed batch write at `Debug`; its caller then logged
`"Metrics written to database"` unconditionally. The remediation propagates a
contextual error to the control cycle, which emits a warning and a bounded Prometheus
error series while leaving the failed batch eligible for retry. The same defect later
survived in I/O starvation remediation and workload-pattern enforcement: per-user
cgroup failures were skipped or logged locally while the control cycle reported
success. Those stages now return joined per-user failures, continue their peer work and
the remaining protective stages, and let the application owner report one degraded
cycle outcome. Startup follows the same ownership rule: an enabled MCP transport is an
authoritative service boundary and fails startup when it cannot be constructed, while
Prometheus and SQLite history are non-authoritative observation sinks whose explicit
degradation must not disable resource enforcement. Logging failures formerly vanished
inside `Println`, syslog and rotation helpers; the logger now returns them, records one
bounded last-failure snapshot and writes a sanitized failure diagnostic directly to
stderr without copying the potentially sensitive failed record.

*Findings: resman-4pw.11, resman-4pw.45, resman-4pw.60, resman-4pw.64, resman-4pw.66*

## Rule 9 — Configuration lifecycle is declared in one place

- Every field **MUST** be classified, in a single authoritative table, as **dynamic**
  (applied on reload) or **restart-required** (preserved on reload, with the divergence
  reported to the operator).
- Hand-maintained per-package preservation lists are forbidden. They drift the moment
  someone adds a field and forgets one of the lists.
- A field classified dynamic **MUST** reach *every* component that holds a copy of it.
  Constructing a value once at bootstrap and never updating it makes the field
  restart-required in practice, whatever the table says.
- Published configuration and the effective state of constructed components **MUST NOT**
  be allowed to diverge silently. If they can, the divergence is surfaced.
- When one runtime policy depends on multiple files, a reload **MUST** build one
  detached candidate from the effective lifecycle values, confirm every source
  before mutation and again before acknowledgement, and publish only after the
  complete kernel/component state has been read back. A safe partial mutation
  retains a typed runtime retry intent independently of watcher digest bookkeeping.

**Why.** Before `resman-4pw.9`, `preserveRestartRequiredConfig` was a hand-written
list that omitted `METRICS_DB_*` and a then-supported cgroup tracking path, while
`USERNAME_CACHE_TTL` was applied only on a database-enabled bootstrap path. The
remediation moved every public key into `config/lifecycle.go`, rejects static changes
explicitly, and uses one configuration epoch across control-cycle consumers.

*Findings: resman-4pw.9, resman-vcs.6*

## Rule 10 — Acknowledge, never sleep

- `time.Sleep` **MUST NOT** be used as synchronisation **[checkable]**. Not to wait for
  a reload, not to wait for a watcher, not to "give it a moment" in production code.
- An operation that triggers asynchronous work **MUST** return either a confirmed
  result or an explicit timeout/failure — never an optimistic success.
- Returning a timeout or failure **MUST** also leave the owned worker quiescent, or
  transfer it to an explicitly tracked lifecycle. Cancellation without draining is
  not completion when the worker can still mutate enforcement state.
- A parameter that claims to control whether runtime state changes (`reload=false`)
  **MUST** actually control it. If its promised behaviour cannot be implemented, it is
  rejected through the explicit breaking-change process in Rule 1. A parameter kept
  for compatibility while meaning nothing is forbidden.
- Persisted configuration and the published runtime snapshot are separate concepts;
  writing one **MUST NOT** implicitly publish the other.
- A daemon-wide shutdown deadline **MUST** have its own configuration contract rather
  than borrowing a component timeout. Normal completion **MUST** cancel and drain its
  watchdog; expiry **MUST** record the outstanding stage before forced termination.

**Why.** MCP filter setters previously slept one second while the config watcher
debounced for two, so `reload=true` reported success before the reload could possibly
have completed. And `reload=false` mutated the shared `Config` and persisted it anyway,
so the flag meant nothing in either position. The setters now persist a detached
snapshot and wait for a concrete watcher result; the obsolete flag is rejected.
The later `resman-4pw.58` sweep found the same false acknowledgement at three other
boundaries: timed-out PID migration, untracked limit hooks, and asynchronous
Prometheus shutdown. These operations now cancel and drain owned work before their
public completion boundary and report terminal outcomes. `resman-bdh.1` separated the
complete daemon shutdown deadline from the MCP server step timeout and made the
watchdog cancellable while preserving an outstanding-stage diagnostic on expiry.

*Findings: resman-4pw.7, resman-4pw.58, resman-bdh.1*

## Rule 11 — MCP is latest-only and protocol-stateless

The supported MCP contract is **`github.com/modelcontextprotocol/go-sdk` v1.7.0 or
newer**, serving **only** protocol revision **2026-07-28**, over both HTTP and stdio.

- Streamable HTTP **MUST** be constructed with `StreamableHTTPOptions.Stateless=true`.
  Default options are not acceptable — they are what the repository ships today.
- The server **MUST NOT** hold protocol or client-session state: no server-side
  `Mcp-Session-Id` storage, no sticky routing, no per-connection negotiation memory.
  Two interchangeable server instances **MUST** serve an authenticated request
  identically.
- **Protocol-stateless is not application-stateless.** The resource manager's own state
  — active users, cgroup membership, configuration — remains shared and authoritative.
  This rule constrains the transport, not the domain.
- The SDK can still accept older revisions; the currently published **latest-only
  boundary MUST be enforced explicitly** in resman. Pre-2026-07-28 revisions,
  `initialize`/`initialized` legacy flows, and legacy session identifiers are rejected
  because no supported compatibility contract exists for them. A future protocol
  change must assess and test an overlap window under Rule 1; merely enabling SDK
  fallback is not a compatibility design.
- `MCPGODEBUG` compatibility flags, protocol aliases, and fallback modes **MUST NOT**
  appear in the tree **[checkable]**.
- Authentication and authorisation stay **per-request middleware**. Anything that has
  to be remembered between requests to authorise the next one is a violation.
- Discovery, per-request metadata, headers, request bodies, and cancellation **MUST**
  follow the 2026-07-28 specification, with conformance tests over both transports.

**Why.** Before `resman-4pw.18`, `go.mod` pinned v1.6.1 and the HTTP transport was
built with default options, so session behaviour followed the SDK defaults and older
revisions remained negotiable. The remediation pins v1.7.0, enables stateless HTTP
explicitly, and imposes the single supported revision at the ResMan boundary.

*Finding: resman-4pw.18. References:
[go-sdk v1.7.0](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.7.0),
[MCP 2026-07-28 changelog](https://modelcontextprotocol.io/specification/2026-07-28/changelog)*

---

# Part III — Environment, packaging, and on-disk safety

## Rule 12 — Require only the capabilities the enabled features need

- Kernel/cgroup capabilities **MUST** be discovered once and classified as **mandatory**
  for an enabled feature or **optional** (degrade explicitly).
- An enabled capability may be **mandatory asynchronously** only when a demonstrated
  boot-order dependency makes a pre-`READY=1` proof unsafe or host-blocking. This class
  **MUST** validate configuration synchronously, publish a bounded pending or refusal
  state dedicated to that feature after readiness, perform no feature mutation before
  an owned end-to-end proof, and use one cancellation-aware in-flight attempt with a
  bounded retry cadence per configuration generation. It **MUST** preserve unrelated startup
  requirements and enforcement, and never label an unproved path supported. An
  observation-derived refusal remains eligible for read-only reclassification; a
  deterministic post-proof mismatch, unsafe cleanup, or ownership conflict may stop
  the current configuration generation. This is not a general exception to mandatory
  startup validation.
- A controller that enforcement does not use **MUST NOT** be a hard startup
  requirement. CPU quota enforcement uses the `cpu` controller; `cpuset` is optional
  placement.
- The same mandatory/optional classification **MUST** be mirrored in packaging.
  A systemd `ExecStartPre` that fails on an optional controller makes the unit
  unstartable regardless of what the code decided.
- Diagnostics **MUST** distinguish "missing mandatory controller for enabled feature X"
  from "optional controller unavailable, degrading".
- A supported container deployment **MUST** prove the same capabilities against host
  processes and the host cgroup hierarchy. Image build success, container UID 0, or a
  listed Linux capability alone is not evidence that host PID/cgroup namespaces, NSS,
  `/proc/PID/exe`, `/proc/PID/io`, and cgroup writes compose correctly.
- A privilege-dependent observation used for a security or enforcement decision **MUST**
  fail explicitly and conservatively. It **MUST NOT** downgrade to a process-controlled
  identity or a zero-valued decision signal when access is denied.
- The packaged unit **MUST** bound the Linux capabilities it retains to the ones an
  enabled feature actually uses, and each retained capability **MUST** name the call
  site that needs it. ResMan stays root because systemd authorizes unit-property
  mutation by user identity rather than by a capability: its private socket
  `/run/systemd/private` serves only root. The bounding set and the read-only file
  system are therefore the only boundary that remains.
  Registering a PSI poll trigger requires `CAP_SYS_RESOURCE`; omitting it silently
  disables event-driven pressure observation even when the pressure file is writable.
- A sandboxing directive that would disable a shipped feature **MUST** be refused by a
  test rather than carried as an inert comment. `PrivateDevices`, `ProtectControlGroups`,
  `ProtectProc` and `ProtectKernelTunables` are refused because they hide devices,
  processes, or writable PSI pressure files. `NoNewPrivileges` and `RestrictSUIDSGID`
  are refused because either can neutralize the setgid submission helper used by the
  shipped mail hook example.
- Coverage over a dynamic process set **MUST** travel with the aggregate. Available
  non-negative counters may prove that an activation threshold is exceeded, but an
  incomplete aggregate **MUST NOT** prove below-threshold pressure or authorize release.
  The same rule applies to a dynamic user set: a newly eligible user's first counter
  sample is an expected coverage gap. Available users remain a lower bound for
  activation, while any missing user blocks a global release. Process-exit `ENOENT`
  races are not persistent capability failures and do not alert.

**Why.** `cgroup/manager.go:174` returns a fatal error when `+cpuset` cannot be written,
while `cgroup/manager.go:243-246` treats the identical write as best-effort and
continues. `packaging/systemd/resman.service:17` uses `sh -ec`, so the unit dies if
`+cpuset` fails. Delegated or containerised cgroup v2 hierarchies that expose `cpu` but
not `cpuset` cannot run resman, for no functional reason.

The shipped container once compiled with `CGO_ENABLED=0`, ran as an unprivileged user,
and documented neither the host PID/cgroup namespaces nor NSS mounts. It could build and
start while being unable to resolve host users, trust foreign-user process identity, or
enforce host cgroups. The supported rootful Podman contract is now exercised inside
SmolVM instead of being inferred from the image manifest.

The collector also previously converted every `/proc/PID/io` read failure into zero.
On a host without foreign-process ptrace access this disabled I/O activation
indefinitely and silently. Procfs coverage now remains explicit through aggregation:
partial rates are lower bounds that may prove activation, but cannot prove safe release.
`resman-4pw.29` applies the same coverage contract to true block IOPS. This deliberately
means that continuous eligible-user churn can prolong active I/O limits: release is a
global decision and cannot be proved while any eligible user's first baseline is still
warming.

*Findings: resman-4pw.14, resman-4pw.23, resman-4pw.29, resman-4pw.46*

## Rule 13 — Shipped operational assets track runtime defaults **[checkable]**

Anything an operator can copy and run — scrape configs, alert rules, dashboards, TLS
scripts, Dockerfiles, unit files, the man page — is part of the product.

- A change to a default (port, namespace, path, metric name) **MUST** update every
  shipped asset in the same change.
- Defaults **SHOULD** be derived from a single documented source rather than retyped.
- Shipped YAML **SHOULD** be validated by a reproducible check (`promtool check rules`,
  `promtool check config`).
- Renames **MUST** be swept across `docs/`, `packaging/`, `scripts/`, `README.md`, and
  `CONTRIBUTING.md`, not just the file that prompted the rename. Historical changelog
  entries are the one exception: they record what was true then and stay untouched.

**Why.** Before `resman-4pw.13`, the project had been renamed from cpu-manager to
resman and the exporter port moved to 1974, while `cpu_manager_*` metric names still
appeared in `docs/alerting-rules.yml`, `docs/prometheus-queries.md`, the Grafana guides
and `docs/TECHNICAL-SPECIFICATION.md`, and `9100/9101` still appeared in
`docs/prometheus.yml`, `docs/generate-tls-certs.sh`, `docs/TLS-CONFIGURATION.md`,
`CONTRIBUTING.md` and — worst, because it was shipped rather than documentation —
`packaging/docker/Dockerfile` (`EXPOSE 9101`). Copying any of them produced a monitoring
setup that scraped nothing.

The sweep also exposed what a rename hides: three of the shipped alert expressions had
never been able to fire. Two named metrics that no version of the exporter ever
published, and one tested `changes(...) == -1`, which is unsatisfiable because
`changes()` is never negative. A stale asset is not only stale — it is unverified.

`resman-4pw.48` applies the same rule to filesystem layout: runtime defaults live in
authoritative constants, package payloads assert exact paths and modes, and a
repository-wide check permits legacy paths only at explicit startup-rejection and
operator-recovery boundaries.

`resman-4pw.63` applies it to the public configuration contract. The complete key
inventory is generated from `Config`, `DefaultConfig`, and the lifecycle table;
the copyable example and focused operator documentation are mechanically checked
against it. Remote wildcard binds remain explicit, non-default security decisions.

*Findings: resman-4pw.13, resman-4pw.48, resman-4pw.63*

## Rule 14 — Files written by resman are as restrictive as what they contain

- Configuration can contain secrets (`MCP_AUTH_TOKEN`, password and JWT secret file
  paths). Any file derived from it — temporary file, backup, export — **MUST NOT** be
  more permissive than its source.
- Atomic replacement **MUST** inspect the original path without following symbolic
  links, reject a link explicitly, and create the replacement with the regular file's
  mode and owner; when no prior file exists, default to a restrictive mode, never
  `0644`.
- Ownership preservation is fail-closed. Its error **MUST** name the required owner and
  tell the operator how to make the replacement possible without weakening permissions.
- Backup retention **MUST** be bounded or explicitly disabled. Unbounded timestamped
  backups turn one leak into a permanent archive of leaks.
- Failure paths **MUST NOT** leave readable residue containing secrets.
- A file-backed SQLite store **MUST** establish a process-owned mode `0700`
  parent before opening SQLite. The database and any pre-existing WAL/SHM
  sidecars **MUST** be regular, non-symlink files owned by the same process UID
  with mode `0600`; the ancestor chain **MUST NOT** be replaceable by an
  untrusted owner, group, or other user. Relying on the process umask or a
  check-then-open race is forbidden.
- After SQLite opens a store, permission checks **MUST NOT** open and close an
  ordinary descriptor for its database or sidecars: POSIX close releases locks
  held by SQLite through other descriptors in the same process (`resman-k8u`).
  Use pinned `O_PATH` metadata descriptors for permission normalization, and
  prove with a separate read-write SQLite client that live WAL/SHM identities
  and newly committed rows remain visible before the writer closes.
- If an atomic rollback cannot restore a known readable state, persistence **MUST**
  enter an explicit unusable state and reject later writes until operator recovery and
  restart. Logging possible disk/runtime divergence without enforcing that boundary is
  not recovery.
- Durability (`fsync` of file and parent directory) **MUST** be a documented, tested
  decision, not an accident of ordering.
- External-property ownership that must survive daemon or unit lifetime **MUST** use
  a secure write-ahead journal. Persist ownership before mutation, acknowledge success
  only after verified durable publication, and never reconstruct ownership from a
  filename or current value that an operator could have produced independently.
- A kernel pseudo-file write used to complete restoration of an external-property
  lease **MUST** be narrower than the leased property itself: one typed adapter
  operation, one documented kernel removal token, secure component-wise opens,
  exact identity and value comparison immediately before mutation, post-readback,
  and durable idempotent recovery. It **MUST NOT** become a reusable filesystem or
  cgroup mutation helper.

**Why.** Before `resman-4pw.5`, `config/config.go` wrote both the timestamped backup
and the temporary file with mode `0644` before renaming, with no inspection of the
original file's permissions and no retention limit. A config readable only by root
produced world-readable copies of itself, one per change, forever. The remediation
uses one rolling backup, preserves source metadata, defaults new files to `0600`, and
syncs both file data and the parent directory. `resman-4pw.26` rejects managed
configuration symlinks, makes ownership failures actionable, and makes any remaining
runtime/disk divergence explicit while blocking later writes until recovery.
The packaged configuration is installed as root-owned `0600` in a private directory.
The installer grants the report user traversal only on `/etc/resman` and read access
to its own TLS material. The main configuration remains accessible only to root
before it can acquire an MCP token. `resman-4pw.66` applies the same boundary to
SQLite history: a private parent protects sidecars before SQLite-created modes are
normalized, while unsafe pre-existing directories and files are rejected with an
explicit ownership and permission remedy.
`resman-nq6.40.10` adds the sole kernel pseudo-file exception: systemd 252 clears its
`IODeviceWeight` list but does not remove the live keyed override, while cgroup v2
requires `MAJ:MIN default`. The write-ahead reset tuple and exact architecture gate
keep that compatibility repair inside the existing ownership transaction.

*Findings: resman-4pw.5, resman-4pw.26, resman-4pw.48, resman-4pw.66, resman-nq6.13*

---

# Part IV — Engineering practice

## Rule 15 — Lock discipline

- Independent state gets an independent mutex. Do not funnel unrelated state through
  one manager-wide lock — it converts a correctness problem into a latency problem and
  back again.
- **MUST NOT** call into another component, run I/O, or invoke a callback while holding
  a lock.
- Copy what you need out from under the lock, release, then act. The existing
  `m.mu.RLock()` / copy / `m.mu.RUnlock()` pattern in `state/` is the reference.
- Operations that require ordering across I/O **MUST** use an explicit operation gate,
  not a state mutex. The maintained whole-tree classification is
  [`LOCK-BOUNDARY-INVENTORY.md`](LOCK-BOUNDARY-INVENTORY.md); adding a mutex or gate
  requires updating that inventory in the same change.
- Any change to shared state **MUST** be validated with `go test -race ./...`, and
  repeated runs (`-count=20`) for anything touching goroutine lifecycle.

**Why.** Rotation deadlocks and username-cache races in `logging/` and `metrics/` were
each caused by a shared lock held across a call into another component. Configuration
persistence originally held the live configuration write lock across directory scans
and durability syncs, blocking control-cycle getters behind storage latency. A later
detached snapshot removed that hot-path lock but left file transactions unserialized
across reload epochs; `resman-4pw.21` separates the lock and transaction contracts.
These defects are cheap to prevent and expensive to find.

## Rule 16 — Tests encode the contract, not the implementation

- Every semantic fix **MUST** ship a table-driven test that would have failed before it.
  "Verified manually" does not close a behavioural issue.
- The test **MUST** cover the **boundary the change crosses**, not only the unit it
  edits. See Rule 18: a commit can add hundreds of lines of correct unit tests and still
  ship a regression across the contract it moved.
- Empty/zero/disabled inputs (`""`, `0`, `max`, empty list) **MUST** be explicit rows in
  the table, not implicit paths.
- Cross-package contracts — eligibility, membership reconciliation, reload
  acknowledgement, MCP status, Prometheus outcomes, database failure — belong in the
  **functional harness** (`resman-4pw.16.1`): a disposable SmolVM guest running systemd
  as PID 1 with writable cgroup v2, isolated config, database, ports, and artifacts.
  Every cgroup mutation stays inside the guest.
- A failed environment preflight (`smolvm --version`, `/dev/kvm` readable and writable,
  cgroup v2 and the required controllers present in the guest) is a **skip or a blocked
  result — never evidence that resman passed**. Host capability requirements are
  explicit skips, never silent passes. Invoke KVM-dependent commands through `sg kvm`
  when the login shell does not yet expose the group; group membership alone cannot
  substitute for a missing `/dev/kvm`.
- Functional evidence **MUST** record the SmolVM version, guest image identity, kernel,
  cgroup mount and controllers, CPU/RAM allocation, and the exact command run.
- A real-host functional runner **MUST** own the full lifetime of its remote scenario.
  Interrupting the local runner must synchronously stop and drain that run before its
  bundle is removed, and a host with another active or stale run bundle **MUST** return
  a blocked result before any host state is snapshotted or changed.
- New or modified packages **SHOULD** move coverage up, never down. Current floors, for
  reference (2026-08-21): `internal/app` 16.1%, `mcp` 29.6%, `cgroup` 42.7%,
  `config` 55.7%, `metrics` 57.2%, `database` 62.1%, `logging` 62.9%, `state` 66.6%,
  `reloader` 91.9%.

**Why (remote ownership).** Before `resman-ej0.6`, terminating the local SSH driver
left the remote scenario running. A second run could then snapshot the first run's
temporary configuration as its baseline and later restore that configuration over the
real baseline. Run-scoped remote termination and exclusive host ownership prevent the
overlap instead of relying on the existing pollution guard to detect it afterwards.

*Findings: resman-4pw.16, resman-4pw.16.1, resman-4pw.16.2, resman-ej0.6*

## Rule 17 — One language: English

- New comments, identifiers, log messages, and documentation **MUST** be in English.
- When you touch a function whose comments are in Italian, translate that function's
  comments as part of the change, and give touched exported declarations godoc-form
  English comments. Translation **MUST NOT** change behaviour.
- Existing non-English documents are a transitional exception: a small corrective edit
  **MUST** follow the document's current language, while adding a new section or
  materially extending its technical or operator contract **MUST** translate the whole
  document to English in the same change. A document **MUST NOT** be left with mixed
  languages.
- Whole-tree compliance is enforced by `resman-4pw.19`. Historical changelog entries
  remain unchanged because they record the language and terminology of their release.

**Why.** Several files (`state/control_cycle.go`, `config/config.go`) alternate between
Italian and English within a few lines, which makes grep-based review unreliable and
raises the cost of every external contribution.

*Finding: resman-4pw.19*

## Rule 18 — Fixing a defect

A fix is a change of contract. Treat it with the suspicion you would give a feature.

**18.1 — The regression test belongs to the boundary the fix crossed.**
If the change touches a function signature, an error-propagation path, a unit of
measure, a timing source, or the shape of persisted data, the test **MUST** exercise the
full path across that boundary — not the unit that was edited. Unit tests around the
changed code are necessary and not sufficient.

**18.2 — A constant borrowed from an unrelated contract is a defect.**
A threshold **MUST** derive from the contract it governs. A sampling staleness window
comes from the sampling cadence; a cache expiry comes from the cache. Reusing a
convenient neighbouring value couples two contracts that will diverge, and the coupling
is invisible at the call site. Background cleanup **MUST** honor the owning cache TTL
or the sampling stream's effective cadence; it **MUST NOT** impose an unrelated fixed
wall-clock lifetime.

**18.3 — Enforcement MUST NOT exceed the contract.**
Do not harden a promise the code does not keep. Do not validate a key that has no
runtime consumer, do not make a controller mandatory that enforcement does not use, and
do not tighten a check whose underlying behaviour is unimplemented. If tightening looks
right, implement the contract first — the tightening is the second commit, not the
first. Corollary: a correct hardening can surface a latent defect elsewhere, so a change
that makes a rule stricter **MUST** be checked against every consumer of the value it
constrains.

**18.4 — The third local remedy on one mechanism is a design signal.**
When you are about to extend a hand-maintained list, patch another consumer of a
stringly-typed contract, or repair one more key of a family, stop and replace the
mechanism instead. Two rounds of local repair on the same structure is the point at
which the structure is the defect.

**Why.** Commit `a52c77b` closed two `resman-ne0` findings and introduced two of this
epic's: it moved persistence to `WriteMetricsBatch` and changed error propagation to the
control cycle without a test on that boundary (`resman-4pw.11`), and it took
`2 × MetricsCacheTTL` as the staleness window for a new jiffy baseline
(`resman-4pw.15`). The commit carried roughly 255 lines of new unit tests and satisfied
Rule 16 as originally written. Separately, `ad6c0a0` strengthened validation of the
inert `CPU_QUOTA_LIMITED`, `ca2af8d` shipped a fatal `ExecStartPre` for the optional
`cpuset` controller, and `404e9f4` — a correct fail-safe change — exposed the latent
CPU-to-RAM/IO coupling behind `resman-4pw.1`. And `preserveRestartRequiredConfig` was
introduced by `04b7419`, extended by `76529bb`, and is now up for replacement in
`resman-4pw.9`. `resman-4pw.27` found the same timing-contract error one layer later:
the corrected CPU staleness window still selected its cadence from configured PSI
intent instead of the control loop's observed runtime mode. `resman-4pw.28` found the
corresponding release-timing boundary: an all-or-nothing release selected the older of
the CPU and RAM/I/O activation epochs, so the newest enforcement could bypass its
anti-flap hold. `resman-4pw.57` found the same contract violation in retention: a fixed
five-minute cleanup silently shortened both longer cache TTLs and active per-process
baselines whose legitimate sampling cadence reached or exceeded five minutes.

*Findings: resman-4pw.11, resman-4pw.15, resman-4pw.12, resman-4pw.14, resman-4pw.9,
resman-4pw.6, resman-4pw.27, resman-4pw.28, resman-4pw.57; historical provenance from epic
`resman-ne0`*

## Rule 19 — An anomaly is tracked or refuted, never documented

Most rules address the author of a change. This one addresses whoever reviews it.

**Every anomaly noticed during a review MUST end in one of three states:**

1. **Fixed** in the change under review.
2. **Filed** as an issue, with reproduction steps.
3. **Refuted** in writing, with the reason.

Writing it into a note, a code comment, or a document is **not** one of the three
states. A written note feels resolved, which is exactly why it is dangerous: it buys
the feeling of having handled something while leaving nothing that will ever force the
work.

- A note on an issue is admissible **only** when that issue is **open** and its
  acceptance criteria force the anomaly to be handled. A note on a closed issue is
  deferred forgetting with a timestamp.
- A refutation **MUST** say why the condition cannot occur. "Seems minor", "narrow",
  and "unlikely in practice" are estimates, not refutations. If the reason is a
  probability rather than a mechanism, the anomaly is filed, not refuted.
- **Follow the anomaly to its consequence before classifying it.** Ask what the failure
  disables, for how long, and who sees it. Severity is a property of the consequence,
  not of the symptom, and the two are routinely an order of magnitude apart.
- A review **MUST** close by stating, for each anomaly, which of the three states it
  reached. A review that raises nothing says so explicitly.

**Why.** The `resman-ne0` epic was closed issue by issue and the defect class survived;
the historical provenance recorded on eleven issues of `resman-4pw` is the evidence.
The rule exists because the same thing happened again during this epic, in miniature:
in the review of `resman-4pw.2` a permanently repeating error was classified as a
documentation gap, and one follow-up question showed it aborts the control cycle at
stage 6 of 11, disabling history recording, I/O remediation, pattern detection and PSI
boost reversion for as long as it lasts. It became `resman-4pw.31` only because someone
asked for clarification. The reviewer had already traced that pipeline behaviour in an
earlier review. Nothing was unknown; the anomaly simply was not followed to its
consequence.

*Findings: resman-4pw.31, resman-4pw.32, resman-4pw.33; historical provenance from
epic `resman-ne0`*

## Rule 20 — Observation cadence does not advance decision state

Metrics collection has two temporal contracts: observation keeps dashboards and MCP
current; decision sampling advances the baselines and smoothing used to apply or
release limits. They are not interchangeable.

With Prometheus enabled, the application schedules host observation at
`METRICS_REFRESH_INTERVAL` in both polling and PSI modes, including blackout.
Per-user series and SQLite history retain their decision-owned intervals: blackout
does not manufacture new decision samples or update their baselines.

- Observation-only refreshes and reads **MUST NOT** advance decision baselines, EMA,
  threshold trackers, cool-down state, or any other temporal enforcement input.
- Each sampling purpose **MUST** own its cache key and its complete temporal state. A
  sample cached for observation **MUST NOT** satisfy a decision read, and neither
  stream may share per-process baselines or smoothing state with the other.
- Host CPU attribution follows the same rule: control cycles **MUST** use an uncached,
  decision-owned `/proc/stat` baseline. `METRICS_CACHE_TTL` may reuse only the
  observation stream, and an unavailable baseline **MUST NOT** be represented as a
  measured zero.
- A control decision **MUST** consume one authoritative decision sample. It **MUST NOT**
  re-read the collector partway through the decision or stability evaluation.
- Tests **MUST** interleave zero, one, and multiple observation refreshes between equal
  decision samples and prove that the resulting decision input and outcome are equal.

**Why.** `resman-ne0.30` serialized concurrent process scans and stopped duplicate EMA
updates at cache expiry, but it left observation refresh and control cycles on the same
per-process baselines, fixed-alpha EMA, and cache entry. `METRICS_REFRESH_INTERVAL`
could therefore change enforcement while promising only fresher telemetry. The
contract chosen in `resman-4pw.8` gives observation and decision two complete temporal
streams and makes the control-cycle sample authoritative through the entire decision.
`resman-3vr` extended the same boundary to host `/proc/stat` after the observation
cache repeatedly reset decision attribution when its TTL exceeded the control cadence.

*Findings: resman-4pw.8, resman-3vr; historical provenance from resman-ne0.30*

## Rule 21 — Difference monotonic counters before aggregating dynamic identities

A cumulative counter is monotonic only for the identity that owns it. Process sets,
user sessions, and cgroup membership are dynamic and their aggregate is not monotonic.

- Rates over process counters **MUST** be calculated from deltas for the same PID and
  process start time, then aggregated. Differencing two per-user sums is forbidden.
- A counter reset **MUST** zero only the affected identity and dimension. It **MUST NOT**
  discard valid deltas from the user's other processes.
- PID reuse **MUST** establish a new baseline. A reused numeric PID cannot inherit the
  previous process's cumulative counters.
- Baselines for disappeared identities **MUST** be pruned after each completed scan.
  Background cleanup **MUST NOT** evict an active identity solely by a fixed wall-clock
  age unrelated to that sampling stream's effective cadence.
- An unavailable counter sample **MUST NOT** advance or preserve a baseline in a way
  that turns a later multi-interval delta into a one-interval rate.
- When enforcement moves a workload between kernel accounting identities, raw source
  and destination counters **MUST NOT** be differenced. The transition must either
  carry the final source delta into a logical cumulative counter with the destination's
  initial value as its new baseline, or report the interval as unavailable. It **MUST
  NOT** publish an artificial spike or zero-rate window.
- Tests for a movable accounting source **MUST** cover both directions of the placement
  transition while traffic continues.

**Why.** Before `resman-4pw.30`, resman summed cumulative `/proc/PID/io` counters per
user and then differenced consecutive user sums. When any process exited, its lifetime
counters disappeared from the sum; the aggregate fell and the monotonic guard returned
zero for the entire user even while surviving processes continued sustained I/O. The
remediation tracks PID plus start time, sums only per-process non-negative deltas, and
lets one process reset or disappear without erasing its peers' traffic. `resman-4pw.29`
applies the same rule to `io.stat`: observation and CPU-enforcement cgroups are distinct
kernel identities, so their raw counters are joined through an explicit logical ledger
rather than treated as one counter by name. `resman-4pw.57` removed the fixed
five-minute eviction of otherwise active PID baselines; completed scans already provide
the bounded identity-based pruning required by this rule.

*Findings: resman-4pw.29, resman-4pw.30, resman-4pw.57*

---

## Rule 22 — The daemon exports a client-neutral contract, not a console **[checkable]**

- ResMan **MUST** remain fully operable without an external operator console.
- Public configuration editing **MUST** remain daemon-owned: safe source reads,
  validation, NSS resolution, optimistic concurrency, atomic persistence,
  synchronous reload and terminal outcomes belong behind typed MCP operations.
- A client **MUST NOT** need to import the ResMan Go module or read daemon files.
  Versioned schemas and compatibility fixtures intended for independent clients
  **MUST** contain no daemon implementation logic and carry an explicit permissive
  licence.
- This repository **MUST NOT** contain a multi-host or configuration-editing console, a
  proprietary entitlement check or console-owned state. The only browser interface it
  may ship is the optional read-only report of the local host. That report **MUST** run
  outside the daemon process, **MUST NOT** expose any operation that changes
  configuration, limits or history, and **MUST** stay disabled on a fresh install.
  A single `resman` RPM or DEB delivers both executables. The daemon binary and
  the privileged container image **MUST NOT** contain an HTML template, browser
  asset or PAM dependency.
- The least-privilege editor credential **MUST** be distinct from the operator
  credential and guarded by a positive tool allowlist. It cannot acquire a future
  tool merely because that tool was registered.

**Why.** `resman-5nx` separated the GPL daemon from an independently packaged
operator application. Keeping policy authority in ResMan preserves one enforcement
contract, while keeping presentation, browser authentication and commercial
entitlements outside the daemon prevents the core daemon from becoming coupled
to one client or licence model. The local report is admitted because it only reads one
host's data from a separate process, so it takes no policy authority and
adds nothing to the daemon.

*Finding: resman-5nx*

---

## Definition of Done

A change is not done until every line is true:

- [ ] `make fmt`, `make lint`, `make test`, `go vet ./...`, `go test -race ./...` pass.

<!-- BEGIN VERSION PROGRESSION v:1 -->
The release identity is `MAJOR.MINOR.PATCH-RELEASE`. Choose its next value from
product impact, not from the mere existence of a branch:

- A new feature or intentional operational-contract change increments `MINOR`,
  resets `PATCH` to `0`, and sets `RELEASE` to `1` (`1.34.0-1` becomes
  `1.35.0-1`).
- A behavioral bug fix for an already produced release increments `PATCH` and
  sets `RELEASE` to `1` (`1.34.0-1` becomes `1.34.1-1`).
- A packaging-only rebuild, or a documentation/comment-only correction with no
  runtime or operator-contract effect, keeps `VERSION` and increments `RELEASE`
  exactly once (`1.34.0-1` becomes `1.34.0-2`).

If one release contains changes from more than one class, use the highest-impact
class. A branch name alone never determines the version.
<!-- END VERSION PROGRESSION v:1 -->

- [ ] Every newly produced RPM or DEB has a fresh package identity: for an unchanged
      `VERSION`, `RELEASE` is incremented by exactly one in both `Makefile` and the
      RPM spec (for example, `1.31.1-1` is followed by `1.31.1-2`). `RELEASE` returns
      to `1` only when `VERSION` changes, and the RPM and DEB identities agree.
- [ ] Backward compatibility is preserved and tested wherever reasonably possible;
      every unavoidable break records its rationale, affected versions, rejected
      alternatives, and actionable upgrade or reset path (Rule 1).
- [ ] No field carries more than one of eligibility / intent / observation (Rule 2).
- [ ] Per-resource policy lists used for their own resource; empty-list behaviour tested
      (Rule 3).
- [ ] Every configured dimension of a touched decision is evaluated (Rule 4).
- [ ] Every configuration key added has a runtime consumer, in this change (Rule 5).
- [ ] No new cross-package string-literal keys; metrics and status contracts kept
      distinct (Rule 6).
- [ ] Counters increment after success; every declared metric has a call site (Rule 7).
- [ ] External writes return errors; no unverified success log; failures above `Debug`
      (Rule 8).
- [ ] New config fields classified dynamic or restart-required in the authoritative
      place (Rule 9).
- [ ] No `time.Sleep` used as synchronisation (Rule 10).
- [ ] MCP stays latest-only and protocol-stateless; no session state, no fallback
      (Rule 11).
- [ ] Capability requirements match enabled features, and packaging agrees (Rule 12).
- [ ] Shipped assets updated for any changed default, name, path, or port (Rule 13).
- [ ] Files written by resman are no more permissive than their source; any kernel
      pseudo-file restoration is an exact, durable, mechanically pinned exception
      rather than a generic writer (Rule 14).
- [ ] Shared-state changes validated under `-race` (Rule 15).
- [ ] Table-driven test that fails without the change; functional evidence recorded if
      the harness was used (Rule 16).
- [ ] Comments, identifiers, logs, and documentation follow the language policy (Rule 17).
- [ ] If this is a fix: the boundary it crosses is tested, no threshold borrowed from an
      unrelated contract, no enforcement added ahead of the behaviour, and no third
      local remedy where the mechanism should be replaced (Rule 18).
- [ ] Every anomaly raised in review is fixed, filed, or refuted in writing — none left
      in a note (Rule 19).
- [ ] Observation refreshes cannot advance or populate decision temporal state, and
      each decision consumes one authoritative sample (Rule 20).
- [ ] Rates from cumulative counters are differenced at their stable identity before
      aggregation; resets, reuse, and disappearance are isolated (Rule 21).
- [ ] Public client contracts remain typed and client-neutral; no multi-host or
      configuration-editing console, proprietary check, or console-owned state entered
      the repository; the only browser interface is the separate read-only
      report of the local host, and no HTML template, browser asset or PAM dependency
      entered the daemon binary or the container image (Rule 22).
- [ ] Any operator-visible discontinuity introduced by this change has its entry in the
      upgrade notes, in this commit (Rule 1, `resman-4pw.32`).

---

## Mechanical checks

Rules marked **[checkable]** are meant to be enforced by tooling rather than by
reviewer memory. Run them locally with `make verify-contracts`. Pull requests, pushes
to `main`, and release tags all execute the same `make ci-quality` definition through
the reusable `.github/workflows/quality.yml` workflow.

The checker uses Go syntax trees for source contracts and invokes `promtool` for shipped
Prometheus files when the command is installed. A missing optional `promtool` emits a
visible warning without skipping the other checks. Narrow exceptions live in the
versioned allowlist files below `scripts/verify-contracts/`; stale allowlist entries
fail the check, and an entry classified as a known violation must name its open issue.
The obsolete product-name matcher is case-insensitive and recognizes `cpu` immediately
followed by `manager` or joined to it with spaces, underscores, or hyphens. Uppercase
configuration identifiers are not silently exempt: a historical key must have its own
narrow classification. Production Go identifiers, string literals, and comments are
scanned; the checker implementation and test fixtures are excluded structurally because
they must contain the rejected examples.
Matches remain in scope when the obsolete form is embedded in a longer identifier or
followed by an inflection in prose; prefixes and suffixes must not create an escape.
In a Git checkout, the scan is limited to paths present in the index, including staged
new files; ignored and untracked workspace notes are not shipped assets. In a source
archive without Git metadata, every file below the declared shipped paths is scanned.

| Check | Rule | Approach |
|---|---|---|
| Every `config:"X"` key has a consumer outside `config/`, and unknown keys are rejected at load | 1, 5 | AST field/accessor scan plus focused loader tests |
| No cross-package string-literal map keys for known contracts | 6 | AST scan of string map-index and composite-literal keys grouped by package |
| Every registered Prometheus metric has a production call site | 7 | AST scan of `metrics/prometheus.go` recorders vs callers |
| No `time.Sleep` in non-test files outside allowed backoff sites | 10 | AST scan with an explicit allowlist |
| Every production named struct declaring `sync.Mutex`, `sync.RWMutex`, or `operationgate.Gate` is recorded exactly once in the lock-boundary inventory | 15 | AST field/import scan matched to machine-readable inventory identifiers; test and generated files excluded; no call-graph proof |
| systemd-owned user slices are mutated only through the runtime-only D-Bus adapter, except for its exact durable `IODeviceWeight` `MAJ:MIN default` completion; other raw user-slice cgroup paths and general unit lifecycle methods are forbidden | 14, 15 | AST scan of production literals, client imports, raw D-Bus members, control-group-path consumers and mutation calls; the adapter permits read-only cgroup verification, its guarded unit-file cleanup and one pinned device-weight reset writer |
| PID relocation, origin/recovery state and the retired enforcement vocabulary cannot return | 3, 5, 16 | Repository-wide production-Go AST scan rejects direct, concatenated, variable-aliased and `fmt.Sprintf`-constructed `cgroup.procs` or `migration_enabled` strings plus the retired placement API identifiers |
| PAM, `html/template`, go-echarts, `internal/nodereport` and subpackages of `cmd/resman-report` are imported only below `cmd/resman-report` and `internal/nodereport`; those trees import from this module only `internal/reportapi`, `internal/nodereport`, `internal/tlsconfig`, `internal/httpsecurity` and `internal/sdnotify`; the last three and `internal/reportapi` import no package of this module | 22 | AST scan of direct imports in production Go files |
| One `resman` binary package includes both executables, PAM policies, the TLS helper and empty certificate directories. The container image build names no part of the report | 22 | `packaging/layout/verify-package-layout.sh` on every built package, in the Makefile and in the release workflow; Dockerfile test |
| go-sdk is at least v1.7.0; HTTP sets `Stateless: true`; no `MCPGODEBUG`, session storage, or pre-2026-07-28 revision | 11 | module and AST scan, with exact rejection literals allowlisted |
| Shipped assets contain no stale port/namespace | 13 | scan ports `9100`/`9101` and case-insensitive obsolete product/namespace forms in shipped assets and production Go identifiers/string literals/comments, excluding historical RPM `%changelog` entries and checker fixtures |
| Production comments, user-facing strings, build help, and current shipped documentation use English | 17 | conservative Italian-language lexical scan of production Go comments/string literals, the Makefile, and shipped assets, excluding test/checker fixtures and historical RPM/DEB changelogs |
| `promtool check rules` / `check config` on shipped YAML | 13 | invoke promtool when available, skip with a warning otherwise |
| Every tracked shell script is ShellCheck-clean at default severity | 13, 16 | discover `.sh` files and shell shebangs from the Git index; CI requires ShellCheck while local absence emits a warning |

Every failure reports `file:line` and exits non-zero. `KNOWN` lines remain successful
only because the named issue owns the violation; they are intentionally visible.

---

## Appendix — Rule to finding traceability

| Rule | Audit finding |
|---|---|
| 1. Compatibility by default; no silent breaks | epic `resman-4pw` policy; `resman-4pw.7`, `resman-4pw.12`; `resman-346` |
| 2. Eligibility / intent / observation | `resman-4pw.1`, `resman-4pw.6` |
| 3. Resource policy lists | `resman-4pw.1` |
| 4. All decision dimensions evaluated | `resman-4pw.4` |
| 5. No knob without effect | `resman-4pw.12` |
| 6. Typed contracts; metrics ≠ status | `resman-4pw.6` |
| 7. Counter semantics | `resman-4pw.10`, `resman-bdh.2` |
| 8. Truthful errors and logs | `resman-4pw.11`, `.60`, `.64` |
| 9. Configuration lifecycle | `resman-4pw.9` |
| 10. Acknowledge, never sleep | `resman-4pw.7`, `.58`, `resman-bdh.1` |
| 11. MCP latest-only and stateless | `resman-4pw.18` |
| 12. Capability requirements | `resman-4pw.14`, `.23`, `.46` |
| 13. Shipped assets | `resman-4pw.13`, `.48` |
| 14. On-disk file permissions | `resman-4pw.5`, `.26`, `.48`, `.66` |
| 15. Lock discipline | `resman-4pw.21`; prior race/deadlock fixes in `logging/`, `metrics/` |
| 16. Tests encode the contract | `resman-4pw.16`, `.16.1`, `.16.2` |
| 17. One language | `resman-4pw.19` |
| 18. Fixing a defect | `resman-4pw.11`, `.15`, `.12`, `.14`, `.9`, `.6`, `.27`, `.28`, `.57`; epic `resman-ne0` provenance |
| 19. Anomalies tracked or refuted | `resman-4pw.31`, `.32`, `.33`; epic `resman-ne0` provenance |
| 20. Observation cadence is decision-neutral | `resman-4pw.8`; `resman-ne0.30` provenance |
| 21. Difference before aggregating | `resman-4pw.30`, `.57` |
| 22. Client-neutral daemon boundary | `resman-5nx` |

Finding `resman-4pw.15` chose `POLLING_INTERVAL` as the normal host-CPU baseline
contract. Its rule-level provenance is recorded under Rule 18.2 because the defect was
borrowing staleness from the unrelated metrics-cache contract.

---

## See also

- `CONTRIBUTING.md` — process: branching, commits, pull requests, releases
- `docs/ARCHITECTURE.md` — component structure and control flow
- `docs/TECHNICAL-SPECIFICATION.md` — detailed component and configuration reference
- `docs/CGROUP-V2-TECHNICAL.md` — cgroup v2 behaviour
- `docs/MCP-README.md` — MCP server configuration and transports
- `AGENTS.md` / `CLAUDE.md` — instructions for AI coding agents working on this project
