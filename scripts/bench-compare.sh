#!/usr/bin/env bash
# Runs the benchmarks on two sides, in turns: the base commit plus the harness
# ("before") and the working tree ("after").
# Usage: bash scripts/bench-compare.sh <base-commit> <out-root>
# Writes <out-root>/before and <out-root>/after, each with go.txt, stopped.txt, and macro.json.
# BENCH_PROFILE sets the limits of each measured run (default: bash scripts/bench-profile.sh
# default). The builds run with no limit.
# BENCH_RUNS sets the count of benchmark runs on each side (default 10). benchstat needs 5
# runs or more to give p <= 0.05. bench-macro.sh reads BENCH_SUITE_RUNS.
set -euo pipefail

if [ "$#" -ne 2 ]; then
	echo "usage: bash scripts/bench-compare.sh <base-commit> <out-root>" >&2
	exit 2
fi

# shellcheck disable=SC2034 # bench-lib.sh reads BENCH_SCRIPT.
BENCH_SCRIPT=bench-compare
# shellcheck source=scripts/bench-lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/bench-lib.sh"
bench_dryrun_stop

base="$1"
out="$2"
root="$(cd "$(dirname "$0")/.." && pwd)"
case "$out" in
/*) ;;
*) out="$root/$out" ;;
esac

die() { echo "bench-compare: $*" >&2; exit 1; }

# The lock and the profile check come before the worktree and the builds. A profile that
# this PC cannot apply stops here, and never falls back to the full PC.
bench_lock
profile="$(bench_profile)"
# bench-macro.sh reads the same profile on both sides.
export BENCH_PROFILE="$profile"
bash "$BENCH_PROFILE_SH" check "$profile" || exit 1
bench_profile_line "$profile"
runs="$(bench_runs)"

git -C "$root" worktree list >/dev/null 2>&1 ||
	die "git worktree does not work in $root. Run the script in a git checkout."
snap="$(go env GOCACHE)/../tether-bench/harness-$base"
if [ ! -f "$snap/db.go" ] || [ ! -f "$snap/terminal.go" ]; then
	die "the harness snapshot $snap is missing. Run make bench-harness after the harness tasks and before the code changes."
fi
[ -f "$root/internal/dashboard/dist/index.html" ] ||
	die "internal/dashboard/dist/index.html is missing. Run make web first."

work="$(mktemp -d "${TMPDIR:-/tmp}/tether-bench.XXXXXX")"
cleanup() {
	git -C "$root" worktree remove --force "$work/before" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT
git -C "$root" worktree add --detach "$work/before" "$base" >/dev/null ||
	die "cannot make a worktree at $base. Check that the commit exists."

# Copy the harness into the worktree, with the same relative paths.
(cd "$root" && git ls-files --cached --others --exclude-standard '*_bench_test.go') |
	while IFS= read -r f; do
		mkdir -p "$work/before/$(dirname "$f")"
		cp "$root/$f" "$work/before/$f"
	done
mkdir -p "$work/before/internal/dbtest" "$work/before/internal/dashboard/dist"
cp -R "$root/internal/dbtest/." "$work/before/internal/dbtest/"
cp -R "$root/internal/dashboard/dist/." "$work/before/internal/dashboard/dist/"
# Both sides serve the page of the working tree. Write the hash of the web/ of the base tree
# again, so that the check of the built page passes when web/ changed after the base.
(cd "$work/before" && CGO_ENABLED=0 go run ./cmd/tether gen-dashboard-hash) ||
	die "cannot write the page hash of the base tree"
cp "$snap/db.go" "$work/before/internal/db/db.go"
cp "$snap/terminal.go" "$work/before/internal/tools/terminal.go"
# Files that give the base tree an API that a bench file of the working tree calls.
if [ -d "$root/scripts/testdata/bench-base" ]; then
	cp -R "$root/scripts/testdata/bench-base/." "$work/before/"
fi
# The startup test and the soak of the working tree read TETHER_STARTUP_BIN and
# SOAK_FAKE_BIN, which bench-macro.sh sets. At bfbab0e, the two files are the same
# with no seams.
mkdir -p "$work/before/cmd/tether" "$work/before/scripts"
cp "$root/cmd/tether/startup_test.go" "$work/before/cmd/tether/startup_test.go"
cp "$root/scripts/soak.sh" "$work/before/scripts/soak.sh"

# The benchmark packages: the folders of the *_bench_test.go files.
pkgs=()
while IFS= read -r pkg; do pkgs+=("$pkg"); done < <(bench_pkgs)
[ "${#pkgs[@]}" -gt 0 ] || die "no *_bench_test.go file found. Check the harness files."

tree_of() { if [ "$1" = before ]; then echo "$work/before"; else echo "$root"; fi; }

# The builds and the warm-up runs have no limit, so no build runs inside a scope. The two
# sides have different migrations, so each side builds its own seeded template.
for side in before after; do
	tree="$(tree_of "$side")"
	mkdir -p "$work/bin/$side"
	bench_build "$tree" "$work/bin/$side" || exit 1
	bench_warm "$tree" "$work/bin/$side" ||
		die "the warm-up run of internal/dbtest failed on the $side side. Run go test -run '^\$' -bench '^BenchmarkSeedDBSize\$' -benchtime 1x ./internal/dbtest in $tree to see the error."
done

mkdir -p "$out/before" "$out/after"
for side in before after; do
	: >"$out/$side/go.txt"
	: >"$out/$side/stopped.txt"
done
for ((run = 1; run <= runs; run++)); do
	echo "bench-compare: run $run of $runs"
	for side in before after; do
		tree="$(tree_of "$side")"
		for pkg in "${pkgs[@]}"; do
			rc=0
			bench_run_one "on the $side side" "$tree" "$pkg" "$work/bin/$side/${pkg//\//_}.test" \
				"$out/$side/go.txt" "$run" || rc=$?
			# A stop by the memory limit is a result. Each other failure stops the run.
			if [ "$rc" -ne 0 ] && [ "$rc" -ne 10 ]; then exit 1; fi
		done
	done
done

(cd "$work/before" && bash "$root/scripts/bench-macro.sh" "$out/before" "$base + harness")
(cd "$root" && bash scripts/bench-macro.sh "$out/after" "working tree")

echo "bench-compare: wrote $out/before and $out/after. Run make bench-report next."
