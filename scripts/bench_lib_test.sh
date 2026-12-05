#!/usr/bin/env bash
# Checks the shared functions of bench-lib.sh with a fake bench-profile.sh and fake binaries.
# Run it with: bash scripts/bench_lib_test.sh
set -euo pipefail
cd "$(dirname "$0")/.."
unset BENCH_PROFILE BENCH_ROOT BENCH_PROFILE_DRYRUN BENCH_RUNS BENCH_LOCK BENCH_PROFILE_SH

BENCH_SCRIPT=bench-side
# shellcheck source=scripts/bench-lib.sh
source scripts/bench-lib.sh

fail() { echo "bench_lib_test: FAIL $*" >&2; exit 1; }
expect() { [ "$2" = "$3" ] || fail "$1: got '$2', want '$3'"; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"
fakepath="$tmp/bin:$PATH"

# The profile name and the profile line come from the real bench-profile.sh.
expect "default profile" "$(bench_profile)" "vps-2c4g"
expect "set profile" "$(BENCH_PROFILE=vps-1c512m bench_profile)" "vps-1c512m"
expect "line vps-2c4g" "$(bench_profile_line vps-2c4g)" \
	"bench-side: profile vps-2c4g (2 CPU threads, 4096 MiB, no swap)"
expect "line vps-1c1g" "$(bench_profile_line vps-1c1g)" \
	"bench-side: profile vps-1c1g (1 CPU thread, 1024 MiB, no swap)"
expect "line host" "$(bench_profile_line host)" "bench-side: profile host (no limit)"

# BENCH_RUNS passes a digit check before any arithmetic. A fake id records a call.
expect "runs default" "$(bench_runs)" "10"
expect "runs set" "$(BENCH_RUNS=3 bench_runs)" "3"
printf '#!/bin/sh\n: >"%s/id-ran"\n' "$tmp" >"$tmp/bin/id"
chmod +x "$tmp/bin/id"
# shellcheck disable=SC2016
for v in 0 x 'a[$(id)]'; do
	set +e
	msg="$(PATH="$fakepath"; BENCH_RUNS="$v"; bench_runs 2>&1)"
	rc=$?
	set -e
	expect "runs $v exit" "$rc" "1"
	expect "runs $v text" "$msg" "bench-side: BENCH_RUNS must be a number of 1 or more, not \"$v\"."
done
[ ! -e "$tmp/id-ran" ] || fail "bench_runs ran the command in BENCH_RUNS"

# The dry-run stop.
bench_dryrun_stop || fail "bench_dryrun_stop with no BENCH_PROFILE_DRYRUN"
set +e
msg="$(BENCH_PROFILE_DRYRUN=1 bench_dryrun_stop 2>&1)"
rc=$?
set -e
expect "dry-run exit" "$rc" "1"
expect "dry-run text" "$msg" "bench-side: unset BENCH_PROFILE_DRYRUN. Only the tests use it."

# The packages: sorted, unique, and relative to the repository root.
pkgs="$(bench_pkgs)"
expect "pkgs sorted" "$(LC_ALL=C sort -u <<<"$pkgs")" "$pkgs"
expect "pkgs app once" "$(grep -cx internal/app <<<"$pkgs")" "1"
grep -qx internal/dbtest <<<"$pkgs" || fail "bench_pkgs: no internal/dbtest in: $pkgs"

# The builds, with a fake go that records its folder, CGO_ENABLED, and its arguments.
cat >"$tmp/bin/go" <<'EOF'
#!/usr/bin/env bash
echo "$PWD CGO_ENABLED=${CGO_ENABLED:-} $*" >>"$FAKE_GO_LOG"
[ -z "${FAKE_GO_FAIL:-}" ] || exit 1
EOF
chmod +x "$tmp/bin/go"
export FAKE_GO_LOG="$tmp/go.log"
(PATH="$fakepath"; bench_build "$PWD" "$tmp/b") || fail "bench_build with a fake go"
grep -qxF "$PWD CGO_ENABLED=0 test -c -o $tmp/b/internal_agent.test ./internal/agent" "$tmp/go.log" ||
	fail "bench_build: no internal/agent call in: $(cat "$tmp/go.log")"
expect "build count" "$(wc -l <"$tmp/go.log" | tr -d ' ')" "$(wc -l <<<"$pkgs" | tr -d ' ')"
set +e
msg="$(PATH="$fakepath"; export FAKE_GO_FAIL=1; bench_build "$PWD" "$tmp/b" 2>&1)"
rc=$?
set -e
expect "build fail exit" "$rc" "1"
expect "build fail text" "$msg" "bench-side: cannot build the test binary of internal/agent in $PWD."

# The warm-up run, with a fake dbtest binary.
mkdir -p "$tmp/tree/internal/dbtest" "$tmp/w"
cat >"$tmp/w/internal_dbtest.test" <<'EOF'
#!/usr/bin/env bash
echo "$PWD $*" >"$FAKE_WARM_LOG"
echo "noise on stdout"
echo "noise on stderr" >&2
exit "${FAKE_WARM_EXIT:-0}"
EOF
chmod +x "$tmp/w/internal_dbtest.test"
export FAKE_WARM_LOG="$tmp/warm.log"
expect "warm output" "$(bench_warm "$tmp/tree" "$tmp/w" 2>&1)" ""
expect "warm call" "$(cat "$tmp/warm.log")" \
	"$tmp/tree/internal/dbtest -test.run ^\$ -test.bench ^BenchmarkSeedDBSize\$ -test.benchtime 1x"
rc=0
FAKE_WARM_EXIT=3 bench_warm "$tmp/tree" "$tmp/w" || rc=$?
expect "warm exit" "$rc" "3"

# One binary run, with a fake bench-profile.sh and a fake binary.
cat >"$tmp/profile.sh" <<'EOF'
#!/usr/bin/env bash
# A fake bench-profile.sh. FAKE_COUNT is the count that run writes, or "none" for no file.
case "$1" in
default) echo vps-2c4g; exit 0 ;;
run) profile="$2"; shift 2 ;;
*) exit 2 ;;
esac
oom=""
if [ "$1" = --oom-file ]; then oom="$2"; shift 2; fi
if [ "$1" = -- ]; then shift; fi
printf '%s\n' "$profile" "$PWD" "$@" >"$FAKE_RUN_LOG"
rm -f "$oom"
rc=0
"$@" || rc=$?
if [ "${FAKE_COUNT:-none}" != none ]; then echo "$FAKE_COUNT" >"$oom"; fi
exit "$rc"
EOF
cat >"$tmp/bench.test" <<'EOF'
#!/usr/bin/env bash
printf '%b' "${FAKE_PRINT:-}"
exit "${FAKE_EXIT:-0}"
EOF
chmod +x "$tmp/profile.sh" "$tmp/bench.test"
BENCH_PROFILE_SH="$tmp/profile.sh"
export FAKE_RUN_LOG="$tmp/run.log"
mkdir -p "$tmp/tree/internal/agent" "$tmp/tree/internal/app" "$tmp/out"
out="$tmp/out/go.txt"
: >"$out"

