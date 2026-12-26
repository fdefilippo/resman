#!/usr/bin/env bash
# Exercise the node report harness without a host, a container or a network: "ssh" runs
# its command here, and "podman" keeps names in files.
set -Eeuo pipefail

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
scratch=$(mktemp -d "${TMPDIR:-/tmp}/resman-node-report-test.XXXXXX")
trap 'rm -rf -- "${scratch:?}"' EXIT

fail() {
	echo "FAIL: $1" >&2
	[[ ! -f $scratch/output ]] || cat "$scratch/output" >&2
	exit 1
}

PYTHONDONTWRITEBYTECODE=1 python3 "$script_dir/checks_test.py" 2>"$scratch/output" || fail "checks_test.py"
for script in run.sh guest.sh ldap.sh; do bash -n "$script_dir/$script"; done

# Every scenario of the list has a function and is run once, and no other one is.
listed=$(cut -f 1 "$script_dir/scenarios.tsv" | sort)
[[ $listed == "$(sed -n 's/^scenario \([a-z-]*\) \(report\|setup\)$/\1/p' "$script_dir/guest.sh" | sort)" ]] \
	|| fail "guest.sh does not run exactly the scenarios of scenarios.tsv"
[[ $listed == "$(sed -n 's/^scenario_\([a-z_]*\)() {$/\1/p' "$script_dir/guest.sh" | tr _ - | sort)" ]] \
	|| fail "guest.sh does not define exactly the scenarios of scenarios.tsv"
! grep -v '^[[:space:]]*#' "$script_dir/run.sh" | grep -E 'prune|--privileged' || fail "run.sh must neither prune nor start privileged guests"

mkdir "$scratch/bin" "$scratch/new" "$scratch/old"
for packages in new old; do
	echo package >"$scratch/$packages/resman.rpm"
	(cd "$scratch/$packages" && sha256sum resman.rpm >SHA256SUMS)
done
cat >"$scratch/bin/ssh" <<'E2'
#!/usr/bin/env bash
[[ $1 == -o ]] && shift 2
shift
if [[ $FAKE_MODE == hang-lock && $* == "mkdir -m"* ]]; then
	bash -c "$*"
	touch "$FAKE/hanging"
	while [[ ! -e $FAKE/go-on ]]; do sleep 0.1; done
	exit 0
fi
exec bash -c "$*"
E2
cat >"$scratch/bin/sudo" <<'E2'
#!/usr/bin/env bash
[[ $1 == -n ]] && shift
exec "$@"
E2
cat >"$scratch/bin/podman" <<'E2'
#!/usr/bin/env bash
set -euo pipefail
state=$FAKE/state
echo "$*" >>"$FAKE/calls"
name=${*: -1}
file=$state/${name//\//+}
# As in a real container, the command ends when the container is removed.
hang() { touch "$FAKE/hanging"; while [[ -e $state/$1.container ]]; do sleep 0.1; done; exit 137; }
option() { local wanted=$1; shift; while [[ $1 != "$wanted" ]]; do shift; done; echo "$2"; }
case "$1 ${2:-}" in
	"container exists" | "network exists") [[ -e $file.${1} ]] ;;
	"image exists") [[ $name != localhost/* || -e $file.image ]] ;;
	"image inspect")
		case $name in
			localhost/*) cat "$file.image" 2>/dev/null || exit 125 ;;
			*) cat "$FAKE/digest" 2>/dev/null || echo sha256:0 ;;
		esac
		;;
	"network create") touch "$file.network" ;;
	"network rm") rm "$file.network" ;;
	"rm -f") rm "$file.container" ;;
	"rmi "*) rm "$file.image" ;;
	"version "*) echo 0 ;;
	"save "*)
		echo '[{"RepoTags":["original:1"]}]' >"$FAKE/manifest.json"
		tar -C "$FAKE" -cf - manifest.json
		;;
	"load "*)
		loaded=$(tar -xOf - manifest.json | sed 's/.*\["\(.*\):latest"\].*/\1/')
		touch "$state/${loaded//\//+}.image"
		;;
	"commit "* | "import "*) grep -o 'LABEL resman.qual.recipe=[0-9a-f]*' <<<"$*" | cut -d= -f2 >"$file.image" ;;
	"rm resman-qual-build-"*) rm "$file.container" ;;
	"run "*)
		created=$(option --name "$@")
		touch "$state/$created.container"
		if [[ $FAKE_MODE == hang-build && $created == resman-qual-build-el9 ]]; then hang "$created"; fi
		[[ $FAKE_MODE != no-guest || $created != resman-qual-el9 ]] || exit 125
		;;
	"exec "*)
		case $name in
			is-system-running) echo running ;;
			/qual/ldap.sh) cat >/dev/null; echo certificate ;;
			/qual/guest.sh)
				read -r password
				[[ $password == Q-* ]]
				guest=${3#resman-qual-}
				if [[ $FAKE_MODE == hang ]]; then hang "$3"; fi
				if [[ $FAKE_MODE == no-limits && $guest == el9 ]]; then
					printf 'installation\tPASS\t1\tdetail\nenforcement\tFAIL\t1\tdetail\n' >"$RESMAN_QUAL_ROOT/evidence/$guest/results.tsv"
					exit 77
				fi
				while IFS=$'\t' read -r scenario _; do
					result=PASS
					if [[ $guest-$scenario == el9-kill-web ]]; then
						case $FAKE_MODE in
							fail) result=FAIL ;;
							blocked) result=BLOCKED ;;
							unknown) result=pass ;;
							missing-scenario) continue ;;
							twice) printf '%s\tPASS\t1\tfirst\n' "$scenario" ;;
							guest-ends) exit 1 ;;
						esac
					fi
					printf '%s\t%s\t1\tdetail\n' "$scenario" "$result"
				done <"$RESMAN_QUAL_ROOT/scenarios.tsv" >"$RESMAN_QUAL_ROOT/evidence/$guest/results.tsv"
				;;
		esac
		;;
	*) echo "unexpected: $*" >>"$FAKE/unexpected"; exit 99 ;;
