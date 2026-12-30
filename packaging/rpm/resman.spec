# ResMan RPM spec file
# Build with: rpmbuild -ba resman.spec
#
# One package includes the daemon and the disabled node report.
# - Binary
# - Configuration file
# - systemd service
# - Man page
# - Documentation
# - TLS certificate generation script
# - Standalone SMTP sendmail helper

Name:    resman
Version: 1.51.0
Release: 1%{?dist}
Summary: Dynamic CPU, RAM and IO resource management tool using cgroups v2 with memory.high and io controller support

License: GPLv3 and MIT and BSD and ASL 2.0 and 0BSD
URL:     https://github.com/fdefilippo/resman
Source0: %{name}-%{version}.tar.gz

## Upgrade from cpu-manager-go
Obsoletes: cpu-manager-go < 1.16.5
Provides:  cpu-manager-go = %{version}

## Disable debug packages.
%define debug_package %{nil}

## Disable build_id
%define _build_id_links none

%if 0%{?rhel} == 8
%define __brp_mangle_shebangs /usr/bin/true
%endif

# Declare that the package contains a man page.
%global _has_manpage 1

# Enterprise Linux 8 does not yet package the Go version selected by go.mod.
# The release workflow supplies that exact compiler before invoking rpmbuild;
# reintroduce a golang BuildRequires when the distribution provides it.
BuildRequires:  systemd
BuildRequires:  groff-base
BuildRequires:  openssl
BuildRequires:  pam-devel
Requires:       systemd
Requires:       openssl
Requires:       coreutils
Requires:       pam
Requires:       acl
Requires:       hostname
Requires:       gawk
Requires(post): systemd
Obsoletes: resman-report < 1.45.0
Provides: resman-report = %{version}-%{release}

# Dipendenze cgroups
Requires(post): systemd-units
Requires(preun): systemd-units
Requires(postun): systemd-units

%description
Enterprise-grade CPU, RAM and IO resource observation and management tool with cgroups v2 support.
On systemd hosts the systemd-native adapter applies flat CPU Points in place,
preserving session ownership. RAM and I/O require complete resource authority.
v1.20.0: IO limits via cgroups v2 io controller.
v1.24.0: PSI event-driven control cycles, limit hook notifications and config reload hardening.
v1.24.1: cgroup lifecycle, hot reload and controller propagation fixes.
v1.24.2: full golangci-lint cleanup (errcheck, staticcheck, unused) and CI lint gate.
v1.25: architecture review remediation, dependency refresh and early systemd startup.
v1.25.1: fail-safe empty USER_INCLUDE_LIST semantics.
v1.30.0: audited enforcement semantics, secure persistence, stateless MCP and release gates.
v1.30.1: single-outcome configuration reload reporting without false error diagnostics.
v1.30.2: measured CPU-load attribution before suppressing enforcement.
v1.30.4: authoritative systemd readiness and isolated packaged-service validation.
v1.30.5: enforced ShellCheck coverage for every tracked shell script.
v1.30.7: truthful cgroup telemetry, checked I/O counters and bounded fuzz gates.
v1.30.8: PID-namespace-safe cgroup ingress with bounded skip telemetry.
v1.31.1: normalized CPU Points guarantees, class-priority lending and typed delivery history.
v1.32.0: systemd ownership preservation, public editor protocol and bounded hooks.
v1.34.0: authoritative in-place systemd enforcement without PID migration.
v1.34.1: reject ambiguous comma-bearing regex-list patterns.
v1.35.0: retire the non-systemd PID-relocation backend; systemd is the only enforcing authority.
v1.35.4: declare the capability-probe payload and distinguish probe startup failures.
v1.36.0: bound the packaged service privilege and filesystem surface.
v1.36.1: report observation-only enforcement intent separately from applied action.
v1.36.2: restore systemd-native enforcement on EL8 systemd 239 without ControlGroupId.
v1.36.3: materialize the I/O controller before probing io.max on systemd 239.
v1.36.4: verify direct and scaled BFQ weight representations without a vacuous probe.
v1.36.5: permit verified per-slice I/O controller materialization on systemd 239.
v1.36.6: permit systemd 239 to enable I/O through an unmaterialized slice ancestor.
v1.37.0: share one sample-scoped process-authority inventory across CPU, RAM and I/O.
v1.38.0: add capability-probed relative block-I/O weights with independent leases.
v1.39.0: let an operator declare observation where the cpu controller cannot be delegated.

Read /usr/share/doc/resman/UPGRADING.md before upgrading from 1.25.x through 1.50.0 to 1.51.0.

**IMPORTANT: CGO is required for this package**

CGO is enabled by default in this RPM and is required for:
- User name resolution via NSS (Name Service Switch)
- Support for LDAP, NIS, SSSD authentication backends
- Proper integration with system authentication services

Features:
- Dynamic systemd-native CPU limiting without PID migration
- Configurable activation/release thresholds
- Flat CPU Points with CPU_ROOT_POINTS=100 and aggregate best-effort scheduling
- RAM limiting with memory.high (soft) and memory.max (hard) limits
- Capability-probed relative per-slice I/O weights on explicit direct devices
- Graceful memory throttling before OOM killer (v1.19.0+)
- Block I/O limiting with io.max (bandwidth and IOPS) (v1.20.0+)
- Prometheus metrics export with comprehensive dashboard
- Per-user metrics: CPU%, Memory (bytes), Process count, memory.high breaches, IO read/write bytes and ops
- Systemd service integration with hardening
- Automatic configuration reload on file changes
- Detailed process logging with process name tracking
- Load average awareness (optional)
- Graceful shutdown with cleanup
- Complete man page documentation
- Unit tests for core packages
- MCP server for AI assistant integration (Model Context Protocol)
- Comprehensive CPU and memory reporting
- Server role identification for multi-server environments

MCP Server Features (v1.3+):
- MCP tools for status, reporting, configuration, enforcement, and metrics history
- Fixed resources and URI templates for data access
- Pre-built prompts for common queries
- HTTP and stdio transport support
- Hostname and server role in all metric outputs
- Comprehensive logging middleware

Current listener defaults:
- Renamed Prometheus variables for clarity (PROMETHEUS_METRICS_BIND_HOST/PORT)
- Default Prometheus port changed to 1974
- Default MCP port changed to 1969
- Prometheus and MCP bind to 127.0.0.1; remote exposure must be explicit
- Added SERVER_ROLE configuration for server identification
- Enhanced documentation with log level descriptions

The included read-only HTTPS report uses PAM. It remains disabled until
explicitly enabled. See resman-report(8).

%prep
%setup -q

%build
# Build del binario Go
export GO111MODULE=on
export GOFLAGS="-mod=mod"  # Use go.mod, don't try to update it
export CGO_ENABLED=1

# Refuse build caches below the unpacked source and isolate generated RPM
# content from the main module package walk.
GO=go PROJECT_ROOT="$(pwd)" ./scripts/prepare-go-worktree.sh

# Build binario principale
go build -v -ldflags="-s -w -X 'main.version=%{version}-%{release}'" -o %{name}

# Build the optional report. The PAM binding uses RTLD_NEXT, which glibc on Enterprise
# Linux 8 and 9 declares only for _GNU_SOURCE.
CGO_CFLAGS="${CGO_CFLAGS:--O2} -D_GNU_SOURCE" \
    go build -v -ldflags="-s -w" -o resman-report ./cmd/resman-report
sh packaging/report/collect-notices.sh third-party

