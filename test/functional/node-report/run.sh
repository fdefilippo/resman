#!/usr/bin/env bash
# Qualify the packaged node report in disposable systemd guests on a remote host.
#
#   run.sh run ROOT_AT_HOST PACKAGES PREVIOUS_PACKAGES   on the developer's machine
#   run.sh matrix EVIDENCE_DIRECTORY                     judge an evidence directory again
#   run.sh stale-images | host | clean                   on the qualification host, by "run"
#
# Exit status: 0 every scenario PASS, 1 at least one FAIL, 77 none failed but one is BLOCKED.
#
# Everything on the host has the prefix resman-qual- and is removed by its exact name.
# QUAL_KEEP_IMAGES=1 keeps the images for a next run; "clean" without it removes them. A kept
# image is built again when its base image or its script in images/ is another one.
set -Eeuo pipefail

# "clean" is also read from standard input, where BASH_SOURCE is empty.
script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]:-$0}")" && pwd)
readonly guests=(el8 el9 el10 deb12)
declare -rA bases=(
	[el8]=quay.io/rockylinux/rockylinux:8.10
	[el9]=quay.io/rockylinux/rockylinux:9.6
	[el10]=quay.io/rockylinux/rockylinux:10.0
	[deb12]=docker.io/library/debian:12
)
# Name, base image and script of every image.
readonly images='el8 el8 el.sh
el9 el9 el.sh
el10 el10 el.sh
deb12 deb12 debian.sh
ldap deb12 ldap.sh'
readonly recipe_label=resman.qual.recipe
readonly network=resman-qual-net directory=resman-qual-ldap
readonly guest_cpus=0.75 guest_memory=1g guest_seconds=1200
# Without --privileged the host's /proc/sys stays read-only and its devices stay hidden.
readonly guest_capabilities=SYS_ADMIN,AUDIT_WRITE,DAC_READ_SEARCH,SYS_PTRACE,SYS_RESOURCE,SYS_NICE
# Another path is for host_test.sh only.
readonly root=${RESMAN_QUAL_ROOT:-/root/resman-qual}

blocked() {
	echo "BLOCKED: $1" >&2
	exit 77
}

# --- judgement ---

# judge DIRECTORY: write matrix.tsv from the results of the guests and return the status.
# Only a line that says PASS counts as PASS. No line at all is BLOCKED.
judge() {
	local evidence=$1 status=0 scenario guest row result
	{
		printf 'scenario'
		printf '\t%s' "${guests[@]}"
		printf '\n'
		while IFS=$'\t' read -r scenario _; do
			row=$scenario
			for guest in "${guests[@]}"; do
				result=$(awk -F '\t' -v name="$scenario" '$1 == name {n++; result = $2}
					END {print (n == 0 ? "BLOCKED" : (n > 1 ? "FAIL" : result))}' "$evidence/$guest/results.tsv" 2>/dev/null) || result=BLOCKED
				case $result in PASS | BLOCKED) ;; *) result=FAIL ;; esac
				row+=$'\t'$result
			done
			printf '%s\n' "$row"
		done <"$script_dir/scenarios.tsv"
	} >"$evidence/matrix.tsv"
	if grep -q $'\tBLOCKED' "$evidence/matrix.tsv"; then status=77; fi
	if grep -q $'\tFAIL' "$evidence/matrix.tsv"; then status=1; fi
	return "$status"
}

result_name() {
	case $1 in 0) echo PASS ;; 77) echo BLOCKED ;; *) echo FAIL ;; esac
}

# --- on the qualification host ---

objects() { printf 'resman-qual-%s\n' "${guests[@]}" ldap "${guests[@]/#/build-}" build-ldap; }

# remove_objects removes what a run creates, by exact name, and reports what remains.
remove_objects() {
	local name failed=0
	while read -r name; do
		! podman container exists "$name" || podman rm -f -t 0 "$name" >/dev/null || failed=1
	done < <(objects)
	! podman network exists "$network" || podman network rm "$network" >/dev/null || failed=1
	if [[ ${QUAL_KEEP_IMAGES:-0} != 1 ]]; then
		while read -r name; do
			remove_image "$name" || failed=1
		done < <(objects; printf 'resman-qual-base-%s\n' "${guests[@]}")
	fi
	return "$failed"
}

