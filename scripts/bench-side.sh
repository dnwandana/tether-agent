#!/usr/bin/env bash
# Runs the benchmarks of the working tree on one side, with the limits of one profile.
# Usage: bash scripts/bench-side.sh <out-dir>
# Writes <out-dir>/go.txt, <out-dir>/stopped.txt, and <out-dir>/macro.json.
# BENCH_PROFILE sets the profile (default: bash scripts/bench-profile.sh default).
# BENCH_RUNS sets the count of runs of each benchmark binary (default 10).
# bench-macro.sh reads BENCH_SUITE_RUNS.
set -euo pipefail

BENCH_SCRIPT=bench-side
# shellcheck source=scripts/bench-lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/bench-lib.sh"

die() { echo "bench-side: $*" >&2; exit 1; }

main() {
	if [ "$#" -ne 1 ]; then
		echo "usage: bash scripts/bench-side.sh <out-dir>" >&2
		exit 2
	fi
	bench_dryrun_stop
	local dir root out
	dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
	root="$(cd "$dir/.." && pwd)"
	out="$1"
	case "$out" in
	/*) ;;
	*) out="$root/$out" ;;
	esac

	bench_lock
	local profile runs
	profile="$(bench_profile)"
	# bench-macro.sh reads the same profile.
	export BENCH_PROFILE="$profile"
	bash "$BENCH_PROFILE_SH" check "$profile" || exit 1
	bench_profile_line "$profile"
	runs="$(bench_runs)"
	[ -f "$root/internal/dashboard/dist/index.html" ] ||
		die "internal/dashboard/dist/index.html is missing. Run make web first."

	local pkgs=() pkg
	while IFS= read -r pkg; do pkgs+=("$pkg"); done < <(bench_pkgs)
	[ "${#pkgs[@]}" -gt 0 ] || die "no *_bench_test.go file found. Check the harness files."

	mkdir -p "$out"
	: >"$out/go.txt"
	: >"$out/stopped.txt"

	local work
	work="$(mktemp -d "${TMPDIR:-/tmp}/tether-bench.XXXXXX")"
	# shellcheck disable=SC2064
	trap "rm -rf '$work'" EXIT

	# The builds and the warm-up run have no limit, so no build runs inside a scope.
	mkdir -p "$work/bin"
	bench_build "$root" "$work/bin" || exit 1
	bench_warm "$root" "$work/bin" ||
		die "the warm-up run of internal/dbtest failed. Run go test -run '^\$' -bench '^BenchmarkSeedDBSize\$' -benchtime 1x ./internal/dbtest to see the error."

	local run rc
	for ((run = 1; run <= runs; run++)); do
		echo "bench-side: run $run of $runs"
		for pkg in "${pkgs[@]}"; do
			rc=0
			bench_run_one "" "$root" "$pkg" "$work/bin/${pkg//\//_}.test" "$out/go.txt" "$run" || rc=$?
			# A stop by the memory limit is a result. Each other failure stops the run.
			if [ "$rc" -ne 0 ] && [ "$rc" -ne 10 ]; then exit 1; fi
		done
	done

	(cd "$root" && bash "$dir/bench-macro.sh" "$out" "working tree")
	echo "bench-side: wrote $out. The file stopped.txt lists the runs that the memory limit stopped."
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then main "$@"; fi
