#!/bin/sh
# Enterprise Linux guest: SSSD and the tools of the scenarios. The packages under test are
# installed later, inside the running guest.
set -eu
# One of the base images has /etc with mode 0775, which the daemon refuses. An installed
# system has 0755.
chmod 0755 /etc
dnf -q -y install acl hostname authselect ca-certificates glibc-langpack-en iproute openssl passwd \
	procps-ng python3 shadow-utils sssd-client sssd-ldap systemd util-linux
command -v curl || dnf -q -y install curl
dnf clean all