# Prepare the man pages.
mkdir -p %{_builddir}/%{name}-%{version}/man
cp docs/resman.8 docs/resman-report.8 %{_builddir}/%{name}-%{version}/man/
gzip -9 %{_builddir}/%{name}-%{version}/man/resman.8 %{_builddir}/%{name}-%{version}/man/resman-report.8

%install
# Create package directories.
mkdir -p %{buildroot}/%{_bindir}
mkdir -p %{buildroot}/%{_sysconfdir}
mkdir -p %{buildroot}/%{_unitdir}
mkdir -p %{buildroot}/%{_sharedstatedir}/resman
mkdir -p %{buildroot}/%{_localstatedir}/log
mkdir -p %{buildroot}/%{_mandir}/man8
mkdir -p %{buildroot}/%{_docdir}/%{name}

# Install the binary.
install -m 755 %{name} %{buildroot}/%{_bindir}/%{name}

# Install the operator-authored configuration restrictively.
install -d -m 700 %{buildroot}/%{_sysconfdir}/resman
install -m 600 config/resman.conf.example %{buildroot}/%{_sysconfdir}/resman/resman.conf
install -m 600 config/cpu-points.map.example %{buildroot}/%{_sysconfdir}/resman/cpu-points.map
install -m 600 config/io-weights.map.example %{buildroot}/%{_sysconfdir}/resman/io-weights.map

# Install the systemd service.
install -m 644 packaging/systemd/resman.service %{buildroot}/%{_unitdir}/

# Install the man page.
install -m 644 %{_builddir}/%{name}-%{version}/man/resman.8.gz %{buildroot}/%{_mandir}/man8/

# Install additional documentation.
install -m 644 README.md %{buildroot}/%{_docdir}/%{name}/ 2>/dev/null || true
install -m 644 LICENSE %{buildroot}/%{_docdir}/%{name}/ 2>/dev/null || true
install -m 644 config/resman.conf.example %{buildroot}/%{_docdir}/%{name}/
install -m 644 config/cpu-points.map.example %{buildroot}/%{_docdir}/%{name}/
install -m 644 config/io-weights.map.example %{buildroot}/%{_docdir}/%{name}/
install -m 644 docs/CONFIGURATION.md %{buildroot}/%{_docdir}/%{name}/
install -m 644 docs/BLOCK-IOPS-SOURCE-DESIGN.md docs/IO-LIMITS.md %{buildroot}/%{_docdir}/%{name}/
install -m 644 docs/PREFLIGHT.md %{buildroot}/%{_docdir}/%{name}/
install -m 644 docs/UPGRADING.md %{buildroot}/%{_docdir}/%{name}/
install -m 644 docs/LIMIT-HOOKS.md %{buildroot}/%{_docdir}/%{name}/
install -m 644 docs/PRESSURE.md docs/METRICS-ROLLUPS.md docs/PROCESS-ACTIVITY.md %{buildroot}/%{_docdir}/%{name}/
install -m 644 docs/SYSTEMD-PROPERTY-LEASES.md %{buildroot}/%{_docdir}/%{name}/
install -m 644 docs/CPU-POINTS-OBSERVABILITY.md %{buildroot}/%{_docdir}/%{name}/
install -m 644 docs/IO-WEIGHTS.md %{buildroot}/%{_docdir}/%{name}/

# Install TLS and monitoring documentation.
install -m 644 docs/alerting-rules.yml %{buildroot}/%{_docdir}/%{name}/ 2>/dev/null || true
install -m 644 docs/dashboard-grafana-operations.json %{buildroot}/%{_docdir}/%{name}/ 2>/dev/null || true

# Install operator helper scripts and their documentation.
install -d -m 755 %{buildroot}/%{_docdir}/%{name}/scripts
install -m 755 docs/generate-tls-certs.sh %{buildroot}/%{_docdir}/%{name}/scripts/ 2>/dev/null || true
install -m 755 scripts/sendmail.sh %{buildroot}/%{_docdir}/%{name}/scripts/sendmail.sh
install -m 755 scripts/resman-sendmail-hook.sh %{buildroot}/%{_docdir}/%{name}/scripts/resman-sendmail-hook.sh
install -m 644 docs/scripts/README.md %{buildroot}/%{_docdir}/%{name}/scripts/README.md

# Install the syslog configuration.
install -d %{buildroot}%{_sysconfdir}/rsyslog.d
install -p -m 0644 packaging/syslog/resman.conf %{buildroot}%{_sysconfdir}/rsyslog.d/resman.conf

# Install the logrotate configuration.
install -d %{buildroot}%{_sysconfdir}/logrotate.d
install -p -m 0644 packaging/syslog/resman %{buildroot}%{_sysconfdir}/logrotate.d/resman

# Create the mutable-state directory restrictively.
install -d -m 700 %{buildroot}/%{_sharedstatedir}/resman

# Create the TLS certificate directory; the administrator populates it later.
install -d -m 700 %{buildroot}/%{_sysconfdir}/resman/tls

# Install the optional report.
install -m 755 resman-report %{buildroot}/%{_bindir}/resman-report
install -m 644 packaging/report/resman-report.service packaging/report/resman-report-auth.socket \
    packaging/report/resman-report-auth@.service %{buildroot}/%{_unitdir}/
install -D -m 644 packaging/report/resman-report.sysusers %{buildroot}%{_sysusersdir}/resman.conf
install -d %{buildroot}%{_sysconfdir}/pam.d
install -m 644 packaging/report/pam/el/resman-report %{buildroot}%{_sysconfdir}/pam.d/
install -d -m 700 %{buildroot}%{_sysconfdir}/resman/report %{buildroot}%{_sysconfdir}/resman/report/tls
install -D -m 755 packaging/report/setup-tls %{buildroot}%{_prefix}/lib/resman/setup-report-tls
install -m 644 %{_builddir}/%{name}-%{version}/man/resman-report.8.gz %{buildroot}/%{_mandir}/man8/
install -D -m 644 docs/NODE-REPORT.md %{buildroot}%{_docdir}/%{name}/NODE-REPORT.md

%pre
# The obsoleted package disables and stops the web service in its final preun.
# Remember enabled and running independently, only for this upgrade.
rm -f /run/resman-upgrade.enabled /run/resman-upgrade.active
if [ "$1" -gt 1 ] && [ -d /run/systemd/system ]; then
    if systemctl is-enabled --quiet resman-report.service; then
        touch /run/resman-upgrade.enabled
    fi
    if systemctl is-active --quiet resman-report.service; then
        touch /run/resman-upgrade.active
    fi
fi
# Pre-install script
if [ $1 -eq 1 ]; then
    # New installation.
    echo "Preparing for Resource Manager installation..."

    # Check for cgroups v2.
    if [ ! -f /sys/fs/cgroup/cgroup.controllers ]; then
        echo "WARNING: cgroups v2 not detected. Please enable with:"
        echo "  grubby --update-kernel=ALL --args='systemd.unified_cgroup_hierarchy=1 psi=1'"
        echo "  reboot"
    fi
fi

%post
# Post-install script
%systemd_post resman.service

# Enforce the package-owned directory contract across upgrades as well as fresh installs.
install -d -m 0700 -o root -g root /etc/resman /etc/resman/tls /var/lib/resman
systemd-sysusers resman.conf
/usr/lib/resman/setup-report-tls || echo "WARNING: check report TLS and ACLs before enabling the report." >&2

# Report legacy state without migrating or deleting operator data.
legacy_config_found=false
for legacy_path in /etc/resman.conf /etc/resman.conf.rpmsave /etc/resman.conf.backup /etc/resman.conf.tmp /etc/resman.conf.backup_*; do
    if [ -e "$legacy_path" ] || [ -L "$legacy_path" ]; then
        legacy_config_found=true
        break
    fi
