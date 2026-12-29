#!/bin/sh
set -eu

if [ "$#" -ne 6 ]; then
    echo "usage: $0 BINARY VERSION RELEASE ARCH PACKAGE_DIR REPORT_BINARY" >&2
    exit 2
fi

binary=$1
version=$2
release=$3
arch=$4
package_dir=$5
report_binary=$6

script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
project_dir=$(CDPATH='' cd -- "$script_dir/../.." && pwd)

# shellcheck source=packaging/deb/package-lib.sh
. "$script_dir/package-lib.sh"

open_package "$binary" "$arch" "$package_dir"

install -d -m 0755 \
    "$package_dir/DEBIAN" \
    "$package_dir/etc/logrotate.d" \
    "$package_dir/etc/rsyslog.d" \
    "$package_dir/usr/bin" \
    "$package_dir/usr/lib/resman" \
    "$package_dir/usr/lib/systemd/system" \
    "$package_dir/usr/share/doc/resman" \
    "$package_dir/usr/share/doc/resman/scripts" \
    "$package_dir/usr/share/lintian/overrides" \
    "$package_dir/usr/share/man/man8"
install -d -m 0700 \
    "$package_dir/etc/resman" \
    "$package_dir/etc/resman/tls" \
    "$package_dir/var/lib/resman"

install -m 0755 "$binary" "$package_dir/usr/bin/resman"
install -m 0600 "$project_dir/config/resman.conf.example" "$package_dir/etc/resman/resman.conf"
install -m 0600 "$project_dir/config/cpu-points.map.example" "$package_dir/etc/resman/cpu-points.map"
install -m 0600 "$project_dir/config/io-weights.map.example" "$package_dir/etc/resman/io-weights.map"
install -m 0644 "$project_dir/packaging/systemd/resman.service" \
    "$package_dir/usr/lib/systemd/system/resman.service"
install -m 0644 "$project_dir/packaging/syslog/resman" \
    "$package_dir/etc/logrotate.d/resman"
install -m 0644 "$project_dir/packaging/syslog/resman.conf" \
    "$package_dir/etc/rsyslog.d/resman.conf"

install -m 0644 "$project_dir/README.md" "$package_dir/usr/share/doc/resman/README.md"
install -m 0644 "$project_dir/docs/PREFLIGHT.md" \
    "$package_dir/usr/share/doc/resman/PREFLIGHT.md"
install -m 0644 "$project_dir/docs/CONFIGURATION.md" \
    "$package_dir/usr/share/doc/resman/CONFIGURATION.md"
install -m 0644 "$project_dir/docs/BLOCK-IOPS-SOURCE-DESIGN.md" "$project_dir/docs/IO-LIMITS.md" "$package_dir/usr/share/doc/resman/"
install -m 0644 "$project_dir/docs/UPGRADING.md" \
    "$package_dir/usr/share/doc/resman/UPGRADING.md"
install -m 0644 "$project_dir/docs/LIMIT-HOOKS.md" \
    "$package_dir/usr/share/doc/resman/LIMIT-HOOKS.md"
install -m 0644 "$project_dir/docs/PRESSURE.md" "$project_dir/docs/METRICS-ROLLUPS.md" \
    "$project_dir/docs/PROCESS-ACTIVITY.md" "$package_dir/usr/share/doc/resman/"
install -m 0644 "$project_dir/docs/SYSTEMD-PROPERTY-LEASES.md" \
    "$package_dir/usr/share/doc/resman/SYSTEMD-PROPERTY-LEASES.md"
install -m 0644 "$project_dir/docs/CPU-POINTS-OBSERVABILITY.md" \
    "$package_dir/usr/share/doc/resman/CPU-POINTS-OBSERVABILITY.md"
install -m 0644 "$project_dir/docs/IO-WEIGHTS.md" \
    "$package_dir/usr/share/doc/resman/IO-WEIGHTS.md"
install -m 0644 "$script_dir/copyright" "$package_dir/usr/share/doc/resman/copyright"
install -m 0644 "$project_dir/docs/alerting-rules.yml" \
    "$package_dir/usr/share/doc/resman/alerting-rules.yml"
install -m 0644 "$project_dir/docs/dashboard-grafana-operations.json" \
    "$package_dir/usr/share/doc/resman/dashboard-grafana-operations.json"
install -m 0755 "$project_dir/scripts/sendmail.sh" \
    "$package_dir/usr/share/doc/resman/scripts/sendmail.sh"
install -m 0755 "$project_dir/scripts/resman-sendmail-hook.sh" \
    "$package_dir/usr/share/doc/resman/scripts/resman-sendmail-hook.sh"
install -m 0644 "$project_dir/docs/scripts/README.md" \
    "$package_dir/usr/share/doc/resman/scripts/README.md"
install -m 0755 "$project_dir/docs/generate-tls-certs.sh" \
    "$package_dir/usr/lib/resman/generate-tls-certs"
install -m 0644 "$script_dir/lintian-overrides" \
    "$package_dir/usr/share/lintian/overrides/resman"

install -m 0644 "$project_dir/docs/resman.8" "$package_dir/usr/share/man/man8/resman.8"
gzip -n -9 "$package_dir/usr/share/man/man8/resman.8"
install -m 0644 "$script_dir/changelog" "$package_dir/usr/share/doc/resman/changelog.Debian"
gzip -n -9 "$package_dir/usr/share/doc/resman/changelog.Debian"

install -m 0644 "$script_dir/conffiles" "$package_dir/DEBIAN/conffiles"
install -m 0755 "$script_dir/postinst" "$package_dir/DEBIAN/postinst"
install -m 0755 "$script_dir/prerm" "$package_dir/DEBIAN/prerm"
install -m 0755 "$script_dir/postrm" "$package_dir/DEBIAN/postrm"
install -m 0755 "$script_dir/preinst" "$package_dir/DEBIAN/preinst"

report_dir="$project_dir/packaging/report"
doc_dir="$package_dir/usr/share/doc/resman"
install -d -m 0755 "$package_dir/etc/pam.d" "$package_dir/usr/lib/sysusers.d"
install -d -m 0700 "$package_dir/etc/resman/report" "$package_dir/etc/resman/report/tls"
install -m 0755 "$report_dir/setup-tls" "$package_dir/usr/lib/resman/setup-report-tls"
install -m 0755 "$report_binary" "$package_dir/usr/bin/resman-report"
install -m 0644 \
    "$report_dir/resman-report.service" \
    "$report_dir/resman-report-auth.socket" \
    "$report_dir/resman-report-auth@.service" \
    "$package_dir/usr/lib/systemd/system/"
install -m 0644 "$report_dir/resman-report.sysusers" \
    "$package_dir/usr/lib/sysusers.d/resman.conf"
install -m 0644 "$report_dir/pam/debian/resman-report" "$package_dir/etc/pam.d/"

install -m 0644 "$project_dir/docs/NODE-REPORT.md" "$doc_dir/NODE-REPORT.md"
sh "$report_dir/collect-notices.sh" "$doc_dir/third-party"
install -m 0644 "$project_dir/docs/resman-report.8" "$package_dir/usr/share/man/man8/resman-report.8"
gzip -n -9 "$package_dir/usr/share/man/man8/resman-report.8"

depends=$(library_depends resman)
close_package "$script_dir/control.in" "$version-$release" "$arch" \
    "$depends, acl, coreutils, hostname, openssl, procps, libpam-modules, libpam-runtime, systemd"