esac
E2
chmod +x "$scratch/bin"/*
export PATH=$scratch/bin:$PATH RESMAN_QUAL_ROOT=$scratch/host/resman-qual QUAL_EVIDENCE_ROOT=$scratch/evidence

# Invented names of objects that belong to somebody else.
readonly foreign='another-box.container
another-net.network
localhost+other.image'
prepare_host() {
	rm -rf -- "${scratch:?}/fake" "${scratch:?}/host" "${scratch:?}/evidence"
	mkdir -p "$scratch/fake/state" "$scratch/host"
	export FAKE=$scratch/fake FAKE_MODE=$1
	while read -r object; do touch "$FAKE/state/$object"; done <<<"$foreign"
}
run_harness() { "$script_dir/run.sh" run root@host "$scratch/new" "$scratch/old" >"$scratch/output" 2>&1; }
# Nothing of the run is left, and nothing else was touched.
host_is_clean() {
	[[ $(cd "$FAKE/state" && printf '%s\n' * | LC_ALL=C sort) == "$foreign" ]] || fail "$1: other objects than before: $(ls "$FAKE/state")"
	[[ ! -e $RESMAN_QUAL_ROOT ]] || fail "$1: the directory on the host is left"
	[[ ! -e $FAKE/unexpected ]] || fail "$1: $(cat "$FAKE/unexpected")"
	! grep -q prune "$FAKE/calls" || fail "$1: prune was called"
}
cell() { awk -F '\t' -v name="$1" '$1 == name {print $3}' "$scratch"/evidence/r*/matrix.tsv; }

# mode, exit status, result of kill-web on EL9, result of the next scenario there
while read -r mode status first second; do
	prepare_host "$mode"
	actual=0
	run_harness || actual=$?
	[[ $actual == "$status" ]] || fail "$mode: exit status $actual, want $status"
	[[ $(cell kill-web) == "$first" && $(cell kill-daemon) == "$second" ]] || fail "$mode: wrong matrix"
	(cd "$scratch"/evidence/r* && sha256sum --quiet --check SHA256SUMS) || fail "$mode: checksums"
	host_is_clean "$mode"
done <<'E2'
pass 0 PASS PASS
fail 1 FAIL PASS
twice 1 FAIL PASS
unknown 1 FAIL PASS
blocked 77 BLOCKED PASS
missing-scenario 77 BLOCKED PASS
guest-ends 77 BLOCKED BLOCKED
no-guest 77 BLOCKED BLOCKED
no-limits 1 BLOCKED BLOCKED
E2