done
if "$legacy_config_found"; then
    echo "WARNING: legacy configuration artifacts detected." >&2
    echo "Choose the authoritative authored contents from /etc/resman.conf or RPM-saved /etc/resman.conf.rpmsave, install them as a regular /etc/resman/resman.conf, and remove the legacy source files. Move any needed operator-managed /etc/resman.conf.backup_* copies to a protected archive outside the legacy path; securely remove generated or unneeded matching copies plus /etc/resman.conf.backup and /etc/resman.conf.tmp before restarting resman." >&2
fi
if [ -e /etc/resman/metrics.db ] || [ -L /etc/resman/metrics.db ]; then
    echo "WARNING: legacy metrics database detected at /etc/resman/metrics.db." >&2
    echo "Archive or delete it; resman will create the current schema at /var/lib/resman/metrics.db." >&2
fi

# Create a missing default log restrictively. On upgrades, preserve deliberate
# owner/group read-write access while removing execute and all access for others.
if [ -f /var/log/resman.log ] && [ ! -L /var/log/resman.log ]; then
    chmod a-x,o-rwx /var/log/resman.log
elif [ ! -e /var/log/resman.log ] && [ ! -L /var/log/resman.log ]; then
    install -m 0600 -o root -g root /dev/null /var/log/resman.log
fi

echo "Resource Manager installed successfully!"
echo ""
echo "Configuration file: /etc/resman/resman.conf"
echo "Log file: /var/log/resman.log"
echo "Service: systemctl start resman"
echo "Documentation: man resman"
echo ""
echo "Please review /etc/resman/resman.conf before starting the service."

%preun
# Pre-uninstall script
%systemd_preun resman.service resman-report-auth.socket resman-report.service

%postun
# Post-uninstall script
%systemd_postun_with_restart resman.service resman-report-auth.socket resman-report.service

# Update the man-page database.
%{_bindir}/mandb -q 2>/dev/null || true

%posttrans
if [ "$1" -gt 0 ] && [ -d /run/systemd/system ]; then
    systemctl daemon-reload || :
    if [ -f /run/resman-upgrade.enabled ]; then
        systemctl enable resman-report.service || :
    fi
    if [ -f /run/resman-upgrade.active ] && ! systemctl is-active --quiet resman-report.service; then
        systemctl --no-block start resman-report.service || :
    fi
    rm -f /run/resman-upgrade.enabled /run/resman-upgrade.active
fi

# RPM's mode verifier rejects any extended ACL. For the three ACL-bearing
# directories verify the mode, directory type and exact ACL together.
%verifyscript
verify_report_acl() {
    expected="user::rwx
user:resman:$3
group::---
mask::$3
other::---"
    if [ ! -d "$1" ] || [ -L "$1" ] || [ "$(stat -c %%a "$1")" != "$2" ] ||
        [ "$(getfacl -cpE "$1")" != "$expected" ]; then
        echo "Unexpected ResMan directory mode or ACL on $1" >&2
        exit 1
    fi
}
verify_report_acl /etc/resman 710 --x
verify_report_acl /etc/resman/report 750 r-x
verify_report_acl /etc/resman/report/tls 750 r-x

%files
%license LICENSE
%{_bindir}/%{name}
%verify(not mode) %dir %attr(0710,root,root) %{_sysconfdir}/resman
%config(noreplace) %attr(0600,root,root) %{_sysconfdir}/resman/resman.conf
%config(noreplace) %attr(0600,root,root) %{_sysconfdir}/resman/cpu-points.map
%config(noreplace) %attr(0600,root,root) %{_sysconfdir}/resman/io-weights.map
%{_unitdir}/resman.service
%{_mandir}/man8/resman.8.gz
%dir %attr(0700,root,root) %{_sharedstatedir}/resman
%dir %attr(0700,root,root) %{_sysconfdir}/resman/tls
%config(noreplace) %{_sysconfdir}/rsyslog.d/resman.conf
%config %{_sysconfdir}/logrotate.d/resman
%dir %{_docdir}/%{name}
%doc %{_docdir}/%{name}/README.md
%doc %{_docdir}/%{name}/LICENSE
%doc %{_docdir}/%{name}/resman.conf.example
%doc %{_docdir}/%{name}/cpu-points.map.example
%doc %{_docdir}/%{name}/io-weights.map.example
%doc %{_docdir}/%{name}/CONFIGURATION.md
%doc %{_docdir}/%{name}/BLOCK-IOPS-SOURCE-DESIGN.md
%doc %{_docdir}/%{name}/IO-LIMITS.md
%doc %{_docdir}/%{name}/PREFLIGHT.md
%doc %{_docdir}/%{name}/UPGRADING.md
%doc %{_docdir}/%{name}/LIMIT-HOOKS.md
%doc %{_docdir}/%{name}/PRESSURE.md
%doc %{_docdir}/%{name}/METRICS-ROLLUPS.md
%doc %{_docdir}/%{name}/PROCESS-ACTIVITY.md
%doc %{_docdir}/%{name}/SYSTEMD-PROPERTY-LEASES.md
%doc %{_docdir}/%{name}/CPU-POINTS-OBSERVABILITY.md
%doc %{_docdir}/%{name}/IO-WEIGHTS.md
%doc %{_docdir}/%{name}/alerting-rules.yml
%doc %{_docdir}/%{name}/dashboard-grafana-operations.json
%doc %{_docdir}/%{name}/scripts/

%license third-party
%{_bindir}/resman-report
%{_unitdir}/resman-report.service
%{_unitdir}/resman-report-auth.socket
%{_unitdir}/resman-report-auth@.service
%{_sysusersdir}/resman.conf
%config(noreplace) %{_sysconfdir}/pam.d/resman-report
%verify(not mode) %dir %attr(0750,root,root) %{_sysconfdir}/resman/report
%verify(not mode) %dir %attr(0750,root,root) %{_sysconfdir}/resman/report/tls
%dir %{_prefix}/lib/resman
%{_prefix}/lib/resman/setup-report-tls
%{_mandir}/man8/resman-report.8.gz
%doc %{_docdir}/%{name}/NODE-REPORT.md

%changelog
* Wed Dec 30 2026 Francesco Defilippo <francesco@defilippo.org> - 1.51.0-1
- Report: show the address of the project, a contact address and the licence on
  the sign-in page.

* Wed Dec 30 2026 Francesco Defilippo <francesco@defilippo.org> - 1.50.0-1
- Report: cover the page with a notice while the user waits for an answer, on the
  sign-in page too.

* Tue Dec 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.49.0-1
- Report: show the cause of degraded and failed control cycles, which the control
  history now records.

* Tue Dec 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.48.0-1
- Report: sort the users with a process now by every column.

* Tue Dec 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.47.4-1
- Report: the Decisions page and its CSV file list changes of state instead of every
  control cycle.

* Tue Dec 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.47.3-1
- Report sign-in: PAM verifies only the password, and NSS groups alone authorize.
- Access rules of SSSD without an entry for the report no longer refuse its users.
- Remove the PAM service resman-report-recheck.

* Tue Dec 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.47.2-1
- Add an offline HTTPS sign-in test with disposable PAM and NSS accounts.
- Keep report access checks and configuration unchanged from 1.47.1.

* Tue Dec 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.47.1-1
- Repair duplicate basic constraints in package-managed report certificates
- Include the primary NSS group once and log the stage of report access checks

* Tue Dec 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.47.0-1
- Bound PSI decision cadence, reduce procfs overhead and skip empty lease recovery

