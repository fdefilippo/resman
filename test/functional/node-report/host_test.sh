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
	"image inspect") echo sha256:0 ;;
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
	"commit "* | "import "*) touch "$file.image" ;;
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

readonly foreign='localhost+other.image
podman.network
silo.container'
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

# A lost connection ends the run on the host too.
prepare_host hang
mkdir -p "$RESMAN_QUAL_ROOT"/evidence/{el8,el9,el10,deb12}
cp -r "$script_dir"/{run.sh,scenarios.tsv,images} "$RESMAN_QUAL_ROOT/"
status=0
bash "$RESMAN_QUAL_ROOT/run.sh" host </dev/null >"$scratch/output" 2>&1 || status=$?
[[ $status == 143 && ! -e $RESMAN_QUAL_ROOT/pid ]] || fail "lost connection: exit status $status"
bash "$RESMAN_QUAL_ROOT/run.sh" clean
host_is_clean "lost connection"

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
	rm -rf -- "${scratch:?}/archive"
	archives=$((archives + 1))
done
((archives > 0)) || fail "no retained evidence"

echo "PASS: node report harness contract"