# An interrupt removes everything, while images are built and while guests run. The run does
# not count.
for mode in hang-build hang; do
	prepare_host "$mode"
	"$script_dir/run.sh" run root@host "$scratch/new" "$scratch/old" >"$scratch/output" 2>&1 &
	run=$!
	for _ in $(seq 300); do [[ ! -e $FAKE/hanging ]] || break; sleep 0.1; done
	[[ -e $FAKE/hanging ]] || fail "interrupt ($mode): the run did not come so far"
	kill -TERM "$run"
	status=0
	wait "$run" || status=$?
	[[ $status == 1 ]] || fail "interrupt ($mode): exit status $status"
	host_is_clean "interrupt ($mode)"
done

# So does an interrupt while the run creates its directory, before it knows the result.
prepare_host hang-lock
"$script_dir/run.sh" run root@host "$scratch/new" "$scratch/old" >"$scratch/output" 2>&1 &
run=$!
for _ in $(seq 300); do [[ ! -e $FAKE/hanging ]] || break; sleep 0.1; done
kill -TERM "$run"
touch "$FAKE/go-on"
status=0
wait "$run" || status=$?
[[ $status == 1 ]] || fail "interrupt (lock): exit status $status"
host_is_clean "interrupt (lock)"

# A lost connection ends the run on the host too.
prepare_host hang
mkdir -p "$RESMAN_QUAL_ROOT"/evidence/{el8,el9,el10,deb12}
cp -r "$script_dir"/{run.sh,scenarios.tsv,images} "$RESMAN_QUAL_ROOT/"
status=0
bash "$RESMAN_QUAL_ROOT/run.sh" host </dev/null >"$scratch/output" 2>&1 || status=$?
[[ $status == 143 && ! -e $RESMAN_QUAL_ROOT/pid ]] || fail "lost connection: exit status $status"
bash "$RESMAN_QUAL_ROOT/run.sh" clean
host_is_clean "lost connection"

# "clean" ends a run that is still active.
prepare_host hang
mkdir -p "$RESMAN_QUAL_ROOT"/evidence/{el8,el9,el10,deb12}
cp -r "$script_dir"/{run.sh,scenarios.tsv,images} "$RESMAN_QUAL_ROOT/"
touch "$RESMAN_QUAL_ROOT/recipes"
mkfifo "$scratch/hold"
bash "$RESMAN_QUAL_ROOT/run.sh" host <>"$scratch/hold" >"$scratch/output" 2>&1 &
run=$!
for _ in $(seq 300); do [[ ! -e $FAKE/hanging ]] || break; sleep 0.1; done
bash "$RESMAN_QUAL_ROOT/run.sh" clean
status=0
wait "$run" || status=$?
[[ $status == 143 ]] || fail "clean of an active run: exit status $status"
host_is_clean "clean of an active run"

# The PID file of a dead run may name an unrelated process by now. That one survives.
for command in "sleep 60" "bash -c 'sleep 60; :' $RESMAN_QUAL_ROOT/run.sh host"; do
	prepare_host pass
	mkdir -p "$RESMAN_QUAL_ROOT"
	touch "$FAKE/state/resman-qual-el8.container"
	eval "$command 2>/dev/null &"
	bystander=$!
	echo "$bystander" >"$RESMAN_QUAL_ROOT/pid"
	timeout 20 bash "$script_dir/run.sh" clean || fail "stale PID: clean ends with status $?"
	kill -0 "$bystander" 2>/dev/null || fail "stale PID: clean has ended an unrelated process"
	pkill -P "$bystander" || true
	kill "$bystander" 2>/dev/null || true
	wait "$bystander" 2>/dev/null || true
	host_is_clean "stale PID"
done