* Mon Dec 28 2026 Francesco Defilippo <francesco@defilippo.org> - 1.46.0-1
- Summarize control cycles at INFO and coalesce queued pressure events.

* Mon Dec 28 2026 Francesco Defilippo <francesco@defilippo.org> - 1.45.0-2
- Verify directory modes and report ACLs together during rpm verification.

* Mon Dec 28 2026 Francesco Defilippo <francesco@defilippo.org> - 1.45.0-1
- Include the disabled node report and migrate its TLS credentials.
- Grant the resman service user read-only access to the report key with ACLs.

* Sun Dec 27 2026 Francesco Defilippo <francesco@defilippo.org> - 1.44.1-1
- Reconcile newly eligible CPU, RAM and I/O workloads and retry pending restores.
- Release recovered limits before CPU reconciliation during blackout.
- Correct I/O intervals after failed scans, missing RAM capacity and threshold history on reload.
- Keep the decision I/O byte rates in Prometheus across observation refreshes.

* Sun Dec 27 2026 Francesco Defilippo <francesco@defilippo.org> - 1.44.0-1
- Add resman-report, an optional read-only web report of one host with PAM sign-in; disabled by default.
- Count the live threads of a process whose main thread has exited, and skip dead groups held by a tracer.
- Report unknown user memory as missing in the database, Prometheus and MCP.
- Require fresh stability in every limiting episode and check release pressure during active enforcement.
- Count per-user I/O growth in Prometheus by process lifetime.
- Keep a control cycle when a process exits while its UID is read.
- Update the systemd, D-Bus, SQLite, MCP, Prometheus and JSON Web Token libraries.

* Sat Dec 26 2026 Francesco Defilippo <francesco@defilippo.org> - 1.43.1-1
- Fix a crash in the first control cycle when ENABLE_PROMETHEUS is false, the default (since 1.43.0).
- Return active users in UID order from MCP tools, resources, reports and prompts.

* Mon Nov 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.43.0-1
- Ship certified block-IOPS bounds, coverage, source and freshness dashboards and alerts.
- Diagnose CPU activation from authoritative requested and verified plan state.
- Add application readiness with authenticated details and quiet liveness probes.
- Add read-only --check with shared configuration and policy validation.
- Bound HTTP deadlines while preserving MCP streaming and hash credential comparisons.
- Measure control stages and persist terminal decisions with compatible schema-11 migration.
- Export system PSI averages with availability/freshness and opt-in memory wakeups.
- Bound fresh process collection with four readers and shared verified stat reads.
- Track boot-scoped process identities and covered CPU/RAM activity through MCP and SQLite.
- Preserve raw metrics cadence and lifecycle acknowledgments after optional activity failures.
- Add selective HTTP hook retries with stable event identity and visible attempt outcomes.
- Compact expired raw observations into UTC-hour rollups with schema-12 migration.

* Mon Nov 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.42.0-1
- Restore IOPS decisions with certified per-device kernel bounds and explicit source capability.
- Preserve executable exclusions and restore owned enforcement on source integrity failure.
- Make PSI descriptor retirement, wake signals, component shutdown and logger publication safe under concurrency.
- Validate captured reload bytes and bind configuration/editor reads to non-symlink file descriptors.
- Preserve MCP source error causes and rely on the real Prometheus listener bind.
- Sync log rotation files and directory entries; document the minimal public HTTPS health route.
- Correct outer-quote parsing with explicit upgrade guidance for ambiguous historical values.
- Add a source-tree control-cycle log analyzer with compressed-input support.

* Thu Oct 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.41.4-1
- Scan user processes afresh for every control decision instead of reusing a sample for METRICS_CACHE_TTL
- Stop counting user slices without a delegated cpu controller as observation errors

* Thu Oct 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.41.3-1
- Dispatch limit hooks again when a user is newly limited
- Export memory.high breaches again and retire the never-written per-user cgroup gauges
- Resolve control cycle durations up to 600 s
- Count a failed CPU Points reload as one error

* Thu Oct 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.41.2-1
- Release CPU limits with a single systemd reload instead of one per user slice
- Clean the leases of departed user slices with a single systemd reload at runtime and at startup

* Thu Oct 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.41.1-1
- Let CPU authority scans and procfs collection tolerate ESRCH from a process that exits during the scan
- Identify control cycles with a per-run sequence instead of the start second
- Make ResMan the only rotator of LOG_FILE with LOG_MAX_BACKUPS compressed copies; rsyslog output moves to /var/log/resman-syslog.log
- Verify the CPU Points plan at most once per POLLING_INTERVAL while limits are active

* Thu Oct 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.41.0-1
- Compare CPU_THRESHOLD and CPU_RELEASE_THRESHOLD with the host share of eligible CPU instead of the per-core sum
- Log cpu_eligible_users_host_cpu_percent and print decision reasons as a share of the host
- Document that no automated container gate exists after the SmolVM relocation scenarios were retired

* Tue Oct 14 2026 Francesco Defilippo <francesco@defilippo.org> - 1.40.0-1
- Monitor every UID above SYSTEM_UID_MIN when SYSTEM_UID_MAX is unset instead of bounding UIDs by pid_max
- Stop startup with a retryable or permanent error when the systemd adapter cannot be opened, never observing silently
- Observe with reason systemd_runtime_unreachable where systemd is PID 1 but its runtime is not visible
- Reach systemd over /run/systemd/private at boot and probe startup capabilities on user.slice without transient units
- Protect realtime services named in REALTIME_PROTECTED_UNITS (default vcs.service) on kernels with realtime group scheduling

* Thu Oct 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.39.2-1
- Retain cpu-delegation evidence logs so a fresh checkout verifies its manifests

* Thu Oct 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.39.1-1
- Pin a golangci-lint that reads Go 1.27 export data so the release gate can run

* Thu Oct 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.39.0-1
- Add ENFORCEMENT_MODE so a host without cpu delegation can observe truthfully

* Wed Sep 16 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-10
- Migrate development schema 9 atomically before publishing BFQ qualification

* Wed Sep 16 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-9
- Harden weighted-I/O cleanup recovery and retained effect qualification

* Tue Sep 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-8
- Complete exact IODeviceWeight keyed cleanup after systemd D-Bus reset

* Tue Sep 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-7
- Drop vanished transient-probe leases after proving no runtime state remains

* Tue Sep 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-6
- Reconcile transient capability-probe leases only after their unit stops

* Tue Sep 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-5
- Rebuild the selector-replacement correction with the explicit EL9 identity

* Tue Sep 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-4
- Replace reduced weighted-I/O device sets through one ordered D-Bus mutation

* Tue Sep 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-3
- Preserve owned weighted-I/O leases across atomic device-selector changes

* Tue Sep 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-2
- Match effect-qualification coordinates against the running D-Bus Manager.Version value

* Tue Sep 15 2026 Francesco Defilippo <francesco@defilippo.org> - 1.38.0-1
- Add capability-probed relative block-I/O weights for user slices
- Keep weighted-I/O activation asynchronous and independent from hard I/O caps
- Migrate metrics schema 7 atomically to schema 9 with typed lifecycle and qualification provenance

* Mon Sep 14 2026 Francesco Defilippo <francesco@defilippo.org> - 1.37.0-1
- Share one frozen process-authority inventory across each decision sample.
- Preserve unchanged RAM/I/O targets across unrelated topology churn and persistence discovery failure.
- Preserve live unit, topology, lease, property and effective-kernel confirmation.
- Document polling and PSI convergence bounds for later process membership.

