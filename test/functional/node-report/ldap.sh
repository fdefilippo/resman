#!/usr/bin/env bash
# Start the directory server of the SSSD scenarios. The password of the directory
# account comes on standard input; the certificate, which is public, goes to standard output.
set -Eeuo pipefail

name=ldap.qual.test
dir=/run/qual-ldap
install -d -m 0700 "$dir" "$dir/db"
umask 077
head -n 1 | tr -d '\n' >"$dir/password"
hash=$(slappasswd -h '{SSHA}' -T "$dir/password")
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=$name" -addext "subjectAltName=DNS:$name" \
	-keyout "$dir/server.key" -out "$dir/server.crt" 2>/dev/null

cat >"$dir/slapd.conf" <<CONF
include /etc/ldap/schema/core.schema
include /etc/ldap/schema/cosine.schema
include /etc/ldap/schema/nis.schema
modulepath /usr/lib/ldap
moduleload back_mdb
pidfile $dir/slapd.pid
TLSCertificateFile $dir/server.crt
TLSCertificateKeyFile $dir/server.key
database mdb
suffix "dc=qual,dc=test"
directory $dir/db
access to attrs=userPassword by anonymous auth by * none
access to * by * read
CONF
slapadd -q -f "$dir/slapd.conf" <<LDIF
dn: dc=qual,dc=test
objectClass: domain
dc: qual

dn: uid=dana,dc=qual,dc=test
objectClass: account
objectClass: posixAccount
uid: dana
cn: dana
uidNumber: 5001
gidNumber: 5001
homeDirectory: /nonexistent
loginShell: /bin/bash
userPassword: $hash

dn: cn=dir-viewers,dc=qual,dc=test
objectClass: posixGroup
cn: dir-viewers
gidNumber: 5002
memberUid: dana
LDIF
rm -f "$dir/password"
slapd -h ldaps:/// -f "$dir/slapd.conf"
for _ in $(seq 40); do
	if LDAPTLS_CACERT=$dir/server.crt LDAPTLS_REQCERT=allow ldapsearch -x -H ldaps://localhost -b dc=qual,dc=test uid=dana uid 2>/dev/null \
		| grep -q '^uid: dana'; then
		cat "$dir/server.crt"
		exit 0
	fi
	sleep 0.25
done
echo "the directory server does not answer" >&2
exit 1
