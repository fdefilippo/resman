#!/bin/sh
# Debian guest from the Debian archive, as an installer would create it; the file system
# goes to standard output. The official container image is only the tool that builds it: that
# image has a policy-rc.d which forbids service actions in package scripts, so an upgrade
# there proves nothing.
set -eu
{
	apt-get -q update
	apt-get -q install -y --no-install-recommends mmdebstrap
	mmdebstrap --mode=root --variant=minbase \
		--include=acl,ca-certificates,curl,dbus,iproute2,libnss-sss,libpam-sss,openssl,passwd,procps,python3-minimal,sssd-ldap,sssd-tools,systemd-sysv,util-linux \
		bookworm /rootfs
	test ! -e /rootfs/usr/sbin/policy-rc.d
} >&2
tar -C /rootfs --numeric-owner --xattrs -cf - .