# shellcheck disable=SC2329  # Called by the trap.
host_cleanup() {
	local status=$? job
	trap - EXIT
	trap '' INT TERM HUP
	set +e
	for job in $(jobs -p); do kill "$job" 2>/dev/null; done
	remove_objects || { echo "some objects could not be removed" >&2; status=1; }
	wait
	# The next step of the caller reads the evidence, then "clean" removes this directory.
	rm -f -- "$root/pid"
	exit "$status"
}

remove_image() { ! podman image exists "localhost/$1" || podman rmi "localhost/$1" >/dev/null; }

# stale_images removes the kept images that were made from another recipe, together with
# their base images, and prints the base images that are needed to build them again.
stale_images() {
	local name base recipe found needed=''
	while read -r name base recipe; do
		found=$(podman image inspect --format "{{index .Labels \"$recipe_label\"}}" "localhost/resman-qual-$name" 2>/dev/null) || found=
		[[ $found != "$recipe" ]] || continue
		remove_image "resman-qual-$name"
		[[ " $needed" == *" $base "* ]] || needed+="$base "
	done <"$root/recipes"
	for base in $needed; do
		remove_image "resman-qual-base-$base"
		echo "$base"
	done
}

# build_image NAME BASE SCRIPT COMMAND: a named container instead of "podman build", whose
# working containers and processes would survive an interrupt.
build_image() {
	local name=$1 image=localhost/resman-qual-$1 builder=resman-qual-build-$1
	local run=(podman run --name "$builder" --log-driver none --cpus "$guest_cpus" -v "$root:/qual:ro") label
	label="LABEL $recipe_label=$(awk -v name="$name" '$1 == name {print $3}' "$root/recipes")"
	! podman image exists "$image" || return 0
	if [[ $3 == debian.sh ]]; then
		"${run[@]}" --cap-add SYS_ADMIN,MKNOD "localhost/resman-qual-base-$2" sh "/qual/images/$3" \
			| podman import -q --change "CMD $4" --change "$label" - "$image"
	else
		"${run[@]}" "localhost/resman-qual-base-$2" sh "/qual/images/$3" && podman commit -q --change "CMD $4" --change "$label" "$builder" "$image"
	fi >"$root/build-$name.log" 2>&1 \
		|| { echo "image $name cannot be built:" >&2; tail -n 5 "$root/build-$name.log" >&2; return 1; }
	podman rm "$builder" >/dev/null
}

booted() { [[ $(podman exec "$1" systemctl is-system-running 2>/dev/null) =~ ^(running|degraded)$ ]]; }

run_guest() { # GUEST PASSWORD
	local guest=$1 name=resman-qual-$1 evidence=$root/evidence/$1 status=0 end=$((SECONDS + 60))
	podman run -d --name "$name" --log-driver none --hostname "$guest.qual.test" --network "$network" --dns-search=. \
		--systemd=always --cgroupns=private --cpus "$guest_cpus" --memory "$guest_memory" --pids-limit 1024 \
		--cap-add "$guest_capabilities" -v "$root:/qual:ro" -v "$evidence:/evidence" \
		"localhost/resman-qual-$guest" >/dev/null || { echo "$guest: the guest cannot start" >&2; return 77; }
	until booted "$name"; do
		((SECONDS < end)) || { echo "$guest: systemd is not ready after 60 s" >&2; return 77; }
		sleep 0.5
	done
	timeout "$guest_seconds" podman exec -i "$name" /qual/guest.sh <<<"$2" >"$evidence/run.log" 2>&1 || status=$?
	((status == 0)) || echo "$guest: guest.sh ended with status $status" >&2
	return "$status"
}

host_environment() {
	local guest
	echo "podman=$(podman version --format '{{.Client.Version}}')"
	echo "kernel=$(uname -r)"
	echo "cpus=$(nproc)"
	echo "memory_kib=$(awk '/^MemTotal:/ {print $2}' /proc/meminfo)"
	echo "cgroup_mount=$(awk '$3 == "cgroup2" {print $2, $3, $4; exit}' /proc/mounts)"
	echo "cgroup_controllers=$(cat /sys/fs/cgroup/cgroup.controllers)"
	echo "guest_limits=cpus $guest_cpus, memory $guest_memory, pids 1024"
	echo "guest_capabilities=$guest_capabilities, in addition to the default ones"
	for guest in "${guests[@]}" ldap; do
		echo "image_$guest=$(podman image inspect --format '{{.Id}}' "localhost/resman-qual-$guest")"
	done
}

