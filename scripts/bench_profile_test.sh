#!/usr/bin/env bash
# Checks scripts/bench-profile.sh with fake commands and fake files. It starts no real scope.
# Run it with: bash scripts/bench_profile_test.sh
set -euo pipefail
unset BENCH_PROFILE BENCH_ROOT BENCH_PROFILE_DRYRUN
unset BENCH_PROFILE_SYSFS BENCH_PROFILE_PROC BENCH_PROFILE_TMP
cd "$(dirname "$0")/.."
bp=scripts/bench-profile.sh
# shellcheck source=scripts/bench-profile.sh
source "$bp"

fail() { echo "bench_profile_test: FAIL $*" >&2; exit 1; }
expect() { [ "$2" = "$3" ] || fail "$1: got '$2', want '$3'"; }
has() { case "$2" in *"$3"*) ;; *) fail "$1: no '$3' in: $2" ;; esac; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# $tmp/sys holds the plain tools. It has no taskset and no systemd-run, as on macOS.
mkdir -p "$tmp/sys"
for t in bash cat env mkdir rm sed true; do ln -s "$(type -P "$t")" "$tmp/sys/$t"; done

# The profile table.
want_list='PROFILE      CORES  RAM
host         all    all
vps-1c512m   1      512 MiB
vps-1c1g     1      1 GiB
vps-1c2g     1      2 GiB
vps-2c2g     2      2 GiB
vps-2c4g     2      4 GiB (default)
vps-4c8g     4      8 GiB'
expect "list" "$(bash "$bp" list)" "$want_list"
expect "default" "$(bash "$bp" default)" "vps-2c4g"
for row in "host 0 0" "vps-1c512m 1 512" "vps-1c1g 1 1024" "vps-1c2g 1 2048" \
	"vps-2c2g 2 2048" "vps-2c4g 2 4096" "vps-4c8g 4 8192"; do
	expect "facts ${row%% *}" "$(bash "$bp" facts "${row%% *}")" "${row#* }"
done
expect "profile_facts" "$(profile_facts vps-1c1g)" "1 1024"

# A name must match a row exactly: no prefix, no glob, and no other case.
for name in vps-2c vps-2c4 'vps-*' HOST "vps-2c4g " ""; do
	set +e
	out="$(bash "$bp" facts "$name" 2>"$tmp/err")"
	rc=$?
	set -e
	expect "facts '$name' exit" "$rc" 1
	expect "facts '$name' stdout" "$out" ""
	expect "facts '$name' error" "$(cat "$tmp/err")" \
		"bench-profile: unknown profile \"$name\". Run make bench-profiles to see the profiles."
done

# A bad command line prints the usage and exits 2.
for args in "" "nope" "facts" "list x" "default x"; do
	set +e
	# shellcheck disable=SC2086
	bash "$bp" $args >/dev/null 2>"$tmp/err"
	rc=$?
	set -e
	expect "usage '$args' exit" "$rc" 2
	has "usage '$args'" "$(cat "$tmp/err")" "usage: bash scripts/bench-profile.sh list | default | facts <profile>"
done

# list, default, and facts need no taskset, no systemd-run, and no system file, as on macOS.
if [ -e "$tmp/sys/taskset" ] || [ -e "$tmp/sys/systemd-run" ]; then fail "the macOS PATH has taskset or systemd-run"; fi
expect "macOS list" "$(PATH="$tmp/sys" "$BASH" "$bp" list)" "$want_list"
expect "macOS default" "$(PATH="$tmp/sys" "$BASH" "$bp" default)" "vps-2c4g"
expect "macOS facts" "$(PATH="$tmp/sys" BENCH_PROFILE_SYSFS="$tmp/none" BENCH_PROFILE_PROC="$tmp/none" \
	"$BASH" "$bp" facts vps-2c4g)" "2 4096"

# ---- check ----

