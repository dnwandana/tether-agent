#!/usr/bin/env bash
# Defines the benchmark profiles and runs one command with the limits of a profile.
#
#   bash scripts/bench-profile.sh list | default | facts <profile> | check <profile> | run <profile> [--oom-file <path>] -- <command> [<arg>...]
#
# A vps-* profile limits the CPU threads with taskset and the RAM with a systemd-run --user
# scope that has no swap. The profile host sets no limit. The commands list, default, and facts
# use only bash builtins and read no system file, so they work on macOS.
# Only the tests set BENCH_PROFILE_SYSFS, BENCH_PROFILE_PROC, BENCH_PROFILE_TMP, and
# BENCH_PROFILE_DRYRUN.
set -euo pipefail
export LC_ALL=C

BENCH_PROFILE_DEFAULT=vps-2c4g

# One line for each profile: the name, the core limit, and the RAM limit in MiB.
# 0 means no limit.
BENCH_PROFILE_TABLE='host 0 0
vps-1c512m 1 512
vps-1c1g 1 1024
vps-1c2g 1 2048
vps-2c2g 2 2048
vps-2c4g 2 4096
vps-4c8g 4 8192'

usage() {
	echo "usage: bash scripts/bench-profile.sh list | default | facts <profile> | check <profile> | run <profile> [--oom-file <path>] -- <command> [<arg>...]" >&2
	exit 2
}

# Prints "<cores> <mem_mib>" for a profile. The name must match a row exactly.
profile_facts() {
	local want="$1" name cores mem
	while read -r name cores mem; do
		if [ "$name" = "$want" ]; then
			echo "$cores $mem"
			return 0
		fi
	done <<<"$BENCH_PROFILE_TABLE"
	echo "bench-profile: unknown profile \"$want\". Run make bench-profiles to see the profiles." >&2
	return 1
}

# Prints a RAM size in GiB when the size is a whole number of GiB, else in MiB.
ram_text() {
	local mib="$1"
	if [ $((mib % 1024)) -eq 0 ]; then
		echo "$((mib / 1024)) GiB"
	else
		echo "$mib MiB"
	fi
}

cmd_list() {
	local name cores mem cores_text ram suffix
	printf '%-13s%-7s%s\n' PROFILE CORES RAM
	while read -r name cores mem; do
		suffix=""
		if [ "$name" = "$BENCH_PROFILE_DEFAULT" ]; then suffix=" (default)"; fi
		if [ "$cores" -eq 0 ]; then
			cores_text=all
			ram=all
		else
			cores_text="$cores"
			ram="$(ram_text "$mem")"
		fi
		printf '%-13s%-7s%s\n' "$name" "$cores_text" "$ram$suffix"
	done <<<"$BENCH_PROFILE_TABLE"
}

# Prints each CPU of a list such as 0-3,8,10-11 on its own line, in order.
cpu_list_expand() {
	local IFS=, part lo hi i
	for part in $1; do
		case "$part" in
		"") ;;
		*-*)
			lo="${part%-*}"
			hi="${part#*-}"
			i="$lo"
			while [ "$i" -le "$hi" ]; do
				echo "$i"
				i=$((i + 1))
			done
			;;
		*) echo "$part" ;;
		esac
	done
}

# Prints the count of the CPUs of a list.
cpu_list_count() {
	local n=0 cpu
	while read -r cpu; do
		n=$((n + 1))
	done < <(cpu_list_expand "$1")
	echo "$n"
}

# Prints the CPU list that this process may use. The script does not use nproc, because GNU
# nproc follows OMP_NUM_THREADS.
affinity_list() {
	local key value list=""
	while read -r key value; do
		if [ "$key" = "Cpus_allowed_list:" ]; then list="$value"; fi
	done 2>/dev/null <"${BENCH_PROFILE_PROC:-/proc}/self/status" || true
	echo "$list"
}

# Prints the last N CPUs of the affinity list, joined with commas. CPU 0 takes more
# interrupts than the other CPUs.
last_cpus() {
	local want="$1" total skip=0 idx=0 cpu out=""
	total="$(cpu_list_count "$(affinity_list)")"
	if [ "$total" -gt "$want" ]; then skip=$((total - want)); fi
	while read -r cpu; do
		if [ "$idx" -ge "$skip" ]; then out="${out:+$out,}$cpu"; fi
		idx=$((idx + 1))
	done < <(cpu_list_expand "$(affinity_list)")
	echo "$out"
}

# Prints a check error on stderr and returns 0. The caller returns 1 after it, so a test that
# sources this file does not stop on set -e.
check_err() {
	echo "bench-profile: $1. Set BENCH_PROFILE=host to run with no limit." >&2
}

