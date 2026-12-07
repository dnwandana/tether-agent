#!/usr/bin/env bash
# Checks the bench targets of the Makefile and the syntax of bench-compare.sh.
# Run it with: bash scripts/bench_compare_test.sh
set -euo pipefail
cd "$(dirname "$0")/.."
unset BENCH_PROFILE BENCH_ROOT BENCH_PROFILE_DRYRUN

fail() { echo "bench_compare_test: FAIL $*" >&2; exit 1; }
has() { grep -qF -- "$2" <<<"$1" || fail "$3: no '$2' in: $1"; }

bash -n scripts/bench-compare.sh || fail "bash -n scripts/bench-compare.sh"
bash -n scripts/bench-side.sh || fail "bash -n scripts/bench-side.sh"

facts='bash scripts/bench-profile.sh facts "vps-2c4g" >/dev/null'
first() { head -n 1 <<<"$1"; }

# Each bench recipe checks the profile name first, before make puts the name in a path.
out="$(make -n bench BENCH_OUT=/tmp/bench-x)"
[ "$(first "$out")" = "$facts" ] || fail "make bench: the first line is not the facts line: $out"
has "$out" "bash scripts/bench-side.sh /tmp/bench-x" "make bench"
grep -qF -- "-count 10" <<<"$out" && fail "make bench must not run go test -bench: $out"

out="$(make -n bench-harness)"
has "$out" "tether-bench/harness-d507ab8" "make bench-harness"
has "$out" "internal/db/db.go" "make bench-harness"
has "$out" "internal/tools/terminal.go" "make bench-harness"

out="$(make -n bench-compare)"
[ "$(first "$out")" = "$facts" ] || fail "make bench-compare: the first line is not the facts line: $out"
has "$out" "bash scripts/bench-compare.sh d507ab8 docs/benchmarks/vps-2c4g" "make bench-compare"

out="$(make -n bench-compare BENCH_PROFILE=host)"
[ "$(first "$out")" = 'bash scripts/bench-profile.sh facts "host" >/dev/null' ] ||
	fail "make bench-compare BENCH_PROFILE=host: the first line is not the facts line: $out"
has "$out" "bash scripts/bench-compare.sh d507ab8 docs/benchmarks/host" "make bench-compare BENCH_PROFILE=host"

out="$(make -n bench-report)"
[ "$(first "$out")" = "$facts" ] || fail "make bench-report: the first line is not the facts line: $out"
has "$out" 'test -f "docs/benchmarks/vps-2c4g/before/go.txt"' "make bench-report"
has "$out" "golang.org/x/perf/cmd/benchstat@v0.0.0-20261117185222-4febdb082b2c -format csv docs/benchmarks/vps-2c4g/before/go.txt docs/benchmarks/vps-2c4g/after/go.txt" "make bench-report"
has "$out" "> docs/benchmarks/vps-2c4g/bench.csv" "make bench-report"
has "$out" "go run ./scripts/benchreport -csv docs/benchmarks/vps-2c4g/bench.csv -before docs/benchmarks/vps-2c4g/before -after docs/benchmarks/vps-2c4g/after -out docs/BENCHMARKS.md" "make bench-report"

out="$(make -n bench-report BENCH_PROFILE=host)"
has "$out" "go run ./scripts/benchreport -csv docs/benchmarks/host/bench.csv -before docs/benchmarks/host/before -after docs/benchmarks/host/after -out docs/BENCHMARKS.md" "make bench-report BENCH_PROFILE=host"

out="$(make -n bench-profiles)"
has "$out" "bash scripts/bench-profile.sh list" "make bench-profiles"

grep -q 'GONOSUMDB' Makefile && fail "the Makefile must not set GONOSUMDB"
grep -q 'BENCH_PKGS' Makefile && fail "the Makefile must not define BENCH_PKGS. bench_pkgs is the one list"
grep -qE '^\.PHONY:.* bench .*bench-harness.*bench-compare.*bench-report bench-profiles( |$)' Makefile ||
	fail "the .PHONY line must name bench, bench-harness, bench-compare, bench-report, and bench-profiles"

# The default of the Makefile is the default of bench-profile.sh.
mk_default="$(make -pn bench-profiles 2>/dev/null | sed -n 's/^BENCH_PROFILE = //p' | head -n 1)"
[ "$mk_default" = "$(bash scripts/bench-profile.sh default)" ] ||
	fail "BENCH_PROFILE of the Makefile is '$mk_default', not the default of bench-profile.sh"

grep -q 'golang.org/x/perf' go.mod && fail "golang.org/x/perf must not go into go.mod"

