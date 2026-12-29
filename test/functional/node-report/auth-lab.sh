#!/usr/bin/env bash
# The host builds a test executable. Only the container provisions accounts.
set -euo pipefail
cd "$(dirname "$0")/../../.."
scratch=$(mktemp -d "${TMPDIR:-/tmp}/resman-report-auth.XXXXXXXX")
trap 'rm -f -- "$scratch/report.test"; rmdir "$scratch"' EXIT

CGO_ENABLED=1 CGO_CFLAGS="${CGO_CFLAGS:--O2} -D_GNU_SOURCE" \
    "${GO:-go}" test -c -o "$scratch/report.test" ./cmd/resman-report
sudo podman run --pull=never --rm --network=none --pid=private \
    --volume "$scratch/report.test:/report.test:ro" \
    --volume "$PWD/packaging/report/pam/debian:/policies:ro" \
    --env RESMAN_REPORT_AUTH_LAB=1 -i docker.io/library/debian:13 /bin/sh -eu <<'GUEST'
test -f /run/.containerenv
test "$$" = 1
install -m 0644 /policies/resman-report /etc/pam.d/
# Account rules that deny everybody, as those of SSSD do for a service they do not name.
echo 'account required pam_deny.so' >> /etc/pam.d/resman-report
groupadd -g 950 resman
useradd -r -M -u 950 -g resman -s /usr/sbin/nologin resman
groupadd readers
groupadd auditors
useradd -M -g readers primary
useradd -M -G auditors secondary
useradd -M outsider
umask 077
head -c 24 /dev/urandom | base64 > /run/lab.secret
for user in primary secondary outsider; do
    printf '%s:%s\n' "$user" "$(cat /run/lab.secret)" | chpasswd
done
for user in primary secondary outsider; do
    getent initgroups "$user"
    id "$user"
done
umask 022
exec /report.test -test.run '^TestReportAuthLab$' -test.v -test.timeout 90s
GUEST