# Prints the temp folder on the disk. Files in a tmpfs /tmp count against MemoryMax.
scope_tmp() {
	if [ -n "${BENCH_PROFILE_TMP:-}" ]; then
		echo "$BENCH_PROFILE_TMP"
	else
		echo "$(go env GOCACHE)/../tether-bench/tmp"
	fi
}

# Prints a command with printf %q and a newline.
print_cmd() {
	printf '%q ' "$@"
	echo
}

# Sets the array SCOPE to the command prefix that runs a command with the limits of a
# vps-* profile. Go takes GOMAXPROCS and its memory limit from the CPU mask, as on a VPS.
build_scope() {
	local profile="$1" cores="$2" mem="$3" tmp cpus
	tmp="$(scope_tmp)"
	cpus="$(last_cpus "$cores")"
	if [ -z "${BENCH_PROFILE_DRYRUN:-}" ]; then mkdir -p "$tmp"; fi
	SCOPE=(systemd-run --user --scope --quiet --collect
		"--unit=tether-bench-$$" "--description=tether bench $profile"
		-p "MemoryMax=${mem}M" -p MemorySwapMax=0 -p OOMPolicy=continue --
		env -u GOMAXPROCS -u GOMEMLIMIT -u OMP_NUM_THREADS -u OMP_THREAD_LIMIT
		"TMPDIR=$tmp" "GOTMPDIR=$tmp"
		taskset -c "$cpus")
}

# Runs in the test scope of check. Prints memory.max, memory.swap.max, and the
# Cpus_allowed_list value of the scope, one on each line.
# shellcheck disable=SC2016
BENCH_PROFILE_PROBE='sysfs="${BENCH_PROFILE_SYSFS:-/sys/fs/cgroup}"
proc="${BENCH_PROFILE_PROC:-/proc}"
cg="" max="" swap="" cpus=""
while IFS= read -r line; do
	case "$line" in 0::*) cg="${line#0::}" ;; esac
done 2>/dev/null <"$proc/self/cgroup"
read -r max 2>/dev/null <"$sysfs$cg/memory.max"
read -r swap 2>/dev/null <"$sysfs$cg/memory.swap.max"
while read -r key value; do
	if [ "$key" = "Cpus_allowed_list:" ]; then cpus="$value"; fi
done 2>/dev/null <"$proc/self/status"
printf "%s\n" "$max" "$swap" "$cpus"'

# Checks that this PC can apply a profile. Prints one line on stderr and returns 1 for the
# first item that is missing. The profile host needs no item.
cmd_check() {
	local profile="$1" facts cores mem os state cg file controllers key value
	local count total_kb=0 want rc=0 out max="" swap="" list=""
	facts="$(profile_facts "$profile")" || return 1
	read -r cores mem <<<"$facts"
	if [ "$cores" -eq 0 ]; then return 0; fi

	os="$(uname -s 2>/dev/null || true)"
	if [ "$os" != "Linux" ]; then
		check_err "$profile needs Linux, not $os"
		return 1
	fi
	if ! command -v taskset >/dev/null 2>&1 || ! command -v systemd-run >/dev/null 2>&1; then
		check_err "$profile needs taskset and systemd-run --user"
		return 1
	fi
	state="$(systemctl --user is-system-running 2>/dev/null || true)"
	case "$state" in
	running | degraded) ;;
	*)
		check_err "$profile needs a running systemd --user manager, but its state is \"$state\". Log in to a session that starts systemd --user"
		return 1
		;;
	esac
	cg="$(systemctl --user show -p ControlGroup --value 2>/dev/null || true)"
	file="${BENCH_PROFILE_SYSFS:-/sys/fs/cgroup}$cg/cgroup.controllers"
	controllers=""
	read -r controllers 2>/dev/null <"$file" || true
	case " $controllers " in
	*" memory "*) ;;
	*)
		check_err "$profile needs the memory controller of the systemd --user manager, but $file does not list it. Delegate the memory controller to user@.service"
		return 1
		;;
	esac
	count="$(cpu_list_count "$(affinity_list)")"
	if [ "$count" -lt "$cores" ]; then
		check_err "$profile needs $cores CPU threads, but this process can use $count. Run make bench-profiles to choose a smaller profile"
		return 1
	fi
	while read -r key value _; do
		if [ "$key" = "MemTotal:" ]; then total_kb="$value"; fi
	done 2>/dev/null <"${BENCH_PROFILE_PROC:-/proc}/meminfo" || true
	if [ "$total_kb" -le $((mem * 1024)) ]; then
		check_err "$profile needs more than $mem MiB of RAM, but MemTotal is $((total_kb / 1024)) MiB. Run make bench-profiles to choose a smaller profile"
		return 1
	fi

	build_scope "$profile" "$cores" "$mem"
	local cmd=("${SCOPE[@]}" bash -c "$BENCH_PROFILE_PROBE" bench-profile)
	if [ -n "${BENCH_PROFILE_DRYRUN:-}" ]; then
		print_cmd "${cmd[@]}"
		return 0
	fi
	out="$("${cmd[@]}" 2>/dev/null)" || rc=$?
	if [ "$rc" -ne 0 ]; then
		check_err "the test scope of $profile did not start: systemd-run exited with $rc. Check that systemd --user can start a scope with OOMPolicy=continue"
		return 1
	fi
	{
		read -r max || true
		read -r swap || true
		read -r list || true
	} <<<"$out"
	want=$((mem * 1048576))
	count="$(cpu_list_count "$list")"
	if [ "$max" != "$want" ] || [ "$swap" != "0" ] || [ "$count" -ne "$cores" ]; then
		check_err "the test scope of $profile did not apply the limits: memory.max is $max (want $want), memory.swap.max is $swap (want 0), CPU threads $count (want $cores). Check the memory delegation and the swap accounting of the kernel"
		return 1
	fi
}

