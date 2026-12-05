#!/usr/bin/env bash
# Holds the shared run code of bench-side.sh and bench-compare.sh. Source this file.
# The caller sets BENCH_SCRIPT, the prefix of each message, before it sources the file.
# BENCH_PROFILE_SH sets the path of bench-profile.sh. Only the tests set it.
set -euo pipefail

BENCH_SCRIPT="${BENCH_SCRIPT:-bench-lib}"
# The paths are absolute, because bench_run_one runs each binary in its own folder.
BENCH_LIB_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BENCH_PROFILE_SH="${BENCH_PROFILE_SH:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bench-profile.sh}"

# Prints the profile name. The caller reads it once and exports BENCH_PROFILE.
bench_profile() {
	echo "${BENCH_PROFILE:-$(bash "$BENCH_PROFILE_SH" default)}"
}

# Prints BENCH_RUNS (default 10). A regular expression checks the value before any
# arithmetic, because bash runs the command in an array index such as a[$(id)].
bench_runs() {
	local v="${BENCH_RUNS:-10}"
	if ! [[ "$v" =~ ^[1-9][0-9]*$ ]]; then
		echo "$BENCH_SCRIPT: BENCH_RUNS must be a number of 1 or more, not \"$v\"." >&2
		exit 1
	fi
	echo "$v"
}

# Stops the script when BENCH_PROFILE_DRYRUN is set. Only the tests of bench-profile.sh set it.
bench_dryrun_stop() {
	if [ -n "${BENCH_PROFILE_DRYRUN:-}" ]; then
		echo "$BENCH_SCRIPT: unset BENCH_PROFILE_DRYRUN. Only the tests use it." >&2
		exit 1
	fi
}

# Prints the profile line, for example "bench-side: profile vps-2c4g (2 CPU threads, 4096 MiB, no swap)".
bench_profile_line() {
	local facts cores mem unit="CPU threads"
	facts="$(bash "$BENCH_PROFILE_SH" facts "$1")" || return 1
	cores="${facts% *}"
	mem="${facts#* }"
	if [ "$cores" = 0 ]; then
		echo "$BENCH_SCRIPT: profile $1 (no limit)"
		return 0
	fi
	if [ "$cores" = 1 ]; then unit="CPU thread"; fi
	echo "$BENCH_SCRIPT: profile $1 ($cores $unit, $mem MiB, no swap)"
}

# Prints the folders of the *_bench_test.go files of the working tree, one on each line.
bench_pkgs() {
	local f
	(cd "$BENCH_LIB_ROOT" && git ls-files --cached --others --exclude-standard '*_bench_test.go') |
		while IFS= read -r f; do dirname "$f"; done | LC_ALL=C sort -u
}

# Builds one test binary for each benchmark package of <tree>, with no limit.
# <bin_dir> must be absolute.
bench_build() {
	local tree="$1" bin_dir="$2" pkg
	mkdir -p "$bin_dir"
	while IFS= read -r pkg; do
		if ! (cd "$tree" && CGO_ENABLED=0 go test -c -o "$bin_dir/${pkg//\//_}.test" "./$pkg" </dev/null); then
			echo "$BENCH_SCRIPT: cannot build the test binary of $pkg in $tree." >&2
			return 1
		fi
	done < <(bench_pkgs)
}

# Builds the seeded template of <tree> before the first measured run, with no limit.
# The two sides of a compare have different migrations, so each side needs its own template.
bench_warm() {
	local tree="$1" bin_dir="$2"
	(cd "$tree/internal/dbtest" && "$bin_dir/internal_dbtest.test" -test.run '^$' \
		-test.bench '^BenchmarkSeedDBSize$' -test.benchtime 1x) >/dev/null 2>&1
}

# Runs one benchmark binary once, in <tree>/<pkg>, with the limits of the profile.
# Returns 0 for a pass, 10 when the memory limit stopped the binary, and 1 for a failure.
# <binary> and <out_file> must be absolute.
bench_run_one() {
	local label="$1" tree="$2" pkg="$3" binary="$4" out_file="$5" run_n="$6"
	local profile where tmp rc=0 count=""
	profile="$(bench_profile)"
	where="$pkg"
	if [ -n "$label" ]; then where="$pkg $label"; fi
	tmp="$(mktemp -d "${TMPDIR:-/tmp}/tether-bench-run.XXXXXX")"
	(cd "$tree/$pkg" && bash "$BENCH_PROFILE_SH" run "$profile" --oom-file "$tmp/oom" -- \
		"$binary" -test.run '^$' -test.bench . -test.benchmem -test.count 1 -test.timeout 60m) \
		>"$tmp/out" || rc=$?
	cat "$tmp/out" >>"$out_file"
	# A binary that the OOM killer stops leaves "BenchmarkX-N<tab>" with no newline.
	if [ -n "$(tail -c 1 "$tmp/out")" ]; then echo >>"$out_file"; fi
	if [ -f "$tmp/oom" ]; then count="$(cat "$tmp/oom")"; fi
	rm -rf "$tmp"
	if [ "$rc" -eq 0 ]; then return 0; fi
	# Only a count of digits that is more than 0 is a stop. A missing count is a failure.
	if [[ "$count" =~ ^0*[1-9][0-9]*$ ]]; then
		echo "$BENCH_SCRIPT: $where, run $run_n: stopped by the memory limit of $profile."
		echo "$pkg $run_n" >>"$(dirname "$out_file")/stopped.txt"
		return 10
	fi
	echo "$BENCH_SCRIPT: $where, run $run_n: failed with exit $rc under $profile. See $out_file." >&2
	return 1
}

# Takes the lock of the benchmark runs on fd 9 and keeps it until the script ends.
# Two runs at the same time slow each other down. macOS has no flock, so it skips the lock.
bench_lock() {
	command -v flock >/dev/null 2>&1 || return 0
	local lock="${BENCH_LOCK:-}"
	if [ -z "$lock" ]; then lock="$(go env GOCACHE)/../tether-bench/run.lock"; fi
	mkdir -p "$(dirname "$lock")"
	exec 9>>"$lock"
	if ! flock -n 9; then
		echo "$BENCH_SCRIPT: another benchmark run holds $lock. Wait for it to end." >&2
		exit 1
	fi
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
	echo "bench-lib: source this file from bench-side.sh or bench-compare.sh. Do not run it." >&2
	exit 2
fi