# The CPU lists.
expect "expand" "$(cpu_list_expand 0-3,8,10-11 | tr '\n' ' ')" "0 1 2 3 8 10 11 "
expect "count 0-23" "$(cpu_list_count 0-23)" 24
expect "count 0-3,8" "$(cpu_list_count 0-3,8)" 5
expect "count empty" "$(cpu_list_count "")" 0
mkdir -p "$tmp/mask/self"
printf 'Name:\tbash\nCpus_allowed_list:\t0-23\n' >"$tmp/mask/self/status"
expect "last 1 of 0-23" "$(BENCH_PROFILE_PROC="$tmp/mask" last_cpus 1)" "23"
expect "last 2 of 0-23" "$(BENCH_PROFILE_PROC="$tmp/mask" last_cpus 2)" "22,23"
printf 'Cpus_allowed_list:\t0-3,8-11\n' >"$tmp/mask/self/status"
expect "last 4 of 0-3,8-11" "$(BENCH_PROFILE_PROC="$tmp/mask" last_cpus 4)" "8,9,10,11"
expect "last 1 of 0-3,8-11" "$(BENCH_PROFILE_PROC="$tmp/mask" last_cpus 1)" "11"

# The probe reads the limits of its own control group.
mkdir -p "$tmp/cg/proc/self" "$tmp/cg/sysfs/user.slice/tether-bench-1.scope"
printf '0::/user.slice/tether-bench-1.scope\n' >"$tmp/cg/proc/self/cgroup"
printf 'Name:\tbash\nCpus_allowed_list:\t23\n' >"$tmp/cg/proc/self/status"
printf '1073741824\n' >"$tmp/cg/sysfs/user.slice/tether-bench-1.scope/memory.max"
printf '0\n' >"$tmp/cg/sysfs/user.slice/tether-bench-1.scope/memory.swap.max"
expect "probe" "$(BENCH_PROFILE_SYSFS="$tmp/cg/sysfs" BENCH_PROFILE_PROC="$tmp/cg/proc" \
	bash -c "$BENCH_PROFILE_PROBE" bench-profile)" "1073741824
0
23"

# The fakes. $tmp/bin has uname and systemctl. $tmp/scope has taskset and a systemd-run
# that prints the probe values and runs nothing.
mkdir -p "$tmp/bin" "$tmp/scope" "$tmp/ts" "$tmp/proc/self" "$tmp/disk" \
	"$tmp/sysfs/user.slice/user-1000.slice/user@1000.service" "$tmp/sysfs/nomem"
cat >"$tmp/bin/uname" <<'EOF'
#!/bin/sh
echo "${FAKE_UNAME:-Linux}"
EOF
cat >"$tmp/bin/systemctl" <<EOF
#!/bin/sh
case "\$*" in
*is-system-running*) echo "\${FAKE_STATE:-running}" ;;
*ControlGroup*) echo "\${FAKE_CG:-/user.slice/user-1000.slice/user@1000.service}" ;;
*stop*) echo "\$*" >>"$tmp/stops" ;;
esac
EOF
cat >"$tmp/scope/taskset" <<'EOF'
#!/bin/sh
shift 2
exec "$@"
EOF
cat >"$tmp/scope/systemd-run" <<EOF
#!/bin/sh
echo "\$*" >"$tmp/scope.args"
if [ -n "\${FAKE_SCOPE_RC:-}" ]; then exit "\$FAKE_SCOPE_RC"; fi
printf '%s\n' "\${FAKE_MEM_MAX:-4294967296}" "\${FAKE_SWAP_MAX:-0}" "\${FAKE_SCOPE_CPUS:-22-23}"
EOF
chmod +x "$tmp/bin/"* "$tmp/scope/"*
ln -s "$tmp/scope/taskset" "$tmp/ts/taskset"
printf 'cpu memory pids\n' >"$tmp/sysfs/user.slice/user-1000.slice/user@1000.service/cgroup.controllers"
printf 'cpu pids\n' >"$tmp/sysfs/nomem/cgroup.controllers"
full="$tmp/bin:$tmp/scope:$tmp/sys"
hint="Set BENCH_PROFILE=host to run with no limit."