# Runs in the scope of a vps-* run. $1 is the count file, or - for no file. The rest is the
# command. It writes the oom_kill count of its own control group to the count file and exits
# with the exit code of the command.
# shellcheck disable=SC2016
BENCH_PROFILE_INNER='oom_file="$1"
shift
rc=0
"$@" || rc=$?
sysfs="${BENCH_PROFILE_SYSFS:-/sys/fs/cgroup}"
proc="${BENCH_PROFILE_PROC:-/proc}"
cg="" count=""
while IFS= read -r line; do
	case "$line" in 0::*) cg="${line#0::}" ;; esac
done 2>/dev/null <"$proc/self/cgroup"
while read -r key value; do
	if [ "$key" = oom_kill ]; then count="$value"; fi
done 2>/dev/null <"$sysfs$cg/memory.events"
if [ "$oom_file" != - ]; then printf "%s\n" "$count" >"$oom_file"; fi
exit "$rc"'

# Runs a command with the limits of a profile. The count file gets the oom_kill count of the
# scope. The exit code is the exit code of the command.
cmd_run() {
	local profile="" oom=- facts cores mem rc=0
	if [ "$#" -lt 1 ]; then usage; fi
	profile="$1"
	shift
	if [ "${1:-}" = "--oom-file" ]; then
		if [ "$#" -lt 2 ]; then usage; fi
		oom="$2"
		shift 2
	fi
	if [ "${1:-}" != "--" ]; then usage; fi
	shift
	if [ "$#" -lt 1 ]; then usage; fi

	facts="$(profile_facts "$profile")" || return 1
	read -r cores mem <<<"$facts"
	if [ "$cores" -eq 0 ]; then
		if [ "$oom" != - ]; then echo 0 >"$oom"; fi
		if [ -n "${BENCH_PROFILE_DRYRUN:-}" ]; then
			print_cmd "$@"
			return 0
		fi
		exec "$@"
	fi

	if [ "$oom" != - ]; then rm -f "$oom"; fi
	build_scope "$profile" "$cores" "$mem"
	local cmd=("${SCOPE[@]}" bash -c "$BENCH_PROFILE_INNER" bench-profile "$oom" "$@")
	if [ -n "${BENCH_PROFILE_DRYRUN:-}" ]; then
		print_cmd "${cmd[@]}"
		return 0
	fi
	"${cmd[@]}" || rc=$?
	# A process that the OOM killer did not reach stops here.
	systemctl --user stop "tether-bench-$$.scope" >/dev/null 2>&1 || true
	return "$rc"
}

main() {
	case "${1:-}" in
	list)
		if [ "$#" -ne 1 ]; then usage; fi
		cmd_list
		;;
	default)
		if [ "$#" -ne 1 ]; then usage; fi
		echo "$BENCH_PROFILE_DEFAULT"
		;;
	facts)
		if [ "$#" -ne 2 ]; then usage; fi
		profile_facts "$2"
		;;
	check)
		if [ "$#" -ne 2 ]; then usage; fi
		cmd_check "$2"
		;;
	run)
		shift
		cmd_run "$@"
		;;
	*) usage ;;
	esac
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then main "$@"; fi