# Kept images are used again as long as their recipe is the same.
cp -r "$script_dir" "$scratch/harness"
built() { # EXPECTED_IMAGES EXPECTED_BASES TEXT
	local images bases
	: >"$FAKE/calls"
	QUAL_KEEP_IMAGES=1 "$scratch/harness/run.sh" run root@host "$scratch/new" "$scratch/old" >"$scratch/output" 2>&1 || fail "$3: exit status $?"
	images=$(sed -n 's/^run --name resman-qual-build-\([a-z0-9]*\) .*/\1/p' "$FAKE/calls" | sort | xargs)
	bases=$(sed -n 's/^save .*docker-archive \(.*\)$/\1/p' "$FAKE/calls" | wc -l)
	[[ $images == "$1" && $bases == "$2" ]] || fail "$3: built '$images', loaded $bases base images"
	rm -r -- "${scratch:?}/evidence"
}
prepare_host pass
built "deb12 el10 el8 el9 ldap" 4 "first run"
built "" 0 "same recipe"
echo '# changed' >>"$scratch/harness/images/ldap.sh"
built "ldap" 1 "changed script"
echo sha256:1 >"$FAKE/digest"
built "deb12 el10 el8 el9 ldap" 4 "changed base images"
run_harness || fail "last run: exit status $?"
host_is_clean "last run"

# Another run on the host is left alone.
prepare_host pass
mkdir -p "$RESMAN_QUAL_ROOT"
touch "$FAKE/state/resman-qual-el8.container"
status=0
run_harness || status=$?
[[ $status == 77 && -d $RESMAN_QUAL_ROOT && -e $FAKE/state/resman-qual-el8.container ]] || fail "other run: exit status $status"

# Changed packages are not tested.
echo changed >"$scratch/new/resman.rpm"
status=0
run_harness || status=$?
[[ $status == 77 ]] || fail "changed package: exit status $status"

# holds JOURNAL FAMILY: the conditions of guest.sh on the reasons, asked of a retained journal.
eval "$(grep -E '^(journal_has|checked|rechecked)\(\)|^readonly account_expired=' "$script_dir/guest.sh")"
export recheck_from=0
# shellcheck disable=SC2329  # Called by journal_has.
journal() { awk -v since="$(date -u -d "@${1%.*}" +%Y-%m-%dT%H:%M:%S)" 'substr($1, 1, 19) >= since' "$retained"; }
holds() {
	retained=$1
	# shellcheck disable=SC2154  # From guest.sh.
	local login=$account_expired upgraded
	[[ $2 != deb12 ]] || login='account management: Authentication failure'
	# The second sign-in of keeper is the last step before the start without the daemon.
	upgraded=$(grep 'Sign-in accepted.*account=keeper' "$retained" | sed -n '2s/ .*//p')
	# shellcheck disable=SC2154
	journal_has "$(date -d "$upgraded" +%s)" 'Listener settings are not available' && checked 0 refused "$login" login expired \
		&& rechecked expired refused "$account_expired" && rechecked leaver refused "$no_group" \
		&& checked 0 unavailable '' recheck dana
}

# The retained evidence is intact, belongs to these scenarios and gives the same matrix.
shopt -s nullglob
archives=0
for archive in "$script_dir"/evidence/*/; do
	(cd "$archive" && sha256sum --quiet --check SHA256SUMS) || fail "$archive: checksums"
	cp -r "$archive" "$scratch/archive"
	status=0
	"$script_dir/run.sh" matrix "$scratch/archive" || status=$?
	cmp "$archive/matrix.tsv" "$scratch/archive/matrix.tsv" || fail "$archive: the matrix does not follow from the results"
	case $status in 0) result=PASS ;; 77) result=BLOCKED ;; *) result=FAIL ;; esac
	grep -qx "result=$result" "$archive/request.txt" || fail "$archive: recorded result is not $result"
	for guest in el8 el9 el10 deb12; do
		holds "$archive/$guest/report-journal.txt" "$guest" || fail "$archive: the journal of $guest does not meet the conditions of guest.sh"
		# Another outcome or reason at one place, and they do not hold.
		for change in 's/outcome=unavailable/outcome=refused/' 's/outcome=unavailable/outcome=accepted/' \
			'/operation=recheck user=expired/s/account has expired/is unknown/' '/operation=recheck user=leaver/s/no allowed group/a group/' \
			'/operation=login user=expired/s/account management/authentication/' '/Listener settings are not available/d'; do
			sed "$change" "$archive/$guest/report-journal.txt" >"$scratch/changed"
			! cmp -s "$archive/$guest/report-journal.txt" "$scratch/changed" || fail "$guest: '$change' changes nothing"
			! holds "$scratch/changed" "$guest" || fail "$guest: the conditions hold in spite of '$change'"
		done
	done
	rm -rf -- "${scratch:?}/archive"
	archives=$((archives + 1))
done
((archives > 0)) || fail "no retained evidence"

echo "PASS: node report harness contract"
