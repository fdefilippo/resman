#!/bin/sh
set -eu

if [ "$#" -ne 5 ]; then
    echo "usage: $0 BINARY VERSION RELEASE ARCH PACKAGE_DIR" >&2
    exit 2
fi

binary=$1
version=$2
release=$3
arch=$4
package_dir=$5

script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
report_dir=$(CDPATH='' cd -- "$script_dir/.." && pwd)
project_dir=$(CDPATH='' cd -- "$report_dir/../.." && pwd)

# shellcheck source=packaging/deb/package-lib.sh
. "$project_dir/packaging/deb/package-lib.sh"

open_package "$binary" "$arch" "$package_dir"

doc_dir="$package_dir/usr/share/doc/resman-report"
install -d -m 0755 \
    "$package_dir/DEBIAN" \
    "$package_dir/etc/pam.d" \
    "$package_dir/etc/resman-report" \
    "$package_dir/usr/bin" \
    "$package_dir/usr/lib/systemd/system" \
    "$package_dir/usr/lib/sysusers.d" \
    "$doc_dir" \
    "$package_dir/usr/share/man/man8"
# postinst gives this directory to the group of the service.
install -d -m 0750 "$package_dir/etc/resman-report/tls"

install -m 0755 "$binary" "$package_dir/usr/bin/resman-report"
install -m 0644 \
    "$report_dir/resman-report.service" \
    "$report_dir/resman-report-auth.socket" \
    "$report_dir/resman-report-auth@.service" \
    "$package_dir/usr/lib/systemd/system/"
install -m 0644 "$report_dir/resman-report.sysusers" \
    "$package_dir/usr/lib/sysusers.d/resman-report.conf"
install -m 0644 \
    "$report_dir/pam/debian/resman-report" \
    "$report_dir/pam/debian/resman-report-recheck" \
    "$package_dir/etc/pam.d/"

install -m 0644 "$script_dir/copyright" "$doc_dir/copyright"
install -m 0644 "$project_dir/docs/NODE-REPORT.md" "$doc_dir/NODE-REPORT.md"
sh "$report_dir/collect-notices.sh" "$doc_dir/third-party"
install -m 0644 "$project_dir/docs/resman-report.8" "$package_dir/usr/share/man/man8/resman-report.8"
gzip -n -9 "$package_dir/usr/share/man/man8/resman-report.8"
# Both packages come from one source package and share its changelog.
install -m 0644 "$project_dir/packaging/deb/changelog" "$doc_dir/changelog.Debian"
gzip -n -9 "$doc_dir/changelog.Debian"

install -m 0644 "$script_dir/conffiles" "$package_dir/DEBIAN/conffiles"
install -m 0755 "$script_dir/postinst" "$script_dir/prerm" "$script_dir/postrm" "$package_dir/DEBIAN/"

depends=$(library_depends resman-report)
close_package "$script_dir/control.in" "$version-$release" "$arch" \
    "resman (= $version-$release), $depends, libpam-modules, libpam-runtime, systemd"