* Sat Sep 12 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.6-5
- Build and publish distinct RPMs for Enterprise Linux 8, 9, and 10.
- Verify each package identity and its distribution-specific glibc baseline.
- Require the complete six-RPM set before publishing a GitHub release.

* Sat Sep 12 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.6-4
- Pin the reviewed ShellCheck version in GitHub quality and release gates.
- Verify the downloaded analyzer against its published SHA-256 digest.
- Update golangci-lint for Go 1.27 compatibility in the shared quality gate.

* Fri Sep 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.6-3
- Document the qualified EL8 systemd 239 enforcement contract.
- Distinguish package ABI, EL8 runtime and newer-systemd evidence.

* Fri Sep 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.6-2
- Preserve the rejected duplicate 1.36.6-1 package identity.
- Rebuild the reviewed EL8 correction under a unique package release.

* Fri Sep 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.6-1
- Let systemd 239 enable I/O through an unmaterialized slice ancestor.
- Keep root capability checks and post-apply target readback fail-closed.

* Fri Sep 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.5-1
- Permit systemd 239 to materialize io.max on an authoritative user slice.
- Keep startup capability validation strict and require exact post-apply readback.

* Fri Sep 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.4-1
- Accept direct and scaled BFQ kernel representations for systemd I/O weights.
- Make the startup I/O probe distinguish every supported representation from baseline.

* Fri Sep 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.3-1
- Materialize the I/O controller before validating io.max on systemd 239.
- Preserve fail-closed startup when an enabled I/O interface is genuinely unavailable.

* Thu Sep 10 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.2-1
- Restore systemd-native enforcement on EL8 when systemd omits ControlGroupId.
- Prove native capability apply, readback and restoration before selecting enforcement.
- Report native observation and reconciliation failures as degraded outcomes.

* Thu Sep 10 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.1-1
- Report observation-only policy intent separately from acknowledged enforcement action.
- Publish the bounded action and block state consistently through logs, Prometheus and MCP.

* Wed Sep 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.36.0-1
- Bound the packaged service to the capabilities and filesystem paths its enabled features require.
- Document the inherited sandbox contract for limit hooks and preserve PSI trigger registration.
- Raise the build contract to Go 1.27.1 and refresh the reviewed dependency graph.

* Wed Sep 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.4-3
- Build packages from the frozen release revision without concurrent worktree changes.
- Preserve the rejected 1.35.4-2 source-drift artifact without overwriting it.

* Wed Sep 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.4-2
- Rebuild the RPM in the supported Enterprise Linux container environment.
- Preserve the rejected 1.35.4-1 workstation-built artifact without overwriting it.

* Wed Sep 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.4-1
- Declare coreutils as the packaged startup capability-probe dependency.
- Distinguish probe startup failures from missing controller interfaces.

* Wed Sep 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.3-5
- Restore the recovery fixture's external I/O weight before removing its runtime file.
- Preserve the failed 1.35.3-4 recovery evidence instead of rebuilding its package identity.

* Wed Sep 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.3-4
- Align recovery evidence with verified baseline programming before runtime-file reversion.
- Preserve the failed 1.35.3-3 recovery evidence instead of rebuilding its package identity.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.3-3
- Prevent the readiness-aware workload launcher from starting workers twice.
- Preserve the failed 1.35.3-2 field evidence instead of rebuilding its package identity.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.3-2
- Wait for every controlled-placement worker to install its CPU affinity before measurement.
- Preserve the failed 1.35.3-1 readiness-race evidence instead of rebuilding its package identity.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.3-1
- Probe native controller interfaces in the authoritative user.slice hierarchy.
- Preserve the failed 1.35.2-1 lifecycle evidence instead of rebuilding its package identity.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.2-1
- Verify enabled controllers through empty transient systemd slices before startup.
- Distinguish interfaces that systemd can materialize from properties the kernel cannot enforce.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.1-1
- Fail startup when an enabled systemd-native resource lacks a mandatory controller interface.
- Preserve the failed 1.35.0-6 SmolVM evidence instead of weakening the capability contract.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.0-6
- Remove retired cgroup ownership keys from the retained PSI real-kernel fixture.
- Preserve the failed release 5 matrix evidence instead of rebuilding its identity.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.0-5
- Wait for nested nspawn payload readiness in the native coverage fixture.
- Preserve the failed release 4 coverage evidence instead of rebuilding its identity.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.0-4
- Align the shared native acceptance fixture with metrics schema 7.
- Preserve the failed release 3 evidence instead of rebuilding its identity.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.0-3
- Remove the retired cgroup tracking path from package installation output and current documentation.
- Keep the schema 7 package acceptance correction introduced by release 2.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.0-2
- Align final package acceptance with the schema 6 to schema 7 reset contract.
- No daemon runtime or operator contract change.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.35.0-1
- BREAKING: retire all non-systemd PID relocation, origin tracking and recovery state.
- Keep hosts without authoritative systemd enforcement in explicit observation-only mode.
- Remove migration-only configuration, telemetry, MCP fields and functional claims.

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.34.1-1
- Reject comma-bearing regex patterns instead of silently changing their meaning
- Report the key, original value and comma-free rewrite remedy on every input path

* Tue Sep 08 2026 Francesco Defilippo <francesco@defilippo.org> - 1.34.0-1
- BREAKING: enforce CPU Points in place through authoritative systemd user slices
- Preserve session and service ownership without migrating workload processes
- Apply RAM and I/O only with complete per-resource authority and truthful coverage
- Recover exact systemd property ownership through a durable write-ahead journal
- Replace three-level lending telemetry with flat scheduling and delivery evidence

* Mon Sep 07 2026 Francesco Defilippo <francesco@defilippo.org> - 1.33.0-9
- Preserve nspawn session ownership across runtime-created subgroups

* Mon Sep 07 2026 Francesco Defilippo <francesco@defilippo.org> - 1.33.0-8
- Bound short CPU sampling uncertainty by instantaneous runnable capacity

* Mon Sep 07 2026 Francesco Defilippo <francesco@defilippo.org> - 1.33.0-7
- Wait for complete fixture identity documents before treating workloads as ready

* Mon Sep 07 2026 Francesco Defilippo <francesco@defilippo.org> - 1.33.0-6
- Reject package builds that cannot expand the required systemd scriptlet macros

* Mon Sep 07 2026 Francesco Defilippo <francesco@defilippo.org> - 1.33.0-5
- Measure per-node CPU counter timing and use a bilateral sampling contract

* Mon Sep 07 2026 Francesco Defilippo <francesco@defilippo.org> - 1.33.0-4
- Rebuild the unchanged native daemon with executable reconciliation acceptance
- Bound the final fixture session and guest workload cleanup

* Mon Sep 07 2026 Francesco Defilippo <francesco@defilippo.org> - 1.33.0-3
- Rebuild the unchanged native daemon for the corrected final-acceptance fixtures

* Mon Sep 07 2026 Francesco Defilippo <francesco@defilippo.org> - 1.33.0-2
- Preserve host observation during blackout and complete live per-device I/O restoration
- Treat shutdown cancellation as lifecycle completion without hiding independent failures
- Clarify scheduling-weight delivery and keep weighted I/O outside daemon policy
- Ship the revised native dashboard and scheduling-weight measurement guidance