run_host() {
	local guest password status=0 name base script command
	command -v podman >/dev/null || blocked "podman is not installed"
	[[ -r /sys/fs/cgroup/cgroup.controllers ]] || blocked "the host has no cgroup v2"
	while read -r guest; do
		! podman container exists "$guest" || blocked "the container $guest of another run exists"
	done < <(objects)
	echo "$$" >"$root/pid"
	trap host_cleanup EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM HUP
	# The caller holds standard input open. Its end means that the caller is gone.
	{ cat >/dev/null; kill -TERM "$$"; } <&0 &

	# One at a time, so that a run loads the host little. In the background, because a signal
	# interrupts "wait" but not a command in the foreground.
	while read -r name base script; do
		command='["/sbin/init"]'
		[[ $name != ldap ]] || command='["sleep", "infinity"]'
		build_image "$name" "$base" "$script" "$command" & wait "$!" || status=77
	done <<<"$images"
	((status == 0)) || blocked "an image is missing"
	host_environment >"$root/evidence/host.txt"

	podman network create "$network" >/dev/null
	password=Q-$(openssl rand -hex 12)
	podman run -d --name "$directory" --log-driver none --network "$network" --network-alias ldap.qual.test --dns-search=. \
		--cpus 0.5 --memory 256m --pids-limit 128 -v "$root:/qual:ro" localhost/resman-qual-ldap >/dev/null
	podman exec -i "$directory" /qual/ldap.sh <<<"$password" >"$root/ldap.crt" || blocked "the directory server does not start"

	for guest in "${guests[@]}"; do
		run_guest "$guest" "$password" & wait "$!" || status=77
	done
	return "$status"
}

# is_run PID: whether that process is "run.sh host" of this directory. After a reboot or a
# SIGKILL of the run the file is left, and its number may be that of an unrelated process.
is_run() {
	local arguments=()
	[[ $1 =~ ^[1-9][0-9]*$ ]] || return 1
	{ mapfile -d '' -t arguments <"/proc/$1/cmdline"; } 2>/dev/null || return 1
	[[ ${arguments[1]:-} == "$root/run.sh" && ${arguments[2]:-} == host ]]
}