# Runs check with the fakes. $1 is the PATH. The rest are the arguments of check.
check_with() {
	local path="$1"
	shift
	PATH="$path" BENCH_PROFILE_SYSFS="$tmp/sysfs" BENCH_PROFILE_PROC="$tmp/proc" \
		BENCH_PROFILE_TMP="$tmp/disk" "$BASH" "$bp" check "$@"
}
# Expects check vps-2c4g to fail with one line. $1 is the label, $2 the PATH, $3 the line.
fails_with() {
	local rc
	set +e
	check_with "$2" vps-2c4g >/dev/null 2>"$tmp/err"
	rc=$?
	set -e
	expect "$1 exit" "$rc" 1
	expect "$1 line" "$(cat "$tmp/err")" "$3"
}

# All seven items fail first. Each fix shows the next item, so the order is fixed.
export FAKE_UNAME=Darwin FAKE_STATE=offline FAKE_CG=/nomem FAKE_SWAP_MAX=max
printf 'Cpus_allowed_list:\t0\n' >"$tmp/proc/self/status"
printf 'MemTotal:        4194304 kB\n' >"$tmp/proc/meminfo"
fails_with "item 1" "$tmp/bin:$tmp/sys" "bench-profile: vps-2c4g needs Linux, not Darwin. $hint"
unset FAKE_UNAME
fails_with "item 2" "$tmp/bin:$tmp/sys" "bench-profile: vps-2c4g needs taskset and systemd-run --user. $hint"
fails_with "item 2, no systemd-run" "$tmp/bin:$tmp/ts:$tmp/sys" \
	"bench-profile: vps-2c4g needs taskset and systemd-run --user. $hint"
fails_with "item 3" "$full" \
	"bench-profile: vps-2c4g needs a running systemd --user manager, but its state is \"offline\". Log in to a session that starts systemd --user. $hint"
export FAKE_STATE=degraded
fails_with "item 4" "$full" \
	"bench-profile: vps-2c4g needs the memory controller of the systemd --user manager, but $tmp/sysfs/nomem/cgroup.controllers does not list it. Delegate the memory controller to user@.service. $hint"
unset FAKE_CG
fails_with "item 5" "$full" \
	"bench-profile: vps-2c4g needs 2 CPU threads, but this process can use 1. Run make bench-profiles to choose a smaller profile. $hint"
printf 'Name:\tbash\nCpus_allowed_list:\t0-23\n' >"$tmp/proc/self/status"
fails_with "item 6" "$full" \
	"bench-profile: vps-2c4g needs more than 4096 MiB of RAM, but MemTotal is 4096 MiB. Run make bench-profiles to choose a smaller profile. $hint"
printf 'MemTotal:       24000000 kB\nMemFree:        12000000 kB\n' >"$tmp/proc/meminfo"
fails_with "item 7" "$full" \
	"bench-profile: the test scope of vps-2c4g did not apply the limits: memory.max is 4294967296 (want 4294967296), memory.swap.max is max (want 0), CPU threads 2 (want 2). Check the memory delegation and the swap accounting of the kernel. $hint"
unset FAKE_SWAP_MAX
check_with "$full" vps-2c4g || fail "check with a degraded manager: exit $?"
unset FAKE_STATE
check_with "$full" vps-2c4g || fail "check with all items: exit $?"

# The probe runs with the properties of run.
args="$(cat "$tmp/scope.args")"
has "probe args" "$args" "--user --scope --quiet --collect --unit=tether-bench-"
has "probe args" "$args" "--description=tether bench vps-2c4g -p MemoryMax=4096M -p MemorySwapMax=0 -p OOMPolicy=continue -- env -u GOMAXPROCS -u GOMEMLIMIT -u OMP_NUM_THREADS -u OMP_THREAD_LIMIT TMPDIR=$tmp/disk GOTMPDIR=$tmp/disk taskset -c 22,23 bash -c "

# Item 7 compares each value of the probe.
FAKE_SCOPE_RC=1 fails_with "item 7, no scope" "$full" \
	"bench-profile: the test scope of vps-2c4g did not start: systemd-run exited with 1. Check that systemd --user can start a scope with OOMPolicy=continue. $hint"
FAKE_MEM_MAX=max fails_with "item 7, memory.max" "$full" \
	"bench-profile: the test scope of vps-2c4g did not apply the limits: memory.max is max (want 4294967296), memory.swap.max is 0 (want 0), CPU threads 2 (want 2). Check the memory delegation and the swap accounting of the kernel. $hint"