* Mon Sep 07 2026 Francesco Defilippo <francesco@defilippo.org> - 1.33.0-1
- BREAKING: replace systemd observation-only containment with in-place user-slice enforcement
- BREAKING: flat work-conserving lending, CPU_ROOT_POINTS=100 and indirectly bounded excluded users
- BREAKING: reject old default-budget maps totaling 701-800 points; require explicit operator rebalance
- BREAKING: schema 6 requires history reset; replace domain/lending telemetry with flat coverage and delivery
- Enforce RAM and I/O only with complete authority; preserve CPU during typed resource refusals
- Persist property ownership and recover daemon/unit recreation and interrupted restoration
- Preserve SQLite WAL locks during permission checks and document read-only inspection
- Preserve operator files and ship the native upgrade, observation and lease-recovery references

* Thu Sep 03 2026 Francesco Defilippo <francesco@defilippo.org> - 1.32.0-2
- METRICS: preserve the last valid observation CPU gauge and expose bounded sample availability
- OBSERVABILITY: report observation-only enforcement refusal on every completed activation cycle
- TESTS: make systemd containment dispositions executable across retained and displaced scenarios
- TESTS: preserve genuine remote BLOCKED evidence separately from exclusion-lock contention

* Thu Sep 03 2026 Francesco Defilippo <francesco@defilippo.org> - 1.32.0-1
- BREAKING: preserve systemd workload ownership by making CPU, RAM and I/O policy observation-only on systemd hosts
- OBSERVABILITY: report ownership rejection, recovery and stranded-process lifecycle without claiming false enforcement
- MCP: expose least-privilege revision-bound configuration editing and an Apache-2.0 public wire contract
- HOOKS: bound script process groups, publish fixed event context and ship the no-argument email adapter
- SECURITY: read SMTP credentials from a protected netrc file without placing secrets in process arguments
- RELIABILITY: bound SMTP connection and transfer time and sample decision CPU capacity independently

* Wed Sep 02 2026 Francesco Defilippo <francesco@defilippo.org> - 1.31.1-2
- PACKAGING: ship the standalone sendmail helper and its operator guide in RPM and DEB packages

* Wed Sep 02 2026 Francesco Defilippo <francesco@defilippo.org> - 1.31.1-1
- BREAKING: replace core, raw-quota, pattern and PSI CPU controls with normalized CPU Points
- NEW: enforce one finite live-capacity parent with guaranteed and aggregate best-effort domains
- NEW: implement class-priority lending and preserve a secure strict CPU guarantee map
- RELOAD: reconcile main configuration and guarantee map as one confirmed policy epoch
- OBSERVABILITY: publish and persist schema-4 CPU Points delivery, lending, lifecycle and coverage
- COMPATIBILITY: reject removed CPU keys, remove action-cores metrics and require history reset
- DOCS: define migration arithmetic, measured delivery, RAM-transition and memory.high behavior
- RELOAD: expose bounded outcomes, suppress unchanged retry noise and report all removed keys
- SERVICE: separate the daemon shutdown deadline from MCP shutdown
- PACKAGING: remove the invalid logrotate postrotate hook
- CI: parse workflow failure controls structurally and fail closed

* Sun Aug 30 2026 Francesco Defilippo <francesco@defilippo.org> - 1.30.8-1
- FIX: prevent UID enforcement from acquiring nested PID namespace processes
- OBSERVABILITY: report bounded cgroup-ingress skips in logs and Prometheus

* Sat Aug 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.30.7-2
- CI: schedule weekly generated-input fuzzing with manual dispatch
- CI: retain fuzz logs, generated crashers and the Go fuzz cache on failure

* Sat Aug 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.30.7-1
- FIX: reject malformed cpu.max observations instead of exporting false zero values
- FIX: remove unavailable and stale cgroup-labelled Prometheus gauge series
- FIX: reject raw and logical block I/O counter overflow before wrap
- TEST: add bounded fuzz targets for parser and protocol boundaries

* Sat Aug 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.30.5-1
- CI: enforce ShellCheck across every tracked shell script
- CI: fail closed when ShellCheck is unavailable in pull-request or release gates

* Sat Aug 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.30.4-1
- FIX: notify systemd only after successful daemon bootstrap
- FIX: make systemctl start fail synchronously for permanent startup rejection
- TEST: quiesce packaged daemons before mutating restart-required configuration

* Sat Aug 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.30.2-1
- FIX: attribute system load before suppressing CPU enforcement
- FIX: preserve threshold-duration progress during temporary suppression
- FIX: report measured external-majority attribution honestly

* Sat Aug 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.30.1-1
- FIX: report each configuration reload outcome exactly once
- FIX: keep pure restart-required rejections at warning level
- FIX: preserve genuine failures joined with restart-required rejections

* Sat Aug 29 2026 Francesco Defilippo <francesco@defilippo.org> - 1.30.0-1
- FIX: separate CPU, RAM and I/O eligibility, enforcement and observation contracts
- FIX: reconcile active process membership and base IOPS decisions on block operations
- SECURITY: harden configuration, SQLite, logging, MCP TLS and runtime filesystem layout
- MCP: require stateless protocol revision 2026-07-28 with typed wire contracts
- TEST: add shared CI contract checks and disposable functional regression gates

* Sat Jul 25 2026 Francesco Defilippo <francesco@defilippo.org> - 1.25.1-1
- FIX: empty USER_INCLUDE_LIST keeps monitoring active but disables CPU limiting
- DOCS: clarify that USER_INCLUDE_LIST=.* enables all non-excluded users

* Sat Jul 25 2026 Francesco Defilippo <francesco@defilippo.org> - 1.25-1
- FIX: completed architecture review remediation across cgroup, state, metrics, database, config, logging and MCP
- BUILD: refreshed compatible Go dependencies and verified the dependency graph
- PACKAGING: merged cgroup controller setup into an early-boot resman.service ordered before Veritas and user sessions

* Sun May 31 2026 Francesco Defilippo <francesco@defilippo.org> - 1.24.2-1
- CLEANUP: resolved all golangci-lint findings (errcheck, staticcheck, ineffassign, unused)
- FIX: error returns now handled or explicitly ignored on resource cleanup paths
- FIX: config watcher Stop, PSI AddMonitor and Prometheus exporter Stop now log errors
- CHANGE: migrated to collectors.NewGoCollector/NewProcessCollector (deprecated APIs removed)
- REMOVE: dead MCP handlers superseded by richer inline tool handlers
- BUILD: 'make lint' is now a full regression gate (uncapped golangci-lint); added 'make lint-install'

* Thu May 14 2026 Francesco Defilippo <francesco@defilippo.org> - 1.24.1-1
- FIX: cgroup controller checks now use exact token matching
- FIX: users are marked limited only after process movement succeeds
- FIX: cgroup cleanup moves processes out before removing cgroups
- FIX: cgroup manager rejects hot reloads that require restart
- FIX: SIGHUP forces config reload
- FIX: username cache cleanup logging race

* Sun Apr 26 2026 Francesco Defilippo <francesco@defilippo.org> - 1.24.0-1
- NEW: PSI event-driven control cycles via poll() on cpu.pressure/io.pressure
- NEW: Event-driven mode reduces polling overhead when system is idle
- NEW: Config keys: PSI_EVENT_DRIVEN, PSI_CPU_STALL_THRESHOLD, PSI_IO_STALL_THRESHOLD
- NEW: Config keys: PSI_WINDOW_US, PSI_FALLBACK_INTERVAL
- FIX: Missing setConfigField cases for RAM, IO, pattern detection, timeout keys
- FIX: Env var loader now supports []string and float64 types
- FIX: getUsername() in state manager now delegates to metrics collector
- FIX: controlHist moved from package global to Manager struct field
- FIX: SafeConfigUpdate() now actually calls the update function
- FIX: WithField() now creates a new logger with context fields
- FIX: GetUserCgroupMetrics() logs errors instead of swallowing them