# Pass.
export FAKE_PRINT='goos: linux\nBenchmarkA-2\t1\t5 ns/op\n' FAKE_EXIT=0 FAKE_COUNT=0
rc=0
bench_run_one "" "$tmp/tree" internal/agent "$tmp/bench.test" "$out" 1 >"$tmp/msg" 2>&1 || rc=$?
expect "pass exit" "$rc" "0"
expect "pass message" "$(cat "$tmp/msg")" ""
expect "pass call" "$(cat "$tmp/run.log")" "vps-2c4g
$tmp/tree/internal/agent
$tmp/bench.test
-test.run
^\$
-test.bench
.
-test.benchmem
-test.count
1
-test.timeout
60m"
[ ! -e "$tmp/out/stopped.txt" ] || fail "a pass must not write stopped.txt"

# Stopped: exit 137 and a count of 1. The binary leaves a line with no newline.
export FAKE_PRINT='BenchmarkX-2\t' FAKE_EXIT=137 FAKE_COUNT=1
rc=0
bench_run_one "" "$tmp/tree" internal/agent "$tmp/bench.test" "$out" 2 >"$tmp/msg" 2>&1 || rc=$?
expect "stopped exit" "$rc" "10"
expect "stopped message" "$(cat "$tmp/msg")" \
	"bench-side: internal/agent, run 2: stopped by the memory limit of vps-2c4g."
