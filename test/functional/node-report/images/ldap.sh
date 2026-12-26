#!/bin/sh
# Directory server of the SSSD scenarios. ../ldap.sh starts it with a new certificate and a
# new password in every run.
set -eu
apt-get -q update
DEBIAN_FRONTEND=noninteractive apt-get -q install -y --no-install-recommends ldap-utils openssl slapd