* Sat Apr 25 2026 Francesco Defilippo <francesco@defilippo.org> - 1.23.0-1
- NEW: Limit hook notifications on newly limited users
- NEW: Optional script execution via LIMIT_HOOK_SCRIPT
- NEW: Optional JSON webhook via LIMIT_HOOK_URL
- NEW: MCP_AUTH_TOKEN is available from the main configuration
- FIX: Polling interval reload now updates the main loop ticker
- FIX: Hardened config access during hot reload

* Thu Apr 09 2026 Francesco Defilippo <francesco@defilippo.org> - 1.21.0-1
- NEW: CPU average metrics (resman_user_cpu_usage_average_percent)
- NEW: CPU EMA metrics (resman_user_cpu_usage_ema_percent, α=0.3)
- FIX: CPU filtering now excludes processes not running for >= 60 seconds
- FIX: CPU floor (1%) applied at user level, not per-process
- FIX: IO metrics now work for ALL users including system users (mysql, www-data, etc.)
- FIX: State manager now correctly copies CPUUsageAverage and CPUUsageEMA fields
- Dashboard: Updated Grafana dashboard v2.1 with CPU average/EMA panels
- Updated man page to v1.21.0

* Wed Apr 01 2026 Francesco Defilippo <francesco@defilippo.org> - 1.20.1-1
- FIX: IO filtering now uses IOUserIncludeList/IOUserExcludeList (was using CPU lists)
- FIX: RAM and IO thresholds now participate in activate/deactivate decisions
- FIX: Removed unused UserMetrics fields (MemoryHighEvents, IO*)
- Refactor: Renamed isValidRAMQuota to isValidByteQuota
- Refactor: Standardized error handling (all at Warn level)
- Refactor: Removed is_limited label from per-user metrics (use resman_user_cpu_limited instead)
- Docs: Added docs/ARCHITECTURE.md
- Updated Grafana dashboard for new metric labels

* Wed Apr 01 2026 Francesco Defilippo <francesco@defilippo.org> - 1.20.0-1
- NEW: IO limits via cgroups v2 io controller
- New configuration parameters: IO_LIMIT_ENABLED, IO_READ_BPS, IO_WRITE_BPS, IO_READ_IOPS, IO_WRITE_IOPS
- IO limits apply throttling when exceeded (no process killing)
- New Prometheus metrics: resman_user_io_read/write_bytes/ops_total
- New cgroup manager functions:
  * ApplyIOLimit() - Apply IO bandwidth and IOPS limits
  * RemoveIOLimit() - Remove IO limits
  * GetIOStats() - Read aggregate IO statistics
- Updated documentation: docs/IO-LIMITS.md
- All tests passing, build verified with CGO_ENABLED=1

* Tue Mar 31 2026 Francesco Defilippo <francesco@defilippo.org> - 1.19.0-1
- NEW: memory.high soft limits for graceful memory management
- New configuration parameter RAM_HIGH_RATIO (default 0.8 = 80% of memory.max)
- When memory.high is exceeded: throttling + reclaim (no OOM killer)
- When memory.max is exceeded: OOM killer (hard limit)
- New Prometheus metric: resman_user_memory_high_breaches_total
- New cgroup manager functions:
  * ApplyRAMHigh() - Apply soft memory limit
  * ApplyRAMLimitWithHigh() - Apply both high and max limits
  * ApplyRAMLimitWithHighAndSwapDisabled() - Apply limits with swap disabled
  * RemoveRAMHigh() - Remove soft limit
  * GetMemoryHighEvents() - Count memory.high breaches
- Updated UserMetrics struct with MemoryHighEvents field
- Updated documentation:
  * CGROUP-V2-TECHNICAL.md with memory.high implementation details
  * resman.conf.example with RAM_HIGH_RATIO examples
  * Man page updated to v1.19.0
- All tests passing, build verified with CGO_ENABLED=1

* Mon Mar 23 2026 Francesco Defilippo <francesco@defilippo.org> - 1.16.5-1
- Renamed project from cpu-manager-go to resman
- RPM package now replaces cpu-manager-go (Obsoletes)
- Updated man page to v1.16.5
- Updated all documentation references

* Sat Mar 21 2026 Francesco Defilippo <francesco@defilippo.org> - 1.16.4-1
- Added RAM limits support (memory.max cgroups v2)
- New configuration parameters:
  * RAM_LIMIT_ENABLED, RAM_THRESHOLD, RAM_RELEASE_THRESHOLD
  * RAM_QUOTA_LIMITED, RAM_QUOTA_PER_USER
  * RAM_USER_INCLUDE_LIST, RAM_USER_EXCLUDE_LIST
  * DISABLE_SWAP
- New Prometheus metrics:
  * cpu_manager_ram_total_usage_percent
  * cpu_manager_user_ram_usage_bytes
- RAM and CPU limits can be controlled independently

* Fri Mar 20 2026 Francesco Defilippo <francesco@defilippo.org> - 1.16.3-1
- Fixed cpu_manager_limits_activated_total counter (was stuck at 0)
- Fixed cpu_manager_limits_deactivated_total counter
- Verified cpu_manager_system_load_average is working correctly
- Log "Active users detected" only when user list changes (not every cycle)
- Reduced log verbosity: per-user CPU metrics now DEBUG level (was INFO)
- Log file size reduced by ~90-96%
- INFO level reserved for significant system events only
- Changed log format to compact username(uid)
- New formatActiveUsers() helper function
- More compact and easier to grep logs

* Fri Mar 13 2026 Francesco Defilippo <francesco@defilippo.org> - 1.16.2-1
- Critical bug fixes for shutdown and memory leaks
- Added metricsCollector.Stop() to prevent goroutine leak
- Added username cache cleanup to prevent memory leak
- Ensures all background goroutines stop gracefully

* Fri Mar 13 2026 Francesco Defilippo <francesco@defilippo.org> - 1.16.1-2
- Made username cache TTL configurable via USERNAME_CACHE_TTL
- Default TTL changed to 60 minutes (was 5 minutes)
- Added validation for USERNAME_CACHE_TTL (min 1 minute)
- New API functions: SetUsernameCacheTTL(), GetUsernameCacheTTL()

* Fri Mar 13 2026 Francesco Defilippo <francesco@defilippo.org> - 1.16.1-1
- Added username resolution cache with TTL
- Reduced LDAP/NIS lookups by 90%+ in multi-user environments
- Thread-safe implementation with RWMutex
- Automatic fallback to os/user.LookupId() on cache miss
- Significant performance improvement: 96% faster user resolution

* Fri Mar 13 2026 Francesco Defilippo <francesco@defilippo.org> - 1.16.0-1
- Added SQLite metrics database for historical data persistence
- New MCP tools for historical queries:
  * get_user_history: Historical CPU/RAM metrics per user with time filters
  * get_system_history: Historical system-wide metrics
  * get_user_summary: Aggregated statistics (avg/min/max) for users
  * get_database_info: Database status, size, and retention info
- Configurable data retention with automatic cleanup
- Asynchronous non-blocking writes for minimal performance impact
- New configuration variables:
  * METRICS_DB_ENABLED: Enable/disable database (default: false)
  * METRICS_DB_PATH: Database file path (default: /etc/resman/metrics.db)
  * METRICS_DB_RETENTION_DAYS: Data retention period (default: 30 days)
  * METRICS_DB_WRITE_INTERVAL: Write interval in seconds (default: 30)
- Added GetUIDFromUsername() for username resolution in MCP tools
- Updated documentation with METRICS-DATABASE.md guide
- Build requires sqlite-devel for CGO SQLite support