# clean ends a run that is still active, waits for it, and leaves nothing behind.
clean_host() {
	local pid end=$((SECONDS + 90))
	if [[ -s $root/pid ]]; then
		pid=$(<"$root/pid")
		! is_run "$pid" || kill -TERM "$pid" 2>/dev/null || true
		while [[ -e $root/pid ]] && is_run "$pid"; do
			((SECONDS < end)) || { echo "run $pid does not end" >&2; return 1; }
			sleep 0.2
		done
	fi
	remove_objects || return 1
	case $root in
		/*/resman-qual) rm -rf -- "${root:?}" ;;
		*) echo "refusing to remove the unexpected path $root" >&2; return 1 ;;
	esac
}

# --- on the developer's machine ---

on_host() { ssh -o BatchMode=yes "$remote" "$@"; }

# shellcheck disable=SC2329  # Called by the trap.
collect() {
	local status=$? judged=0 cleanup=PASS
	trap - EXIT
	trap '' INT TERM
	set +e
	[[ -z $ssh_pid ]] || kill "$ssh_pid" 2>/dev/null
	if [[ $lock == asked ]]; then
		# The run ended while it created the directory: the host knows whether it did.
		case $(on_host "cat '$root/owner' 2>/dev/null || echo nobody" </dev/null) in
			"$owner") lock=held ;;
			'') echo "the host does not say whether this run has left $root there" >&2; cleanup=FAIL status=1 ;;
		esac
	fi
	if [[ $lock == held ]]; then
		on_host "tar -C '$root' -cf - evidence" </dev/null | tar --no-same-owner --strip-components=1 -C "$evidence" -xf - || status=1
		# From here, because the copy on the host may be missing or incomplete.
		on_host "QUAL_KEEP_IMAGES=${QUAL_KEEP_IMAGES:-0} bash -s clean" <"$script_dir/run.sh" || { cleanup=FAIL status=1; }
	fi
	judge "$evidence"
	judged=$?
	# An interrupted run is no evidence, whatever its guests had reached.
	case $status in 0 | 77) ((judged == 0)) || status=$judged ;; *) status=1 ;; esac
	{
		echo "cleanup=$cleanup"
		echo "seconds=$SECONDS"
		echo "result=$(result_name "$status")"
	} >>"$evidence/request.txt"
	(cd "$evidence" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum) >"$evidence.sums" \
		&& mv -- "$evidence.sums" "$evidence/SHA256SUMS"
	cat "$evidence/matrix.tsv"
	echo "$(result_name "$status"): $evidence"
	exit "$status"
}

need_packages() { # DIRECTORY
	[[ -f $1/SHA256SUMS ]] || blocked "$1 has no SHA256SUMS"
	(cd "$1" && sha256sum --quiet --check SHA256SUMS) || blocked "the packages in $1 differ from SHA256SUMS"
}

run_local() {
	remote=${1:?usage: run.sh run ROOT_AT_HOST PACKAGES PREVIOUS_PACKAGES}
	local new=${2:?PACKAGES is missing} old=${3:?PREVIOUS_PACKAGES is missing} guest status=0 hold run_id name base script digest needed
	lock=none ssh_pid=
	need_packages "$new"
	need_packages "$old"
	run_id=r$(date -u +%Y%m%d%H%M%S)
	owner=$run_id.$$.$RANDOM$RANDOM
	evidence=${QUAL_EVIDENCE_ROOT:-$script_dir/../../../build/functional/node-report}/$run_id
	mkdir -p "$evidence"
	evidence=$(cd "$evidence" && pwd)
	{
		echo "run_id=$run_id"
		echo "command=test/functional/node-report/run.sh run root@QUALIFICATION_HOST PACKAGES PREVIOUS_PACKAGES"
		echo "revision=$(git -C "$script_dir" rev-parse HEAD)"
		(cd "$script_dir" && sha256sum run.sh guest.sh ldap.sh checks.py scenarios.tsv images/* | sed 's/^/harness_sha256=/')
		(cd "$new" && sed 's/^/package_sha256=/' SHA256SUMS | grep -v '\.src\.rpm$')
		(cd "$old" && sed 's/^/previous_package_sha256=/' SHA256SUMS | grep -v '\.src\.rpm$')
	} >"$evidence/request.txt"
	trap collect EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM

	on_host true </dev/null || blocked "the qualification host does not answer"
	# mkdir is the lock: only one run owns the directory.
	lock=asked
	on_host "mkdir -m 0700 '$root' && echo '$owner' >'$root/owner'" </dev/null || blocked "$root exists on the host: another run is active, or \"run.sh clean\" is needed there"
	lock=held
	tar -C "$script_dir" -cf - run.sh guest.sh ldap.sh checks.py scenarios.tsv images | on_host "tar --no-same-owner -C '$root' -xf -"
	for guest in new old; do
		tar -C "${!guest}" --exclude='*.src.rpm' -cf - . | on_host "mkdir '$root/$guest' && tar --no-same-owner -C '$root/$guest' -xf -"
	done
	on_host "mkdir -p $(printf "'$root/evidence/%s' " "${guests[@]}")" </dev/null
	for guest in "${guests[@]}"; do
		digest=$(sudo -n podman image inspect --format '{{.Digest}}' "${bases[$guest]}" 2>/dev/null) || blocked "pull ${bases[$guest]} on this machine first"
		echo "base_$guest=${bases[$guest]} $digest" >>"$evidence/request.txt"
	done
	while read -r name base script; do
		digest=$({ grep "^base_$base=" "$evidence/request.txt"; cat "$script_dir/images/$script"; } | sha256sum | cut -c1-64)
		echo "$name $base $digest"
	done <<<"$images" | on_host "cat >'$root/recipes'"
	needed=$(on_host "bash '$root/run.sh' stale-images" </dev/null) || blocked "the kept images cannot be checked"
	for guest in $needed; do
		sudo -n podman save --format docker-archive "${bases[$guest]}" 2>/dev/null \
			| python3 -I "$script_dir/rename_archive.py" "localhost/resman-qual-base-$guest:latest" \
			| on_host "podman load -q" >/dev/null || blocked "${bases[$guest]} cannot be loaded on the host"
	done

	# An open pipe as standard input: the host ends the run when this process is gone.
	exec {hold}<> <(:)
	ssh -o BatchMode=yes "$remote" "QUAL_KEEP_IMAGES=${QUAL_KEEP_IMAGES:-0} bash '$root/run.sh' host" <&"$hold" &
	ssh_pid=$!
	wait "$ssh_pid" || status=$?
	ssh_pid=
	return "$status"
}

case ${1:-} in
	run) shift; run_local "$@" ;;
	stale-images) stale_images ;;
	host) run_host ;;
	clean) clean_host ;;
	matrix) judge "${2:?usage: run.sh matrix EVIDENCE_DIRECTORY}" ;;
	*) sed -n '2,13s/^# \{0,1\}//p' "${BASH_SOURCE[0]}" >&2; exit 2 ;;
esac