expect "stopped.txt" "$(cat "$tmp/out/stopped.txt")" "internal/agent 2"
[ -z "$(tail -c 1 "$out")" ] || fail "the out file must end with a newline after a stopped run"

# The next binary starts on its own line.
export FAKE_PRINT='goos: linux\n' FAKE_EXIT=0 FAKE_COUNT=0
bench_run_one "" "$tmp/tree" internal/agent "$tmp/bench.test" "$out" 3 >/dev/null 2>&1 ||
	fail "the pass after a stopped run"
expect "go.txt" "$(cat "$out")" $'goos: linux\nBenchmarkA-2\t1\t5 ns/op\nBenchmarkX-2\t\ngoos: linux'

# Stopped, with a label.
BENCH_SCRIPT=bench-compare
export FAKE_PRINT='' FAKE_EXIT=137 FAKE_COUNT=2
rc=0
bench_run_one "on the before side" "$tmp/tree" internal/app "$tmp/bench.test" "$out" 4 >"$tmp/msg" 2>&1 || rc=$?
expect "label exit" "$rc" "10"
expect "label message" "$(cat "$tmp/msg")" \
	"bench-compare: internal/app on the before side, run 4: stopped by the memory limit of vps-2c4g."
expect "label stopped.txt" "$(cat "$tmp/out/stopped.txt")" $'internal/agent 2\ninternal/app 4'
BENCH_SCRIPT=bench-side

# Failed: exit 1 and a count of 0.
export FAKE_PRINT='--- FAIL: BenchmarkY\n' FAKE_EXIT=1 FAKE_COUNT=0
rc=0
bench_run_one "" "$tmp/tree" internal/agent "$tmp/bench.test" "$out" 5 >"$tmp/msg" 2>&1 || rc=$?
expect "failed exit" "$rc" "1"
expect "failed message" "$(cat "$tmp/msg")" \
	"bench-side: internal/agent, run 5: failed with exit 1 under vps-2c4g. See $out."

# An unknown count: no count file, and a count that is not a number.
export FAKE_PRINT='' FAKE_EXIT=137 FAKE_COUNT=none
rc=0
bench_run_one "" "$tmp/tree" internal/agent "$tmp/bench.test" "$out" 6 >"$tmp/msg" 2>&1 || rc=$?
expect "no count exit" "$rc" "1"
expect "no count message" "$(cat "$tmp/msg")" \
	"bench-side: internal/agent, run 6: failed with exit 137 under vps-2c4g. See $out."
export FAKE_COUNT=x
rc=0
bench_run_one "" "$tmp/tree" internal/agent "$tmp/bench.test" "$out" 7 >/dev/null 2>&1 || rc=$?
expect "bad count exit" "$rc" "1"
expect "stopped.txt after failures" "$(cat "$tmp/out/stopped.txt")" $'internal/agent 2\ninternal/app 4'

# The lock: a second call from a subshell sees the lock of the first call.
if command -v flock >/dev/null 2>&1; then
	BENCH_LOCK="$tmp/lock/run.lock"
	bench_lock
	set +e
	msg="$(bench_lock 2>&1)"
	rc=$?
	set -e
	expect "lock busy exit" "$rc" "1"
	expect "lock busy text" "$msg" \
		"bench-side: another benchmark run holds $tmp/lock/run.lock. Wait for it to end."
	exec 9>&-
	(bench_lock) || fail "bench_lock after the release of the lock"
fi

echo "bench_lib_test: PASS"
