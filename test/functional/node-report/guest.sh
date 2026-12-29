#!/usr/bin/env bash
# Run the node report scenarios inside one guest whose first process is systemd.
#
# usage: guest.sh, with the password of the directory account on standard input
#   /qual       read-only: this directory, old/ and new/ with the packages, ldap.crt
#   /evidence   results.tsv and the measurements; no password ever goes there
#
# A scenario function returns 0 (PASS), 77 (BLOCKED) or anything else (FAIL) and says in
# DETAIL what it measured. A scenario without a line in results.tsv counts as BLOCKED.
set -uo pipefail

readonly url=https://127.0.0.1:1975 conf=/etc/resman/resman.conf secrets=/run/qual evidence=/evidence
readonly daemon_socket=/run/resman-report/daemon.sock auth_socket=/run/resman-report-auth.sock
readonly slice=/sys/fs/cgroup/user.slice/user-950.slice log=/var/log/resman.log
readonly samples=$secrets/limits interval=5 recheck=300
# The last name is unknown to the host on purpose.
readonly allowed=viewers,dir-viewers,no-such-group
# A reason in the journal of the report.
readonly no_group='the account is in no allowed group'
units=(resman.service resman-report-auth.socket resman-report.service)
windows=() window_start='' expected='' CODE='' TAKEN='' DETAIL='' sampler=''
sessions_began=0 recheck_from=0

# shellcheck disable=SC1091
family=$(. /etc/os-release && if [[ $ID == debian ]]; then echo debian; else echo "el${VERSION_ID%%.*}"; fi)

# --- helpers ---

now() { date +%s.%N | cut -c1-14; }

# within SECONDS COMMAND...: wait for a condition with a time limit.
within() {
	local end=$((SECONDS + $1))
	shift
	until "$@" >/dev/null 2>&1; do
		((SECONDS < end)) || return 1
		sleep 0.3
	done
}

# need TEXT COMMAND...: one step of a scenario. TEXT says what must hold.
need() {
	local text=$1
	shift
	"$@" || { DETAIL="does not hold: $text${CODE:+ (last HTTP status $CODE)}"; return 1; }
}

# scenario NAME report|setup: run it and write its line. A "report" scenario also proves
# that enforcement went on undisturbed. The others stop the daemon on purpose, or judge
# enforcement themselves.
scenario() {
	local name=$1 kind=$2 status began from=$SECONDS result text
	DETAIL='' CODE=''
	began=$(now)
	"scenario_${name//-/_}"
	status=$?
	case $status in 0) result=PASS ;; 77) result=BLOCKED ;; *) result=FAIL ;; esac
	if [[ $result == PASS && $kind == report ]]; then
		# Wait for the next control cycle, so that it can show an effect of the scenario.
		within $((interval + 3)) cycled "$(now)" 1
		if text=$(python3 -I /qual/checks.py undisturbed "$log" "$samples" "$interval" "$expected" "$began" "$(now)"); then
			DETAIL+="; limits and cadence unchanged"
		else
			result=FAIL DETAIL="enforcement was disturbed: $text"
		fi
	fi
	printf '%s\t%s\t%d\t%s\n' "$name" "$result" "$((SECONDS - from))" "${DETAIL//$'\t'/ }" >>"$evidence/results.tsv"
}

set_key() {
	grep -q "^$1=" "$conf" || { echo "the configuration has no key $1" >&2; exit 1; }
	sed -i "s|^$1=.*|$1=$2|" "$conf"
}

property() { systemctl show -p "$2" "$1" | cut -d= -f2-; }
is() { [[ $(property "$1" "$2") == "$3" ]]; }
active() { [[ $(systemctl is-active "$1") == active ]]; }
new_process() { [[ $(property "$1" "$2") != "$3" && $(property "$1" "$2") != 0 ]] && active "$1"; }
checking() { pgrep -f 'resman-report authenticate' >/dev/null; }
journal() { journalctl -t resman-report --since "@${1%.*}" --no-pager -o cat; }
journal_has() { journal "$1" | grep -E -- "$2" >/dev/null; }
checked() { journal_has "$1" "outcome=$2 reason=.*$3.* operation=$4 user=$5 "; } # SINCE OUTCOME REASON login|recheck ACCOUNT

ask_daemon() { curl -sS -m 10 --unix-socket "$daemon_socket" "http://daemon/v1/$1"; }
daemon_version() { ask_daemon status | sed -n 's/.*"daemon_version":"\([^"]*\)".*/\1/p'; }
generation() { ask_daemon status | sed -n 's/.*"policy_generation":"\([^"]*\)".*/\1/p'; }
other_policy() { [[ -n $(generation) && $(generation) != "$1" ]]; }