FAKE_SCOPE_CPUS=0-3 fails_with "item 7, CPUs" "$full" \
	"bench-profile: the test scope of vps-2c4g did not apply the limits: memory.max is 4294967296 (want 4294967296), memory.swap.max is 0 (want 0), CPU threads 4 (want 2). Check the memory delegation and the swap accounting of the kernel. $hint"

# host needs no item: no uname, no systemctl, and no probe.
rm -f "$tmp/scope.args"
FAKE_UNAME=Darwin check_with "$tmp/sys" host || fail "check host: exit $?"
if [ -e "$tmp/scope.args" ]; then fail "check host started a probe"; fi
set +e
check_with "$full" vps-2c 2>"$tmp/err"
rc=$?
set -e
expect "check unknown exit" "$rc" 1
expect "check unknown" "$(cat "$tmp/err")" \
	"bench-profile: unknown profile \"vps-2c\". Run make bench-profiles to see the profiles."

# The dry run prints the probe command and passes. It starts no scope.
out="$(FAKE_SCOPE_RC=1 BENCH_PROFILE_DRYRUN=1 check_with "$full" vps-1c1g)"
has "check dry run" "$out" "systemd-run --user --scope --quiet --collect --unit=tether-bench-"
has "check dry run" "$out" "-p MemoryMax=1024M -p MemorySwapMax=0 -p OOMPolicy=continue -- env -u GOMAXPROCS"
has "check dry run" "$out" "taskset -c 23 bash -c "
if [ -e "$tmp/scope.args" ]; then fail "the dry run of check started systemd-run"; fi

# ---- run ----

# The inner script writes the oom_kill count of its control group and passes the exit code on.
scope_dir="$tmp/inner/sysfs/user.slice/tether-bench-7.scope"
mkdir -p "$tmp/inner/proc/self" "$scope_dir"
printf '0::/user.slice/tether-bench-7.scope\n' >"$tmp/inner/proc/self/cgroup"
printf 'low 0\nhigh 0\nmax 2\noom 1\noom_kill 1\noom_group_kill 0\n' >"$scope_dir/memory.events"
inner() {
	BENCH_PROFILE_SYSFS="$tmp/inner/sysfs" BENCH_PROFILE_PROC="$tmp/inner/proc" \
		bash -c "$BENCH_PROFILE_INNER" bench-profile "$@"
}
set +e
inner "$tmp/inner.count" bash -c 'exit 7'
rc=$?
set -e
expect "inner exit" "$rc" 7
expect "inner count" "$(cat "$tmp/inner.count")" 1
printf 'oom 0\noom_kill 0\n' >"$scope_dir/memory.events"
inner "$tmp/inner.count" true || fail "inner with true: exit $?"
expect "inner count 0" "$(cat "$tmp/inner.count")" 0
(cd "$tmp/inner" && inner - true) || fail "inner with no count file: exit $?"
if [ -e "$tmp/inner/-" ]; then fail "inner wrote a file named -"; fi
rm "$scope_dir/memory.events"
inner "$tmp/inner.count" true || fail "inner with no memory.events: exit $?"
expect "inner count unknown" "$(cat "$tmp/inner.count")" ""

# host writes 0 to the count file and runs the command with no wrapper.
echo 9 >"$tmp/host.count"
bash "$bp" run host --oom-file "$tmp/host.count" -- true || fail "run host: exit $?"
expect "host count" "$(cat "$tmp/host.count")" 0
set +e
bash "$bp" run host -- bash -c 'exit 3'
rc=$?
set -e
expect "host exit" "$rc" 3
expect "host dry run" "$(BENCH_PROFILE_DRYRUN=1 bash "$bp" run host -- echo x)" "echo x "