# A typo in the profile stops make bench-report before benchstat. Missing data stops it too.
# bench-side.sh stops on a dry run before it writes a file.
(
	side_tmp="$(mktemp -d)"
	trap 'rm -rf "$side_tmp"' EXIT

	set +e
	msg="$(make --no-print-directory bench-report BENCH_PROFILE=vps-2c 2>&1)"
	rc=$?
	set -e
	[ "$rc" != 0 ] || fail "make bench-report BENCH_PROFILE=vps-2c: exit 0"
	has "$msg" 'bench-profile: unknown profile "vps-2c". Run make bench-profiles to see the profiles.' \
		"make bench-report BENCH_PROFILE=vps-2c"
	grep -qF -- "benchstat" <<<"$msg" && fail "make bench-report ran benchstat with an unknown profile: $msg"

	set +e
	msg="$(make --no-print-directory bench-report BENCH_PROFILE=vps-1c512m BENCH_ROOT="$side_tmp/none" 2>&1)"
	rc=$?
	set -e
	[ "$rc" != 0 ] || fail "make bench-report with no data: exit 0"
	has "$msg" "bench-report: no data for profile vps-1c512m in $side_tmp/none. Run make bench-compare BENCH_PROFILE=vps-1c512m, or set BENCH_PROFILE to a profile that has a folder in docs/benchmarks/." \
		"make bench-report with no data"

	set +e
	bash scripts/bench-side.sh >/dev/null 2>&1
	rc=$?
	set -e
	[ "$rc" = 2 ] || fail "bench-side.sh with no arguments: exit $rc, want 2"

	set +e
	msg="$(BENCH_PROFILE_DRYRUN=1 bash scripts/bench-side.sh "$side_tmp/out" 2>&1)"
	rc=$?
	set -e
	[ "$rc" = 1 ] || fail "bench-side.sh with BENCH_PROFILE_DRYRUN=1: exit $rc, want 1"
	[ "$msg" = "bench-side: unset BENCH_PROFILE_DRYRUN. Only the tests use it." ] ||
		fail "bench-side.sh dry run: $msg"
	[ ! -e "$side_tmp/out/go.txt" ] || fail "bench-side.sh wrote go.txt before the dry-run stop"
)

set +e
bash scripts/bench-compare.sh >/dev/null 2>&1
rc=$?
set -e
[ "$rc" = 2 ] || fail "bench-compare.sh with no arguments: exit $rc, want 2"

# bench-compare.sh stops before the worktree on a dry run and on an unknown profile.
(
	cmp_tmp="$(mktemp -d)"
	trap 'rm -rf "$cmp_tmp"' EXIT
	unset BENCH_PROFILE BENCH_ROOT BENCH_PROFILE_DRYRUN
	mkdir -p "$cmp_tmp/bin"
	cat >"$cmp_tmp/bin/git" <<'EOF'
#!/usr/bin/env bash
# A fake git: it records each call and refuses to make a worktree.
echo "$*" >>"$FAKE_GIT_LOG"
case "$*" in *"worktree add"*) exit 1 ;; esac
exit 0
EOF
	chmod +x "$cmp_tmp/bin/git"
	export FAKE_GIT_LOG="$cmp_tmp/git.log" BENCH_LOCK="$cmp_tmp/run.lock"

	set +e
	msg="$(PATH="$cmp_tmp/bin:$PATH" BENCH_PROFILE_DRYRUN=1 bash scripts/bench-compare.sh bfbab0e "$cmp_tmp/out" 2>&1)"
	rc=$?
	set -e
	[ "$rc" = 1 ] || fail "bench-compare.sh with BENCH_PROFILE_DRYRUN=1: exit $rc, want 1"
	[ "$msg" = "bench-compare: unset BENCH_PROFILE_DRYRUN. Only the tests use it." ] ||
		fail "bench-compare.sh dry run: $msg"

	set +e
	msg="$(PATH="$cmp_tmp/bin:$PATH" BENCH_PROFILE=vps-2c bash scripts/bench-compare.sh bfbab0e "$cmp_tmp/out" 2>&1)"
	rc=$?
	set -e
	[ "$rc" = 1 ] || fail "bench-compare.sh with BENCH_PROFILE=vps-2c: exit $rc, want 1"
	has "$msg" 'bench-profile: unknown profile "vps-2c". Run make bench-profiles to see the profiles.' \
		"bench-compare.sh BENCH_PROFILE=vps-2c"
	if grep -qs 'worktree add' "$cmp_tmp/git.log"; then
		fail "bench-compare.sh called git worktree add with an unknown profile"
	fi
)

# The before side gets the seams of the startup test and the soak from the working tree.
# shellcheck disable=SC2016
grep -qF 'cp "$root/cmd/tether/startup_test.go" "$work/before/cmd/tether/startup_test.go"' scripts/bench-compare.sh ||
	fail "bench-compare.sh must copy cmd/tether/startup_test.go into the worktree"
# shellcheck disable=SC2016
grep -qF 'cp "$root/scripts/soak.sh" "$work/before/scripts/soak.sh"' scripts/bench-compare.sh ||
	fail "bench-compare.sh must copy scripts/soak.sh into the worktree"
grep -q 'mapfile' scripts/bench-compare.sh && fail "bench-compare.sh must run on bash 3.2, so it must not use mapfile"

echo "bench_compare_test: PASS"