browser() { # JAR CURL_ARGUMENT...
	local jar=$secrets/$1.jar
	shift
	curl -sS -m 40 --cacert "$secrets/server.crt" -b "$jar" -c "$jar" "$@"
}
visit() { CODE=$(browser "$1" -o "$secrets/$1.html" -w '%{http_code}' "$url/"); }
signed_in() { visit "$1" && [[ $CODE == 200 ]]; }
signed_out() { visit "$1" && [[ $CODE == 303 ]]; }
shows() { visit "$1" && grep -qE -- "$2" "$secrets/$1.html"; }
lacks() { signed_in "$1" && ! grep -qE -- "$2" "$secrets/$1.html"; }
login_page() { browser "$1" -f -o "$secrets/$1.html" "$url/login" 2>/dev/null; }

# sign_in JAR ACCOUNT PASSWORD_FILE: a new browser signs in. A password is never an
# argument of a program.
sign_in() {
	local token answer
	: >"$secrets/$1.jar"
	login_page "$1" || { CODE=000; return 1; }
	token=$(sed -n 's/.*name="csrf" value="\([^"]*\)".*/\1/p' "$secrets/$1.html")
	answer=$(browser "$1" -D "$secrets/$1.head" -o "$secrets/$1.html" -w '%{http_code} %{time_total}' \
		--data-urlencode "csrf=$token" --data-urlencode "username=$2" --data-urlencode "password@$secrets/$3" "$url/login")
	CODE=${answer% *} TAKEN=${answer#* }
}
accepted() { sign_in "$@" && [[ $CODE == 303 ]] && signed_in "$1"; }
refused() { sign_in "$@" && [[ $CODE == 401 ]]; }

limits_now() {
	local file line=''
	for file in cpu.weight cpu.max memory.max memory.high; do
		line+="$file=$(tr ' ' / 2>/dev/null <"$slice/$file" || echo none) "
	done 2>/dev/null
	echo "${line% }"
}
sample_limits() {
	while :; do
		echo "$(now) $(limits_now)"
		sleep 1
	done >>"$samples"
}
limited() { [[ $(limits_now) == cpu.weight=10000\ *memory.max=[0-9]* ]]; }
as_expected() { [[ $(limits_now) == "$expected" ]]; }
cycled() { (($(python3 -I /qual/checks.py count "$log" "$1") >= $2)); }

# sampled SINCE: whether the limits were sampled after that epoch.
sampled() { tail -n 1 "$samples" | awk -v since="$1" '{taken = $1 > since} END {exit !taken}'; }

# A window is a time in which nobody stops the daemon on purpose. It holds at least one
# sample of the limits, also when the next scenario closes it at once.
open_window() {
	local from
	from=$(now)
	within 60 as_expected && within 20 cycled "$from" 1 && window_start=$(now) && within 10 sampled "$window_start"
}
close_window() {
	[[ -z $window_start ]] || windows+=("$window_start" "$(now)")
	window_start=''
}

install_packages() {
	local -a extra=()
	if [[ $1 == old ]]; then
		if [[ $family == debian ]]; then
			if compgen -G "/qual/old/resman-report_*.deb" >/dev/null; then extra=(/qual/old/resman-report_*.deb); fi
		elif compgen -G "/qual/old/resman-report-*.$family.x86_64.rpm" >/dev/null; then
			extra=(/qual/old/resman-report-*."$family".x86_64.rpm)
		fi
	fi
	if [[ $family == debian ]]; then
		# dpkg asks about the changed resman.conf; its default answer keeps the file.
		DEBIAN_FRONTEND=noninteractive apt-get -q install -y -o Dpkg::Options::=--force-confold "/qual/$1"/resman_*.deb "${extra[@]}"
	else
		dnf -q -y --disablerepo='*' install "/qual/$1"/resman-[0-9]*."$family".x86_64.rpm "${extra[@]}"
	fi >>"$evidence/packages.log" 2>&1
}

# --- preparation ---

prepare() {
	local account
	install -d -m 0700 "$secrets"
	umask 077
	head -n 1 | tr -d '\n' >"$secrets/dana.pw"
	for account in keeper locked expired leaver outsider guessed locker wrong; do
		printf 'Q-%s' "$(openssl rand -hex 12)" >"$secrets/$account.pw"
	done
	: >"$secrets/empty.pw"
	printf '[req]\ndistinguished_name=dn\n[dn]\n[v3]\nsubjectAltName=IP:127.0.0.1\nbasicConstraints=CA:true\n' >"$secrets/openssl.cnf"
	openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj /CN=127.0.0.1 -extensions v3 -config "$secrets/openssl.cnf" \
		-keyout "$secrets/server.key" -out "$secrets/server.crt" 2>/dev/null || return 1
	umask 022

	groupadd viewers
	for account in keeper locked expired leaver guessed locker nopass; do useradd -M -G viewers "$account"; done
	useradd -M outsider
	for account in keeper locked expired leaver outsider guessed locker; do
		printf '%s:%s\n' "$account" "$(<"$secrets/$account.pw")"
	done | chpasswd || return 1
	passwd -d nopass >/dev/null || return 1
	# The qualification host must not count the processes of these accounts among those of
	# its users, so the UIDs are of the system range.
	groupadd -g 950 burner && useradd -M -u 950 -g 950 burner 2>/dev/null || return 1
	groupadd -g 951 visitor && useradd -M -u 951 -g 951 visitor 2>/dev/null || return 1

	install -m 0644 /qual/ldap.crt /etc/sssd/ldap.crt
	install -m 0600 /dev/null /etc/sssd/sssd.conf
	cat >/etc/sssd/sssd.conf <<-'CONF'
		[sssd]
		services = nss, pam
		domains = qual
		[domain/qual]
		id_provider = ldap
		auth_provider = ldap
		ldap_uri = ldaps://ldap.qual.test
		ldap_search_base = dc=qual,dc=test
		ldap_tls_cacert = /etc/sssd/ldap.crt
		ldap_tls_reqcert = demand
		access_provider = simple
		simple_allow_users = somebody-else
	CONF
	# Only the account rules of the host, for account_rules_admit.
	{
		printf 'auth required pam_permit.so\nsession required pam_permit.so\n'
		if [[ $family == debian ]]; then echo '@include common-account'; else echo 'account include password-auth'; fi
	} >/etc/pam.d/qual-account
	if [[ $family != debian ]]; then
		authselect select sssd --force >/dev/null || return 1
		if [[ $family == el10 ]]; then chown -R sssd:sssd /etc/sssd; fi
	fi
	systemctl restart sssd && within 30 id dana
}

configure() {
	set_key LOG_LEVEL DEBUG
	set_key POLLING_INTERVAL "$interval"
	set_key MIN_ACTIVE_TIME 5
	set_key PROCESS_MIN_AGE_SECONDS 0
	set_key CPU_THRESHOLD 5
	set_key CPU_RELEASE_THRESHOLD 2
	set_key CPU_THRESHOLD_DURATION 0
	# The other guests on the same host are no reason to hold back here.
	set_key IGNORE_SYSTEM_LOAD true
	set_key RAM_LIMIT_ENABLED true
	set_key RAM_THRESHOLD 2
	set_key RAM_RELEASE_THRESHOLD 1
	set_key RAM_QUOTA_PER_USER 640M
	# Only the load is observed: the accounts of system services lie in the same range.
	set_key SYSTEM_UID_MIN 950
	set_key SYSTEM_UID_MAX 950
	set_key USER_INCLUDE_LIST burner
	set_key METRICS_DB_ENABLED true
	set_key REPORT_ALLOWED_GROUPS "$allowed"
	if [[ -d /etc/resman/report/tls ]]; then
		install -m 0600 "$secrets/server.crt" "$secrets/server.key" /etc/resman/report/tls/
		/usr/lib/resman/setup-report-tls
	else
		install -o root -g resman-report -m 0640 "$secrets/server.crt" "$secrets/server.key" /etc/resman-report/tls/
	fi
}

record_environment() {
	{
		sed -n 's/^PRETTY_NAME=/os=/p' /etc/os-release
		echo "kernel=$(uname -r)"
		echo "systemd=$(systemctl --version | head -n 1)"
		echo "cgroup=$(stat -fc %T /sys/fs/cgroup)"
		echo "cgroup_controllers=$(cat /sys/fs/cgroup/cgroup.controllers)"
		echo "selinux=$(cat /sys/fs/selinux/enforce 2>/dev/null || echo disabled)"
		if [[ $family == debian ]]; then
			dpkg-query -W -f 'package=${Package} ${Version}\n' resman libpam-modules sssd-ldap systemd
			echo "policy_rc_d=$(if [[ -e /usr/sbin/policy-rc.d ]]; then echo present; else echo absent; fi)"
		else
			rpm -q --qf 'package=%{NAME} %{VERSION}-%{RELEASE}\n' resman pam sssd-ldap systemd
		fi
		echo "auth_capabilities=$(property 'resman-report-auth@x.service' CapabilityBoundingSet)"
		echo "web_capabilities=$(property resman-report.service CapabilityBoundingSet)"
		echo "configuration=$(grep -E '^(POLLING_INTERVAL|MIN_ACTIVE_TIME|(CPU|RAM)_(RELEASE_)?THRESHOLD|CPU_THRESHOLD_DURATION|IGNORE_SYSTEM_LOAD|RAM_(LIMIT_ENABLED|QUOTA_PER_USER)|SYSTEM_UID_M..|USER_INCLUDE_LIST|METRICS_DB_ENABLED|REPORT_ALLOWED_GROUPS)=' "$conf" | tr '\n' ' ')"
	} >"$evidence/environment.txt"
}

# --- scenarios: packages and start ---

scenario_installation() {
	local unit
	need "the packages of the previous release install" install_packages old || return 1
	for unit in "${units[@]}"; do
		if [[ $unit != resman-report-auth.socket || $(systemctl is-enabled "$unit") != static ]]; then
			need "$unit is disabled" test "$(systemctl is-enabled "$unit")" = disabled || return 1
		fi
		need "$unit is inactive" test "$(systemctl is-active "$unit")" = inactive || return 1
	done
	if [[ -d /etc/resman/report/tls ]]; then
		need "the installer generated a certificate" openssl x509 -in /etc/resman/report/tls/server.crt -noout -checkend 30000000 || return 1
		need "a key was generated on the host" test -s /etc/resman/report/tls/server.key || return 1
	fi
	DETAIL="all three units inactive, no automatic start"
}

scenario_enforcement() {
	local memory
	# 2.3 % of the host memory, above the threshold of 2 %.
	memory=$(awk '/^MemTotal:/ {printf "%d", $2 * 1024 * 0.023}' /proc/meminfo)
	((memory < 600 << 20)) || { DETAIL="the host has too much memory for this fixture"; return 77; }
	systemd-run -q --unit=qual-burner --slice=user-950.slice --uid=950 -p CPUQuota=40% \
		python3 -c "b = bytearray(b'x') * $memory
while True: pass" || { DETAIL="the load cannot be started"; return 77; }
	need "resman starts" systemctl start resman.service || return 1
	within 60 limited || { DETAIL="no limits after 60 s, measured: $(limits_now)"; return 1; }
	expected=$(limits_now)
	sample_limits &
	sampler=$!
	need "the limits stay" open_window || return 1
	DETAIL="$expected"
}

scenario_upgrade() {
	local daemon web socket before after
	need "the report starts" systemctl enable --now resman-report.service || return 1
	need "sign-in before the upgrade" accepted upgrade keeper keeper.pw || return 1
	before=$(daemon_version)
	daemon=$(property resman.service MainPID) web=$(property resman-report.service MainPID)
	socket=$(property resman-report-auth.socket InvocationID)
	close_window
	need "the unified package upgrades in one command" install_packages new || return 1
	need "resman has a new process" within 20 new_process resman.service MainPID "$daemon" || return 1
	need "resman-report has a new process" within 30 new_process resman-report.service MainPID "$web" || return 1
	need "the socket unit was started again" within 5 new_process resman-report-auth.socket InvocationID "$socket" || return 1
	need "sign-in after the upgrade" within 30 accepted upgrade keeper keeper.pw || return 1
	after=$(daemon_version)
	need "another version runs" test "$before" != "$after" || return 1
	need "the PAM file of the former repeated check is gone" test ! -e /etc/pam.d/resman-report-recheck || return 1
	DETAIL="$before to $after, three units restarted by the packages"
}

exit_75() { is resman-report.service ExecMainStatus 75 && (($(property resman-report.service NRestarts) > $1)); }
scenario_start_without_daemon() {
	local began
	began=$(now)
	systemctl stop resman-report.service resman-report-auth.socket resman.service
	systemctl start --no-block resman-report.service
	need "status 75 and a second start" within 30 exit_75 0 || return 1
	need "the report does not start the daemon" test "$(systemctl is-active resman.service)" = inactive || return 1
	need "the journal names the cause" journal_has "$began" 'Listener settings are not available' || return 1
	DETAIL="status 75, started again by systemd; the daemon stays stopped"
}

scenario_start_without_group() {
	local restarts daemon
	set_key REPORT_ALLOWED_GROUPS ''
	need "resman starts" systemctl start resman.service || return 1
	daemon=$(property resman.service MainPID) restarts=$(property resman-report.service NRestarts)
	need "still status 75" within 30 exit_75 "$restarts" || return 1
	need "no daemon socket" test ! -e "$daemon_socket" || return 1
	set_key REPORT_ALLOWED_GROUPS "$allowed"
	need "the report starts by itself after a group is set" within 60 active resman-report.service || return 1
	need "the sign-in page answers" within 5 login_page upgrade || return 1
	need "resman is the same process" is resman.service MainPID "$daemon" || return 1
	need "enforcement is back" open_window || return 1
	DETAIL="status 75; the report started by itself once a group was set, without a restart of resman"
}

owner() { [[ $(stat -c '%a %U:%G' "$1") == "$2" ]]; }
# cut_off USER SOCKET closed|denied: the user cannot read the script, so it goes to the input.
cut_off() { runuser -u "$1" -- python3 -I - refused "$2" "$3" </qual/checks.py; }

scenario_sockets() {
	need "/run/resman-report is 755 root:root" owner /run/resman-report '755 root:root' || return 1
	need "daemon.sock is 666 root:root" owner "$daemon_socket" '666 root:root' || return 1
	need "the auth socket is 600 resman:resman" owner "$auth_socket" '600 resman:resman' || return 1
	# Not the limited user: a process of that one outside of its slice would make ResMan
	# give up the memory limits of the user.
	local daemon auth
	daemon=$(cut_off visitor "$daemon_socket" closed) || { DETAIL="an ordinary user at the daemon socket: $daemon"; return 1; }
	auth=$(cut_off visitor "$auth_socket" denied) || { DETAIL="an ordinary user at the auth socket: $auth"; return 1; }
	need "the service user reads only the report credentials" runuser -u resman -- sh -ec '
		test -r /etc/resman/report/tls/server.key
		test -r /etc/resman/report/tls/server.crt
		test ! -w /etc/resman/report/tls/server.key
		test ! -w /etc/resman/report/tls
		test ! -r /etc/resman
		test ! -r /etc/resman/resman.conf
		test ! -r /etc/resman/cpu-points.map
		test ! -r /etc/resman/io-weights.map
		test ! -x /etc/resman/tls
		test ! -x /var/lib/resman' || return 1
	need "the service user reads the status" runuser -u resman -- \
		curl -sf -o /dev/null -m 5 --unix-socket "$daemon_socket" http://socket/v1/status || return 1
	need "the service user does not read the groups" test "$(runuser -u resman -- curl -s -o /dev/null -w '%{http_code}' \
		--unix-socket "$daemon_socket" http://socket/v1/access-policy)" = 403 || return 1
	DETAIL="daemon.sock 666 root:root, auth.sock 600 resman:resman; ordinary user: $daemon; $auth"
}

# --- scenarios: sign-in ---

scenario_local_sign_in() {
	local account
	for account in keeper locked expired leaver; do
		need "$account signs in" accepted "$account" "$account" "$account.pw" || return 1
	done
	DETAIL="four local accounts"
}

# systemd runs the account phase of PAM for a unit with PAMName.
account_rules_admit() { systemd-run --quiet --wait --collect --uid="$1" -p PAMName=qual-account true; }
account_rules_refuse() { ! account_rules_admit "$1"; }
scenario_directory_sign_in() {
	need "dana is no local account" test -z "$(grep '^dana:' /etc/passwd)" || return 1
	need "the account rules of the host admit keeper" account_rules_admit keeper || return 1
	need "the account rules of the host refuse dana" account_rules_refuse dana || return 1
	need "dana signs in" accepted dana dana dana.pw || return 1
	need "dana is refused with a wrong password" refused other dana wrong.pw || return 1
	DETAIL="accepted through SSSD and LDAP over TLS, although the access rules of SSSD refuse the account; wrong password 401"
}

scenario_wrong_password() {
	need "401" refused other keeper wrong.pw || return 1
	need "not before 5 seconds" awk -v t="$TAKEN" 'BEGIN {exit t < 5}' || return 1
	DETAIL="401 after $TAKEN s"
}

scenario_empty_password() {
	local text
	need "an empty password is refused" refused other nopass empty.pw || return 1
	text="empty password 401 after $TAKEN s"
	need "any password is refused for an account without one" refused other nopass wrong.pw || return 1
	DETAIL="$text; another password for the account without one 401"
}

change_accounts() {
	usermod -L locked && chage -E 0 expired && gpasswd -d leaver viewers >/dev/null
}
scenario_locked_sign_in() {
	need "401" refused other locked locked.pw || return 1
	DETAIL="right password 401"
}
scenario_expired_sign_in() {
	local began
	began=$(now)
	need "it signs in" accepted fresh expired expired.pw || return 1
	need "the journal has the check" checked "$began" accepted '' login expired || return 1
	need "a wrong password is refused" refused other expired wrong.pw || return 1
	DETAIL="right password accepted, wrong password 401"
}

scenario_no_group_sign_in() {
	local began
	began=$(now)
	need "401" refused other outsider outsider.pw || return 1
	need "the journal has the reason and the unknown group" journal_has "$began" 'outcome=refused.*no allowed group.*no-such-group' || return 1
	DETAIL="right password 401; the journal names no-such-group as unknown"
}

scenario_throttle() {
	local attempt pids=() wait
	for attempt in 1 2 3 4; do
		(refused "guess$attempt" guessed wrong.pw) &
		pids+=($!)
	done
	for attempt in "${pids[@]}"; do need "four failures give 401" wait "$attempt" || return 1; done
	sign_in guess5 guessed wrong.pw &
	attempt=$!
	# The fifth failure counts from its beginning, so the wait starts while it runs.
	need "the fifth check runs" within 5 checking || return 1
	sign_in guess6 guessed guessed.pw
	wait=$(tr -d '\r' <"$secrets/guess6.head" | sed -n 's/^[Rr]etry-[Aa]fter: //p')
	need "the right password must wait" test "$CODE" = 429 || return 1
	need "Retry-After is given" test "${wait:-0}" -ge 1 || return 1
	wait "$attempt"
	need "the right password is accepted after the wait" within 10 accepted guess6 guessed guessed.pw || return 1
	DETAIL="429 with Retry-After: $wait from the fifth failure on, also for the right password; accepted afterwards"
}

scenario_kill_helper() {
	local web attempt began
	began=$(now)
	web=$(property resman-report.service MainPID)
	(sign_in other keeper wrong.pw; echo "$CODE" >"$secrets/killed.code") &
	attempt=$!
	need "a check runs" within 5 checking || return 1
	need "the check can be killed" pkill -9 -f 'resman-report authenticate' || return 1
	wait "$attempt"
	CODE=$(<"$secrets/killed.code")
	need "503 for the sign-in" test "$CODE" = 503 || return 1
	need "the journal says so" journal_has "$began" 'Sign-in unavailable' || return 1
	need "the next sign-in works" accepted other keeper keeper.pw || return 1
	need "the web service is the same process" is resman-report.service MainPID "$web" || return 1
	need "no failed unit stays" test -z "$(systemctl list-units --failed --no-legend 'resman-report*')" || return 1
	DETAIL="sign-in 503, the next one accepted, same web process"
}

# --- scenarios: sessions ---

scenario_daemon_stopped_in_session() {
	local web page
	web=$(property resman-report.service MainPID)
	need "the session is live" signed_in keeper || return 1
	close_window
	systemctl stop resman.service
	need "the page says it" within 15 shows keeper 'ResMan is not reachable' || return 1
	page=$CODE
	sign_in other keeper keeper.pw
	need "sign-in unavailable" test "$CODE" = 503 || return 1
	systemctl start resman.service
	need "the message is gone" within 20 lacks keeper 'ResMan is not reachable' || return 1
	need "the web service is the same process" is resman-report.service MainPID "$web" || return 1
	need "enforcement is back" open_window || return 1
	DETAIL="page $page with the message, sign-in 503, same session after the start"
}

live_host_cpu() {
	sleep 2
	ask_daemon status >"$secrets/status.json"
	python3 -I /qual/checks.py host-cpu "$interval" live <"$secrets/status.json"
}
scenario_first_visit_host_cpu() {
	local began gap first page second third
	began=$(now)
	gap=$(ask_daemon status | sed -n 's/.*"observation_max_gap_seconds":\([0-9]*\).*/\1/p')
	need "the daemon tells its longest gap" test "${gap:-0}" -gt 0 || return 1
	# Here time itself is the condition: nobody reads the daemon for longer than the gap.
	sleep $((gap + 5))
	ask_daemon status >"$secrets/status.json"
	need "three control cycles in the pause" cycled "$began" 3 || return 1
	first=$(python3 -I /qual/checks.py host-cpu "$interval" cycle <"$secrets/status.json") \
		|| { DETAIL="the first read does not have the value of the last cycle: $first"; return 1; }
	visit keeper
	page=$(grep -oE 'last control cycle, [^<]* ago' "$secrets/keeper.html" | head -n 1)
	need "the overview shows the last control cycle" test -n "$page" || return 1
	sleep 3
	ask_daemon status >"$secrets/status.json"
	second=$(python3 -I /qual/checks.py host-cpu "$interval" live <"$secrets/status.json")
	need "the live value takes over after the cache time" within 40 live_host_cpu || return 1
	third=$(python3 -I /qual/checks.py host-cpu "$interval" live <"$secrets/status.json")
	DETAIL="after $((gap + 5)) s without a reader: $first, page '$page'; 3 s later: $second; after the cache time: $third"
}

session_age() { echo $((SECONDS - sessions_began)); }
at_age() { (($(session_age) >= $1)); }
rechecked() { checked "$recheck_from" "$2" "${3:-}" recheck "$1"; } # ACCOUNT OUTCOME [REASON]
scenario_session_before_recheck() {
	local account
	within "$recheck" at_age $((recheck - 25))
	for account in keeper locked expired leaver dana; do
		need "the session of $account is live" signed_in "$account" || return 1
	done
	(($(session_age) < recheck - 5)) || { DETAIL="the measurement came too late"; return 77; }
	DETAIL="five sessions live $(session_age) s after the sign-in"
}
scenario_session_kept() {
	within 60 at_age $((recheck + 12))
	need "the session of keeper goes on" signed_in keeper || return 1
	need "the session of dana goes on" signed_in dana || return 1
	need "keeper was checked again" rechecked keeper accepted || return 1
	need "dana was checked again" rechecked dana accepted || return 1
	DETAIL="local and directory account checked again and live after $(session_age) s"
}
scenario_session_locked() {
	need "the session goes on" signed_in locked || return 1
	need "the account was checked again" rechecked locked accepted || return 1
	DETAIL="checked again and live after $(session_age) s"
}
scenario_session_expired() {
	need "the session goes on" signed_in expired || return 1
	need "the account was checked again" rechecked expired accepted || return 1
	DETAIL="checked again and live after $(session_age) s"
}
scenario_session_group_removed() {
	need "the session has ended" signed_out leaver || return 1
	need "the repeated check refused it" rechecked leaver refused "$no_group" || return 1
	DETAIL="ended by the repeated check, $(session_age) s after the sign-in"
}

scenario_sssd_stopped_sign_in() {
	local directory
	need "sssd stops" systemctl stop sssd.service || return 1
	sign_in other dana dana.pw
	directory=$CODE
	need "503 or 401 for the directory account" test "$CODE" = 503 -o "$CODE" = 401 || return 1
	need "the local account signs in" accepted other keeper keeper.pw || return 1
	DETAIL="directory account $directory, local account accepted"
}
visited_and_checked() { visit "$1"; journal_has "$2" "operation=recheck user=$1 "; }
# The name service decides alone, and may answer from its cache or not at all. The session
# must follow the answer.
scenario_sssd_stopped_session() {
	local began before text
	began=$(now) before=$(generation)
	need "sssd is stopped" test "$(systemctl is-active sssd.service)" != active || return 1
	# A change of the allowed groups makes the next request check the account at once.
	set_key REPORT_ALLOWED_GROUPS "$allowed,another-group"
	need "the daemon reads the new groups" within 40 other_policy "$before" || return 1
	need "the account is checked again" within 20 visited_and_checked dana "$began" || return 1
	text=$(journal "$began" | grep -E 'operation=recheck user=dana ' | grep -oE 'outcome=.* operation' | head -n 1)
	if [[ $text == outcome=refused* ]]; then
		need "the session has ended after ${text% operation}" signed_out dana || return 1
		DETAIL="session ended after ${text% operation}"
	else
		need "the session goes on after ${text% operation}" signed_in dana || return 1
		DETAIL="session live after ${text% operation}"
	fi
}

scenario_policy_change() {
	local began
	began=$(now)
	need "the session of keeper is live" signed_in keeper || return 1
	need "the session of dana is live" signed_in dana || return 1
	set_key REPORT_ALLOWED_GROUPS "dir-viewers,no-such-group"
	need "the session of keeper ends" within 60 signed_out keeper || return 1
	need "the journal has the reason" journal_has "$began" 'Session ended.*account=keeper.*the account was refused' || return 1
	need "the session of dana goes on" signed_in dana || return 1
	set_key REPORT_ALLOWED_GROUPS "$allowed"
	need "keeper can sign in again" within 60 accepted keeper keeper keeper.pw || return 1
	DETAIL="the session of the member of the removed group ended, the other one went on"
}

# --- scenarios: killed processes ---

scenario_kill_web() {
	local pid from=$SECONDS back
	pid=$(property resman-report.service MainPID)
	kill -9 "$pid"
	need "systemd starts it again" within 30 new_process resman-report.service MainPID "$pid" || return 1
	back=$((SECONDS - from))
	need "the old session is gone" signed_out keeper || return 1
	need "keeper signs in again" accepted keeper keeper keeper.pw || return 1
	need "dana signs in again" accepted dana dana dana.pw || return 1
	DETAIL="back after $back s, old sessions gone, sign-in works"
}

scenario_kill_daemon() {
	local pid web began from=$SECONDS back wrong
	pid=$(property resman.service MainPID) web=$(property resman-report.service MainPID)
	close_window
	began=$(now)
	kill -9 "$pid"
	need "systemd starts it again" within 40 new_process resman.service MainPID "$pid" || return 1
	back=$((SECONDS - from))
	need "control cycles go on" within 40 cycled "$(now)" 3 || return 1
	wrong=$(awk -v from="$began" -v want="$expected" '$1 >= from {n++; if (substr($0, index($0, " ") + 1) != want) bad++}
		END {print bad + 0 " of " n + 0}' "$samples")
	need "the limits stay in force; other samples: $wrong" test "${wrong%% *}" = 0 || return 1
	need "the session goes on" within 15 signed_in keeper || return 1
	need "the web service is the same process" is resman-report.service MainPID "$web" || return 1
	need "enforcement goes on" open_window || return 1
	DETAIL="back after $back s, control cycles go on, $wrong samples show other limits, same session"
}

# --- scenarios: locks and secrets ---

enable_faillock() {
	if [[ $family != debian ]]; then
		authselect enable-feature with-faillock >/dev/null 2>&1
		return
	fi
	# Debian ships the module without a profile. This is the order of its manual page.
	cat >/usr/share/pam-configs/qual-faillock-preauth <<-'CONF'
		Name: Lock accounts after failed sign-ins (before)
		Default: yes
		Priority: 1024
		Auth-Type: Primary
		Auth:
			requisite pam_faillock.so preauth
		Account-Type: Primary
		Account:
			required pam_faillock.so
	CONF
	cat >/usr/share/pam-configs/qual-faillock <<-'CONF'
		Name: Lock accounts after failed sign-ins
		Default: yes
		Priority: 0
		Auth-Type: Primary
		Auth:
			[default=die] pam_faillock.so authfail
	CONF
	DEBIAN_FRONTEND=noninteractive pam-auth-update --package
}
failures() { faillock --user "$1" | grep -cE '^[0-9]{4}-.* V *$'; }
scenario_account_lockout() {
	enable_faillock || { DETAIL="pam_faillock cannot be enabled"; return 77; }
	need "the right password is accepted first" accepted lock locker locker.pw || return 1
	for _ in 1 2 3; do need "a wrong password is refused" refused lock locker wrong.pw || return 1; done
	need "pam_faillock counted three failures, not $(failures locker)" test "$(failures locker)" = 3 || return 1
	need "the right password is refused" refused lock locker locker.pw || return 1
	faillock --user locker --reset
	need "the right password is accepted after the reset" accepted lock locker locker.pw || return 1
	DETAIL="three failures counted, right password 401, accepted after faillock --reset"
}

scenario_no_secrets() {
	local file patterns=$secrets/patterns
	for file in "$secrets"/*.pw; do
		[[ ! -s $file ]] || { cat "$file"; echo; }
	done >"$patterns"
	need "nine passwords to look for" test "$(wc -l <"$patterns")" = 9 || return 1
	journalctl --no-pager -o cat >"$secrets/journal"
	need "the journal was read" grep -q 'Sign-in accepted' "$secrets/journal" || return 1
	need "no password in the journal" lacks_patterns "$patterns" "$secrets/journal" || return 1
	need "no password in a log" lacks_patterns "$patterns" /var/log "$evidence" || return 1
	DETAIL="nine passwords, $(wc -l <"$secrets/journal") lines of the journal, /var/log and the evidence"
}
lacks_patterns() { # exit status 1 of grep means that it read everything and found nothing
	grep -rqF -f "$1" "${@:2}"
	(($? == 1))
}

scenario_undisturbed() {
	close_window
	((${#windows[@]} > 0)) || { DETAIL="no window to judge"; return 77; }
	DETAIL=$(python3 -I /qual/checks.py undisturbed "$log" "$samples" "$interval" "$expected" "${windows[@]}")
}

# --- run ---

# shellcheck disable=SC2329  # Called by the trap.
finish() {
	[[ -z $sampler ]] || { kill "$sampler"; wait "$sampler" 2>/dev/null; }
	# One line for each time in which the limits had the same values.
	[[ ! -f $samples ]] || awk '{value = substr($0, index($0, " ") + 1)}
		value != last {if (n) print first, until, n, last; first = $1; n = 0; last = value}
		{until = $1; n++}
		END {if (n) print first, until, n, last}' "$samples" >"$evidence/limits.txt"
	[[ ! -f $log ]] || grep -E '\[(WARN|ERROR)\]' "$log" >"$evidence/resman-problems.txt"
	journalctl -t resman-report --no-pager -o short-iso | sed -E 's/^([^ ]+) [^ ]+ /\1 /' >"$evidence/report-journal.txt"
	[[ ! -f $log ]] || grep -E 'Control cycle completed' "$log" \
		| sed -E 's/^\[([^]]+)\].*cycle_id=([0-9]+) trigger=([a-z_]+).*active_limited_users=([0-9]+).* outcome=([a-z]+).*/\1 \2 \3 limited=\4 \5/' >"$evidence/cycles.txt"
}
trap finish EXIT

prepare || { echo "the guest cannot be prepared" >&2; exit 77; }
scenario installation setup
configure
scenario enforcement setup
[[ -n $window_start ]] || { echo "no enforcement in this guest" >&2; exit 77; }
scenario upgrade setup
scenario start-without-daemon setup
scenario start-without-group setup
record_environment
scenario sockets report

sessions_began=$SECONDS
scenario local-sign-in report
recheck_from=$(now)
scenario directory-sign-in report
change_accounts || { echo "the accounts cannot be changed" >&2; exit 77; }
# The next scenarios fill the five minutes until the repeated check.
scenario wrong-password report
scenario empty-password report
scenario locked-sign-in report
scenario expired-sign-in report
scenario no-group-sign-in report
scenario throttle report
scenario kill-helper report
scenario daemon-stopped-in-session setup
scenario first-visit-host-cpu report
scenario session-before-recheck report
scenario session-kept report
scenario session-locked report
scenario session-expired report
scenario session-group-removed report

scenario sssd-stopped-sign-in report
scenario sssd-stopped-session report
systemctl start sssd.service
within 30 id dana || echo "sssd does not answer after its start" >&2
set_key REPORT_ALLOWED_GROUPS "$allowed"
scenario kill-web report
scenario kill-daemon setup
scenario policy-change report
scenario account-lockout report
scenario no-secrets setup
scenario undisturbed setup