* Fri Mar 13 2026 Francesco Defilippo <francesco@defilippo.org> - 1.15.2-1
- Fixed Prometheus metrics cleanup for inactive users
- Automatic removal of stale metrics to prevent 'ghost' users
- Internal tracking of active users for accurate metric reporting

* Fri Mar 13 2026 Francesco Defilippo <francesco@defilippo.org> - 1.15.1-1
- Fixed release of inactive users from limited cgroup
- Users with CPU < 0.1% automatically released from limits
- Accurate cpu_manager_user_cpu_limited metrics

* Fri Mar 13 2026 Francesco Defilippo <francesco@defilippo.org> - 1.15.0-1
- Added CPU_THRESHOLD_DURATION for threshold time window
- Prevents limit activation for temporary CPU spikes
- Configurable delay (default 90s) before activating limits
- Backward compatible with CPU_THRESHOLD_DURATION=0

* Fri Mar 13 2026 Francesco Defilippo <francesco@defilippo.org> - 1.14.1-1
- Fixed CPU usage calculation with delta method
- Added per-process CPU time cache with automatic cleanup
- Resolved 'ghost' CPU usage values for non-existent users

* Fri Mar 13 2026 Francesco Defilippo <francesco@defilippo.org> - 1.14.0-1
- Made PROCESS_EXCLUDE_LIST configurable
- Removed hardcoded process list from config.go
- Default list reduced to 11 essential processes
- Full list available as commented example

* Thu Mar 12 2026 Francesco Defilippo <francesco@defilippo.org> - 1.12.0-1
- Added CPU_MANAGER_BLACKOUT configuration for blackout timeframes
- CPU Manager will not apply limits during configured blackout periods
- Crontab-like format: "days hours" (e.g., "1-5 08-18" for Mon-Fri, 8-18)
- Multiple timeframes supported (semicolon-separated)
- System timezone automatically used
- Hybrid logging: INFO for enter/exit blackout, DEBUG for cycle skips
- Blackout takes precedence over USER_INCLUDE_LIST and USER_EXCLUDE_LIST
- Updated man page with blackout documentation

* Thu Mar 12 2026 Francesco Defilippo <francesco@defilippo.org> - 1.11.0-1
- Renamed PROMETHEUS_HOST to PROMETHEUS_METRICS_BIND_HOST
- Renamed PROMETHEUS_PORT to PROMETHEUS_METRICS_BIND_PORT
- Default Prometheus port changed from 9101 to 1974
- Default bind address changed to 0.0.0.0 (all interfaces)
- Added SERVER_ROLE configuration for server identification
- Added server_role field to all MCP tool outputs
- Enhanced documentation with log level descriptions
- Backward compatibility maintained for old variable names
- Updated man page to v1.5

* Thu Mar 12 2026 Francesco Defilippo <francesco@defilippo.org> - 1.10.1-1
- Added periodic configuration check (every 30 seconds)
- Fixed config watcher not detecting changes from some text editors
- Improved logging for configuration reload events

* Thu Mar 12 2026 Francesco Defilippo <francesco@defilippo.org> - 1.10.0-1
- USER_EXCLUDE_LIST now supports regex patterns (like USER_INCLUDE_LIST)
- Multiple patterns supported (comma-separated)
- Pattern validation on configuration load
- Backward compatibility: exact username matches still work
- Updated documentation with regex examples

* Thu Mar 12 2026 Francesco Defilippo <francesco@defilippo.org> - 1.9.0-1
- Added USER_INCLUDE_LIST with regex support
- Filter users to include in monitoring using regex patterns
- Multiple patterns supported (comma-separated)
- Pattern validation on startup (error on invalid regex)
- Empty list = all users included (default behavior)
- Updated documentation and examples

* Wed Mar 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.8.0-1
- Renamed USER_WHITELIST to USER_EXCLUDE_LIST (breaking change)
- Behavior inverted: list now EXCLUDES users from limits
- Backward compatibility: USER_WHITELIST still works but deprecated
- Updated configuration examples and documentation

* Wed Mar 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.7.0-1
- Added process exclusion blacklist (automatic)
- System processes automatically excluded from CPU limits:
  * systemd, dbus-daemon, polkitd, NetworkManager
  * sshd, cron, rsyslogd, dockerd, containerd
  * nginx, apache2, mysqld, postgres, redis-server
  * And 40+ other infrastructure processes
- Users with only excluded processes are not limited
- Configurable via IsProcessExcluded() function

* Wed Mar 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.6.0-1
- Fixed USER_WHITELIST parsing (was not working correctly)
- USER_WHITELIST now correctly includes specified users
- Empty or commented whitelist = all users included
- Updated documentation with correct behavior

* Wed Mar 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.5.0-1
- Renamed PROMETHEUS_HOST to PROMETHEUS_METRICS_BIND_HOST
- Renamed PROMETHEUS_PORT to PROMETHEUS_METRICS_BIND_PORT
- Default Prometheus port changed from 9101 to 1974
- Default bind address changed to 0.0.0.0 (all interfaces)
- Added inline comment support in configuration parser
- Backward compatibility: old variable names still work

* Wed Mar 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.4.0-1
- Added SERVER_ROLE configuration variable
- Added server_role to MCP tool outputs (get_system_status, get_active_users,
  get_limits_status, get_configuration, get_cpu_report, get_mem_report)
- Updated documentation for multi-server environment identification

* Wed Mar 11 2026 Francesco Defilippo <francesco@defilippo.org> - 1.3.0-1
- Added get_cpu_report MCP tool for comprehensive CPU usage reports
- Added get_mem_report MCP tool for comprehensive memory usage reports
- Added hostname field to all MCP metric outputs
- Implemented HTTP logging middleware for MCP requests
- Fixed logger initialization to respect LOG_LEVEL from config
- All metric tools now include hostname for multi-server environments

* Tue Mar 10 2026 Francesco Defilippo <francesco@defilippo.org> - 1.2.0-1
- Added MCP server for AI assistant integration (Model Context Protocol)
- 11 MCP tools: get_system_status, get_user_metrics, get_active_users,
  get_limits_status, get_cgroup_info, get_configuration, get_control_history,
  activate_limits, deactivate_limits, get_cpu_report, get_mem_report
- 6 MCP resources for URI-based data access
- 3 pre-built prompts: system-health, user-analysis, troubleshooting
- HTTP and stdio transport support
- Comprehensive MCP documentation (MCP-README.md, MCP-BLUEPRINT.md)
- Updated README.md and CHANGELOG.md with MCP information

* Sun Feb 22 2026 Francesco Defilippo <francesco@defilippo.org> - 1.1.0-1
- Added TLS/HTTPS support for Prometheus metrics
- Added TLS certificate generation script (generate-tls-certs.sh)
- Added Basic Authentication support for Prometheus
- Added JWT (Bearer Token) authentication support
- Added per-user metrics: CPU%, Memory (bytes), Process count
- Updated Prometheus metrics documentation
- Added Grafana dashboard with multi-instance support
- Added comprehensive TLS configuration guide
- Added multi-instance monitoring guide
- Added Prometheus alerting rules
- Added Prometheus query examples
- Single RPM package with all components (no separate -doc package)
- Complete cgroups v2 CPU management
- Dynamic configuration reload
- Systemd service integration
- Comprehensive man page documentation

* Thu Jan 22 2026 Francesco Defilippo <francesco@defilippo.org> - 1.0.0-1
- Initial RPM release with man page support
- Complete cgroups v2 CPU management
- Prometheus metrics support
- Dynamic configuration reload
- Systemd service integration
- Comprehensive man page documentation