# A vps-* dry run removes the old count file and prints the scope line.
printf 'Cpus_allowed_list:\t0-23\n' >"$tmp/proc/self/status"
run_dry() {
	PATH="$full" BENCH_PROFILE_DRYRUN=1 BENCH_PROFILE_PROC="$tmp/proc" \
		BENCH_PROFILE_TMP="$tmp/disk" "$BASH" "$bp" run "$@"
}
rm -f "$tmp/stops"
echo 5 >"$tmp/vps.count"
out="$(run_dry vps-1c1g --oom-file "$tmp/vps.count" -- go test -x)"
if [ -e "$tmp/vps.count" ]; then fail "run did not remove the old count file"; fi
has "run vps-1c1g" "$out" "systemd-run --user --scope --quiet --collect --unit=tether-bench-"
has "run vps-1c1g" "$out" "--description=tether\\ bench\\ vps-1c1g -p MemoryMax=1024M -p MemorySwapMax=0 -p OOMPolicy=continue -- env -u GOMAXPROCS -u GOMEMLIMIT -u OMP_NUM_THREADS -u OMP_THREAD_LIMIT TMPDIR=$tmp/disk GOTMPDIR=$tmp/disk taskset -c 23 bash -c "
has "run vps-1c1g" "$out" " bench-profile $tmp/vps.count go test -x "
out="$(run_dry vps-2c4g -- echo x)"
has "run vps-2c4g" "$out" "-p MemoryMax=4096M "
# Some bash versions escape the comma in the output of printf %q.
case "$out" in
*"taskset -c 22,23 bash -c "* | *"taskset -c 22\\,23 bash -c "*) ;;
*) fail "run vps-2c4g: no taskset -c 22,23 in: $out" ;;
esac
has "run vps-2c4g" "$out" " bench-profile - echo x "
if [ -e "$tmp/stops" ]; then fail "the dry run called systemctl stop"; fi

# With no BENCH_PROFILE_TMP, the disk temp folder is next to the Go build cache.
mkdir -p "$tmp/gobin"
cat >"$tmp/gobin/go" <<EOF
#!/bin/sh
if [ "\$*" = "env GOCACHE" ]; then echo "$tmp/gocache"; fi
EOF
chmod +x "$tmp/gobin/go"
out="$(PATH="$tmp/gobin:$full" BENCH_PROFILE_DRYRUN=1 BENCH_PROFILE_PROC="$tmp/proc" \
	"$BASH" "$bp" run vps-1c1g -- true)"
has "run tmp" "$out" "TMPDIR=$tmp/gocache/../tether-bench/tmp GOTMPDIR=$tmp/gocache/../tether-bench/tmp "

# A full vps-* run with a systemd-run that runs the command: the count, the exit code,
# the stop of the unit, and the disk temp folder.
mkdir -p "$tmp/exec"
cat >"$tmp/exec/systemd-run" <<'EOF'
#!/bin/sh
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
exec "$@"
EOF
chmod +x "$tmp/exec/systemd-run"
printf 'Cpus_allowed_list:\t0-23\n' >"$tmp/inner/proc/self/status"
printf 'oom 2\noom_kill 2\n' >"$scope_dir/memory.events"
set +e
PATH="$tmp/exec:$full" BENCH_PROFILE_SYSFS="$tmp/inner/sysfs" BENCH_PROFILE_PROC="$tmp/inner/proc" \
	BENCH_PROFILE_TMP="$tmp/disk2" "$BASH" "$bp" run vps-1c1g --oom-file "$tmp/run.count" -- bash -c 'exit 4'
rc=$?
set -e
expect "vps run exit" "$rc" 4
expect "vps run count" "$(cat "$tmp/run.count")" 2
has "vps run stop" "$(cat "$tmp/stops")" "--user stop tether-bench-"
if ! grep -Eq -- '--user stop tether-bench-[0-9]+\.scope' "$tmp/stops"; then fail "run did not stop the scope unit: $(cat "$tmp/stops")"; fi
if [ ! -d "$tmp/disk2" ]; then fail "run did not make the disk temp folder"; fi

# A bad run command line prints the usage and exits 2.
for args in "run" "run vps-1c1g echo x" "run vps-1c1g --" "run vps-1c1g --oom-file"; do
	set +e
	# shellcheck disable=SC2086
	bash "$bp" $args >/dev/null 2>&1
	rc=$?
	set -e
	expect "usage '$args' exit" "$rc" 2
done

echo "bench_profile_test: PASS"
