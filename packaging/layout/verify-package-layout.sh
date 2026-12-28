#!/bin/sh
set -eu

if [ "$#" -ne 1 ]; then
	echo "usage: $0 PACKAGE.deb|PACKAGE.rpm" >&2
	exit 2
fi

package=$1
if [ ! -f "$package" ]; then
	echo "package does not exist: $package" >&2
	exit 1
fi

assert_entry() {
	path=$1
	mode=$2
	owner=$3
	listing=$4
	if ! awk -F '\t' -v path="$path" -v mode="$mode" -v owner="$owner" \
		'$1 == path && $2 == mode && $3 == owner { found = 1 } END { exit !found }' "$listing"; then
		echo "package layout is missing: $path $mode $owner" >&2
		exit 1
	fi
}

assert_absent_path() {
	path=$1
	paths=$2
	if grep -Fqx -- "$path" "$paths"; then
		echo "package layout retained legacy path: $path" >&2
		exit 1
	fi
}

assert_absent_prefix() {
	prefix=$1
	paths=$2
	if grep -F -- "$prefix" "$paths" >/dev/null; then
		echo "package layout retained a legacy path beginning with: $prefix" >&2
		exit 1
	fi
}

listing=$(mktemp "${TMPDIR:-/tmp}/resman-package-layout.XXXXXX")
paths=$(mktemp "${TMPDIR:-/tmp}/resman-package-paths.XXXXXX")
trap 'rm -f -- "$listing" "$paths"' EXIT HUP INT TERM

case "$package" in
	*.deb)
		command -v dpkg-deb >/dev/null 2>&1 || {
			echo "dpkg-deb is required to verify a Debian package" >&2
			exit 1
		}
		dpkg-deb --contents "$package" |
			awk '{ path = $6; sub(/^\./, "", path); sub(/\/$/, "", path); print path "\t" $1 "\t" $2 }' >"$listing"
		dpkg-deb --fsys-tarfile "$package" |
			tar -tf - |
			awk '{ path = $0; sub(/^\./, "", path); sub(/\/$/, "", path); print path }' >"$paths"
		name=$(dpkg-deb --field "$package" Package)
		dependencies=$(dpkg-deb --field "$package" Pre-Depends Depends Recommends Suggests |
			sed 's/^[A-Za-z-]*: //' | tr ',|' '\n' | sed 's/^ *//; s/ *$//')
		config_mode=drwx------
		report_mode=drwx------
		notices=/usr/share/doc/resman/third-party
		;;
	*.rpm)
		command -v rpm >/dev/null 2>&1 || {
			echo "rpm is required to verify an RPM package" >&2
			exit 1
		}
		rpm --query --package \
			--queryformat '[%{FILENAMES}\t%{FILEMODES:perms}\t%{FILEUSERNAME}/%{FILEGROUPNAME}\n]' \
			"$package" >"$listing"
		cut -f 1 "$listing" >"$paths"
		name=$(rpm --query --package --queryformat '%{NAME}' "$package")
		dependencies=$(rpm --query --package --requires "$package")
		config_mode=drwx--x---
		report_mode=drwxr-x---
		notices=/usr/share/licenses/resman/third-party
		;;
	*)
		echo "unsupported package type: $package" >&2
		exit 2
		;;
esac

verify_resman() {
	assert_entry '/etc/resman' "$config_mode" 'root/root' "$listing"
	assert_entry '/etc/resman/resman.conf' '-rw-------' 'root/root' "$listing"
	assert_entry '/etc/resman/cpu-points.map' '-rw-------' 'root/root' "$listing"
	assert_entry '/etc/resman/io-weights.map' '-rw-------' 'root/root' "$listing"
	assert_entry '/etc/resman/tls' 'drwx------' 'root/root' "$listing"
	assert_entry '/var/lib/resman' 'drwx------' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/UPGRADING.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/PREFLIGHT.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/CONFIGURATION.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/LIMIT-HOOKS.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/PRESSURE.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/METRICS-ROLLUPS.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/PROCESS-ACTIVITY.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/SYSTEMD-PROPERTY-LEASES.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/CPU-POINTS-OBSERVABILITY.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/IO-WEIGHTS.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/scripts/sendmail.sh' '-rwxr-xr-x' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/scripts/resman-sendmail-hook.sh' '-rwxr-xr-x' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/scripts/README.md' '-rw-r--r--' 'root/root' "$listing"

	assert_absent_path '/etc/resman.conf' "$paths"
	assert_absent_path '/etc/resman.conf.rpmsave' "$paths"
	assert_absent_path '/etc/resman.conf.backup' "$paths"
	assert_absent_path '/etc/resman.conf.tmp' "$paths"
	assert_absent_prefix '/etc/resman.conf.backup_' "$paths"
	assert_absent_path '/etc/resman/metrics.db' "$paths"

	assert_absent_prefix '/etc/resman-report' "$paths"
	assert_absent_prefix '/run/resman-report' "$paths"
	assert_entry '/usr/bin/resman' '-rwxr-xr-x' 'root/root' "$listing"
	for dep in acl openssl; do
		if ! printf '%s\n' "$dependencies" | grep -Eq "^$dep( |$)"; then
			echo "missing report dependency: $dep" >&2
			exit 1
		fi
	done
}

verify_report() {
	assert_entry '/usr/bin/resman-report' '-rwxr-xr-x' 'root/root' "$listing"
	assert_entry '/usr/lib/systemd/system/resman-report.service' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/lib/systemd/system/resman-report-auth.socket' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/lib/systemd/system/resman-report-auth@.service' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/lib/sysusers.d/resman.conf' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/etc/pam.d/resman-report' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/etc/pam.d/resman-report-recheck' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/etc/resman/report' "$report_mode" 'root/root' "$listing"
	assert_entry '/etc/resman/report/tls' "$report_mode" 'root/root' "$listing"
	assert_absent_prefix '/etc/resman/report/tls/' "$paths"
	assert_entry '/usr/lib/resman/setup-report-tls' '-rwxr-xr-x' 'root/root' "$listing"
	assert_entry '/usr/share/man/man8/resman-report.8.gz' '-rw-r--r--' 'root/root' "$listing"
	assert_entry '/usr/share/doc/resman/NODE-REPORT.md' '-rw-r--r--' 'root/root' "$listing"
	assert_entry "$notices/assets/THIRD-PARTY.md" '-rw-r--r--' 'root/root' "$listing"
	assert_entry "$notices/assets/licenses/echarts-NOTICE.txt" '-rw-r--r--' 'root/root' "$listing"
}

case "$name" in
	resman) verify_resman; verify_report ;;
	*)
		echo "unknown package name: $name" >&2
		exit 1
		;;
esac

echo "package layout verified: $package"
