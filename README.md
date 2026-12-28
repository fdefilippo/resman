# ResMan

**Fair CPU, memory and I/O sharing for multi-user Linux hosts, enforced through
systemd and only when the host actually needs it.**

[![Continuous integration](https://github.com/fdefilippo/resman/actions/workflows/ci.yml/badge.svg)](https://github.com/fdefilippo/resman/actions/workflows/ci.yml)
[![Latest release](https://img.shields.io/github/v/release/fdefilippo/resman)](https://github.com/fdefilippo/resman/releases/latest)
[![License: GPL v3](https://img.shields.io/badge/license-GPLv3-blue.svg)](LICENSE)

ResMan is a daemon for shared Linux machines such as login and bastion hosts,
compute nodes, build servers and teaching labs, where one user's runaway job can
starve everyone else. It watches per-user CPU, memory and block-I/O usage. It steps
in only when the host is genuinely contended, gives every user a predictable share
through their own systemd slice, and steps back once the pressure is gone. Each
decision is measured, verified in the kernel and exported.

## Checking before startup

Run `resman --check --config /etc/resman/resman.conf` to validate the selected
configuration and inspect prerequisites without starting the daemon. See
[read-only preflight](docs/PREFLIGHT.md) for exit codes and unverified operational
boundaries, and [MCP readiness](docs/MCP-README.md#application-readiness) for probes.

## Why ResMan

- **Fair by contract.** CPU Points divide the host into 1000 points. A reserve stays
  outside `user.slice` for `system.slice`, root and every mapped user receive a
  relative entitlement, and anyone may borrow capacity nobody else is using.
- **Quiet until it matters.** CPU limits activate only after eligible users keep a
  configurable share of the host busy for a configurable time, and they are released
  after a measured cool-down. Optional PSI events wake the control loop as soon as
  the kernel reports real stall.
- **Native to systemd.** ResMan sets properties on the users' own systemd slices
  without moving processes or building a cgroup tree of its own, so sessions,
  services and rootless containers keep their structure. Without an authoritative
  systemd adapter it runs in `observation_only` and enforces nothing.
- **Safe across crashes.** Every systemd property ResMan changes is recorded in a
  write-ahead journal first. After a crash it finishes or reverts exactly what it
  recorded, and a change it cannot prove it owns is left in place and reported.
- **Honest memory and I/O limits.** RAM and hard I/O limits are applied only when the
  whole workload of a UID sits under its slice. Otherwise ResMan reports why it
  refused instead of claiming coverage it does not have.
- **Observable end to end.** Prometheus metrics, a Grafana dashboard, SQLite history
  and kernel read-back show what was configured, what was applied and what was
  delivered.
- **Readable in a browser.** The included `resman-report` service adds a read-only
  [web report](docs/NODE-REPORT.md) of one host for its administrators, who sign in with
  their system account.
- **Built for operations.** Hot-reloaded configuration, include and exclude filters,
  blackout windows, script and webhook notifications, RPM and DEB packages, and an
  [MCP server](docs/MCP-README.md#discovery-inventories) for AI assistants.

## How it works

```mermaid
flowchart LR
    S["Sample /proc, cgroups<br/>and PSI"] --> D{"Host<br/>contended?"}
    D -- no --> S
    D -- yes --> P["Plan CPU Points,<br/>RAM and I/O limits"]
    P --> J["Journal the change,<br/>apply it through systemd"]
    J --> V["Verify the kernel<br/>read-back"]
    V --> O["Export metrics<br/>and history"]
    O --> S
```

When CPU-eligible users cross the threshold, ResMan programs a finite CPU envelope
on `user.slice` and relative weights on every `user-UID.slice` through systemd's
D-Bus API. Root has its own `CPU_ROOT_POINTS` entitlement. Every value is confirmed
in the kernel before it counts as applied. When usage stays below the release
threshold, every slice returns to its recorded baseline. The result is a relative
share of delivered bandwidth, not cpuset isolation: weight and class changes take
effect in place, without moving processes. The
[architecture overview](docs/ARCHITECTURE.md) and the
[CPU Points observability guide](docs/CPU-POINTS-OBSERVABILITY.md) describe the
model in depth.

ResMan complements
[`systemd-oomd`](https://www.freedesktop.org/software/systemd/man/systemd-oomd.service.html):
`systemd-oomd` is the emergency response to severe memory pressure, while ResMan
governs ordinary contention and never chooses what to kill
([how they fit together](docs/ARCHITECTURE.md#relationship-with-systemd-oomd)).

## Web report

The included `resman-report` service shows one host in a browser: who uses the CPU and the
memory now and over time, which limits are in force, and why ResMan set or released them.
It is read-only. The administrators of the host sign in over HTTPS with their system
account, and only members of the groups that you name have access. Nothing is enabled by
the installation: the [web report guide](docs/NODE-REPORT.md#enable-it) has the steps.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/node-report-overview-dark.webp">
  <img src="docs/images/node-report-overview-light.webp" width="1280" alt="Overview page of the web report: host CPU and memory, users with active limits, a chart of the host CPU, a chart of the CPU by user, a table of the users in the last 24 hours, and the latest decisions with their reasons">
</picture>

<details>
<summary>The page of one user</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/node-report-user-dark.webp">
  <img src="docs/images/node-report-user-light.webp" width="1280" alt="Page of one user in the web report: CPU, memory and processes now, the state of each limit, the I/O of the running processes, averages of the last 24 hours, and charts of CPU, memory, processes and active limits">
</picture>

</details>

The host, the accounts and the figures in these pictures are invented.

## Quick start

Download the RPM for Enterprise Linux 8, 9 or 10, or the Debian/Ubuntu package, from
the [latest release](https://github.com/fdefilippo/resman/releases/latest) and
install it:

```bash
sudo dnf install ./resman-[0-9]*.rpm      # or: sudo apt install ./resman_*.deb
```

The package does not start the service. Make users eligible and, optionally, give
some of them a larger share:

```bash
# /etc/resman/resman.conf
USER_INCLUDE_LIST=.*          # every non-excluded user may be limited
CPU_THRESHOLD=75              # act when eligible users keep 75% of the host busy
CPU_THRESHOLD_DURATION=90     # ...for 90 seconds
ENABLE_PROMETHEUS=true        # metrics on localhost:1974
```

```ini
# /etc/resman/cpu-points.map
[resman-cpu-points-map-v1]
alice=300
john.smith=200
```

Then start ResMan and watch it work:

```bash
sudo systemctl enable --now resman
journalctl -u resman -f
curl -s http://localhost:1974/metrics | grep '^resman_'
```

Upgrading from an earlier release? Read the [upgrade guide](docs/UPGRADING.md) before
installing: it lists every breaking change since 1.25.x and the action each one
requires.

To compare CPU activation thresholds with the values recorded in current and rotated
logs, run the diagnostic helper from a source checkout. It reads
`/etc/resman/resman.conf` by default and accepts both plain and gzip-compressed logs:

```bash
scripts/analyze-control-cycles.sh --date 2026-10-21 /var/log/resman.log*
```

Use `--config FILE` when the logs and configuration were copied from another host.
The helper never substitutes repository defaults for a missing production
configuration; `--cpu-threshold` and `--release-threshold` provide explicit overrides.

## Requirements

- Linux 4.18 or later with the unified cgroup v2 hierarchy and systemd, including the
  systemd 239 of Enterprise Linux 8
- Root privileges for the service
- Optional: Pressure Stall Information for event-driven cycles, Prometheus and Grafana
- To build from source: Go 1.27.1+ with CGO enabled for NSS, LDAP and SSSD username
  resolution

Build, packaging and host preparation are covered in the
[installation guide](docs/INSTALLATION.md).

## Documentation

| Topic | Where |
|---|---|
| Build, install and host preparation | [`docs/INSTALLATION.md`](docs/INSTALLATION.md) |
| Every configuration key, default and reload rule | [`docs/CONFIGURATION.md`](docs/CONFIGURATION.md), `config/resman.conf.example` |
| Upgrading from 1.25.x or later | [`docs/UPGRADING.md`](docs/UPGRADING.md) |
| Operator reference | `man resman` |
| Architecture and control flow | [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md), [`docs/TECHNICAL-SPECIFICATION.md`](docs/TECHNICAL-SPECIFICATION.md) |
| CPU Points accounting and measurements | [`docs/CPU-POINTS-OBSERVABILITY.md`](docs/CPU-POINTS-OBSERVABILITY.md) |
| Memory and I/O limits, weighted I/O | [`docs/IO-LIMITS.md`](docs/IO-LIMITS.md), [`docs/IO-WEIGHTS.md`](docs/IO-WEIGHTS.md), [`docs/WIKI-MEMORY-HIGH.md`](docs/WIKI-MEMORY-HIGH.md) |
| Crash-safe systemd changes | [`docs/SYSTEMD-PROPERTY-LEASES.md`](docs/SYSTEMD-PROPERTY-LEASES.md) |
| Cgroup v2 capability contract | [`docs/CGROUP-V2-TECHNICAL.md`](docs/CGROUP-V2-TECHNICAL.md) |
| Optional web report of one host | [`docs/NODE-REPORT.md`](docs/NODE-REPORT.md), `man resman-report` |
| Metrics history database | [`docs/METRICS-DATABASE.md`](docs/METRICS-DATABASE.md) |
| Hourly trends with explicit sample coverage | [`docs/METRICS-ROLLUPS.md`](docs/METRICS-ROLLUPS.md) |
| Sampled process identity and activity coverage | [`docs/PROCESS-ACTIVITY.md`](docs/PROCESS-ACTIVITY.md) |
| System pressure and optional memory wakeups | [`docs/PRESSURE.md`](docs/PRESSURE.md) |
| Prometheus, Grafana and alerts | [`docs/GRAFANA-DASHBOARD-GUIDE.md`](docs/GRAFANA-DASHBOARD-GUIDE.md), [`docs/prometheus-queries.md`](docs/prometheus-queries.md), [`docs/alerting-rules.yml`](docs/alerting-rules.yml) |
| Monitoring many hosts | [`docs/MULTI-INSTANCE-MONITORING.md`](docs/MULTI-INSTANCE-MONITORING.md), [`docs/GRAFANA-MULTI-CLUSTER-GUIDE.md`](docs/GRAFANA-MULTI-CLUSTER-GUIDE.md) |
| TLS for the Prometheus endpoint | [`docs/TLS-CONFIGURATION.md`](docs/TLS-CONFIGURATION.md) |
| Limit notifications | [`docs/LIMIT-HOOKS.md`](docs/LIMIT-HOOKS.md) |
| MCP server, transports and TLS | [`docs/MCP-README.md`](docs/MCP-README.md) |
| LDAP and NIS usernames | [`docs/LDAP-USERNAME-RESOLUTION.md`](docs/LDAP-USERNAME-RESOLUTION.md) |
| Rootful Podman deployment | [`docs/CONTAINER.md`](docs/CONTAINER.md) |

## Contributing

Read [`CONTRIBUTING.md`](CONTRIBUTING.md) and the normative
[development guide](docs/DEVELOPMENT.md) before changing code.


## Operational observations

System PSI gauges show CPU, I/O and memory pressure with availability and sample age;
memory events can wake the existing control cycle when explicitly enabled. The
[pressure guide](docs/PRESSURE.md) explains the policy boundary. MCP process activity
uses actual boot/PID/kernel-start identity and separates runtime from covered CPU/RAM
intervals; missing samples and restart do not become continuous activity.

Terminal cycle history survives restart when the optional metrics database is enabled.
Expired raw observations compact into [UTC-hour trends](docs/METRICS-ROLLUPS.md) with
known/unknown counts and a separate longer retention window. MCP reports unavailable
persistence explicitly; see [history limits](docs/METRICS-DATABASE.md#terminal-control-history).
[HTTP notifications](docs/LIMIT-HOOKS.md) can opt into bounded transient retries,
sharing a stable event identity for receiver deduplication and exposing every attempt.

## License

Copyright (C) 2026 Francesco Defilippo. Released under the GNU General Public License
v3.0 or later. See [LICENSE](LICENSE).
