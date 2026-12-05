#!/usr/bin/env bash
# Checks the parse functions of bench-macro.sh on fixed sample lines.
# Run it with: bash scripts/bench_macro_test.sh
set -euo pipefail
unset BENCH_PROFILE BENCH_ROOT BENCH_PROFILE_DRYRUN
cd "$(dirname "$0")/.."
# shellcheck source=scripts/bench-macro.sh
source scripts/bench-macro.sh

fail() { echo "bench_macro_test: FAIL $*" >&2; exit 1; }
expect() { [ "$2" = "$3" ] || fail "$1: got '$2', want '$3'"; }

out='=== RUN   TestStartupUnder100ms
    startup_test.go:53: version: best startup 12.345678ms (limit 100ms)
    startup_test.go:53: chat: best startup 850µs (limit 100ms)
--- PASS: TestStartupUnder100ms (2.10s)'
expect "version ms" "$(startup_ms version <<<"$out")" "12.346"
expect "chat µs" "$(startup_ms chat <<<"$out")" "0.850"
expect "seconds" "$(startup_ms version <<<'    startup_test.go:53: version: best startup 1.5s (limit 100ms)')" "1500.000"
expect "us" "$(startup_ms chat <<<'    startup_test.go:53: chat: best startup 90us (limit 100ms)')" "0.090"
if startup_ms version <<<"no line here" >/dev/null 2>&1; then fail "a missing line must fail"; fi

expect "soak rss" "$(soak_rss_kib <<<'soak: FAIL the RSS is 41000 KiB, above the limit of 40960 KiB
soak: max RSS 21234 KiB, goroutines 12 -> 13, 10 min
soak: PASS')" "21234"
if soak_rss_kib <<<"soak: PASS" >/dev/null 2>&1; then fail "a missing max RSS line must fail"; fi

expect "median" "$(median_run <<<'10.5 20.1 3.2
9.0 18.0 2.0
12.0 25.0 4.0')" "10.500 23.300"
expect "median of one run" "$(median_run <<<'9.0 18.0 2.0')" "9.000 20.000"
if median_run <<<'9.0 18.0 2.0
10.0 20.0 2.0' >/dev/null 2>&1; then fail "an even number of runs must fail"; fi

expect "json string" "$(json_str 'a "b" \c')" '"a \"b\" \\c"'

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
# Runs a result function in this shell, so its globals stay. Puts its
# messages in $tmp/msg and its return code in rc.
call() { rc=0; "$@" >"$tmp/msg" 2>&1 || rc=$?; msg="$(cat "$tmp/msg")"; }
has() { case "$2" in *"$3"*) ;; *) fail "$1: no '$3' in: $2" ;; esac; }

pass_out="$tmp/startup.pass"
printf '%s\n' "$out" >"$pass_out"
slow_out="$tmp/startup.slow"
cat >"$slow_out" <<'EOF'
=== RUN   TestStartupUnder100ms
    startup_test.go:53: version: best startup 150ms (limit 100ms)
    startup_test.go:55: version: startup took 150ms, limit 100ms
    startup_test.go:53: chat: best startup 210.5ms (limit 100ms)
    startup_test.go:55: chat: startup took 210.5ms, limit 100ms
--- FAIL: TestStartupUnder100ms (3.20s)
FAIL
EOF
half_out="$tmp/startup.half"
cat >"$half_out" <<'EOF'
=== RUN   TestStartupUnder100ms
    startup_test.go:53: version: best startup 150ms (limit 100ms)
EOF
none_out="$tmp/startup.none"
printf '=== RUN   TestStartupUnder100ms\n' >"$none_out"

# host: a pass records the two values.
profile=host
call startup_result "$pass_out" 0 0
expect "host pass rc" "$rc" "0"
expect "host pass version" "$startup_version" "12.346"
expect "host pass chat" "$startup_chat" "0.850"
expect "host pass oom" "$startup_oom" "false"

# host: a failure stops, also with both lines.
call startup_result "$slow_out" 1 0
expect "host failure rc" "$rc" "1"
has "host failure output" "$msg" "chat: startup took 210.5ms"
has "host failure line" "$msg" "bench-macro: the startup test failed"

# vps: a pass records the two values.
profile=vps-2c4g
call startup_result "$pass_out" 0 0
expect "vps pass rc" "$rc" "0"
expect "vps pass version" "$startup_version" "12.346"
expect "vps pass chat" "$startup_chat" "0.850"
expect "vps pass oom" "$startup_oom" "false"

# vps: an OOM kill with no startup lines records 0 for both values.
call startup_result "$none_out" 137 1
expect "vps oom rc" "$rc" "0"
expect "vps oom version" "$startup_version" "0"
expect "vps oom chat" "$startup_chat" "0"
expect "vps oom flag" "$startup_oom" "true"
has "vps oom line" "$msg" "bench-macro: the startup test was stopped by the memory limit of vps-2c4g."

# vps: an OOM kill keeps the value of a line that exists.
call startup_result "$half_out" 137 2
expect "vps oom half rc" "$rc" "0"
expect "vps oom half version" "$startup_version" "150.000"
expect "vps oom half chat" "$startup_chat" "0"
expect "vps oom half flag" "$startup_oom" "true"

# vps: a failure with a count of 0 and both lines records the values.
call startup_result "$slow_out" 1 0
expect "vps slow rc" "$rc" "0"
expect "vps slow version" "$startup_version" "150.000"
expect "vps slow chat" "$startup_chat" "210.500"
expect "vps slow oom" "$startup_oom" "false"

# vps: a failure with a count of 0 and a missing line stops.
call startup_result "$half_out" 1 0
expect "vps half rc" "$rc" "1"
has "vps half line" "$msg" "bench-macro: the startup test failed"

# vps: a failure with an unknown count stops, also with both lines.
call startup_result "$slow_out" 1 unknown
expect "vps unknown rc" "$rc" "1"
has "vps unknown line" "$msg" "bench-macro: the startup test failed"

soak_pass="$tmp/soak.pass"
printf 'soak: max RSS 21234 KiB, goroutines 12 -> 13, 10 min\nsoak: PASS\n' >"$soak_pass"
soak_over="$tmp/soak.over"
printf 'soak: FAIL the RSS is 41000 KiB, above the limit of 40960 KiB\nsoak: max RSS 41000 KiB, goroutines 12 -> 13, 10 min\nsoak: FAIL\n' >"$soak_over"
soak_none="$tmp/soak.none"
printf 'soak: start the gateway (pprof on 127.0.0.1:6061)\n' >"$soak_none"

profile=vps-2c4g
# A pass records the RSS.
call soak_result "$soak_pass" 0 0
expect "soak pass rc" "$rc" "0"
expect "soak pass rss" "$soak_rss" "21234"
expect "soak pass failed" "$soak_failed" "false"
expect "soak pass oom" "$soak_oom" "false"

# A failed soak with a max RSS line records the RSS and soak_failed.
call soak_result "$soak_over" 1 0
expect "soak failed rc" "$rc" "0"
expect "soak failed rss" "$soak_rss" "41000"
expect "soak failed flag" "$soak_failed" "true"
expect "soak failed oom" "$soak_oom" "false"

# An OOM kill with no max RSS line records 0 and soak_oom.
call soak_result "$soak_none" 137 1
expect "soak oom rc" "$rc" "0"
expect "soak oom rss" "$soak_rss" "0"
expect "soak oom failed" "$soak_failed" "true"
expect "soak oom flag" "$soak_oom" "true"
has "soak oom line" "$msg" "bench-macro: the soak was stopped by the memory limit of vps-2c4g."

# An OOM kill of a helper keeps the max RSS line.
call soak_result "$soak_over" 1 1
expect "soak helper rc" "$rc" "0"
expect "soak helper rss" "$soak_rss" "41000"
expect "soak helper oom" "$soak_oom" "true"

# No max RSS line and no OOM kill stops.
call soak_result "$soak_none" 1 0
expect "soak none rc" "$rc" "1"
has "soak none output" "$msg" "soak: start the gateway"
has "soak none line" "$msg" "bench-macro: no max RSS line in the soak output"

# No max RSS line and an unknown count stops.
call soak_result "$soak_none" 1 unknown
expect "soak unknown rc" "$rc" "1"

# host: no max RSS line stops, as before.
profile=host
call soak_result "$soak_none" 1 0
expect "host soak none rc" "$rc" "1"

expect "count missing" "$(read_oom_count "$tmp/no-such-file")" "unknown"
printf '3\n' >"$tmp/count"
expect "count number" "$(read_oom_count "$tmp/count")" "3"
printf '0\n' >"$tmp/count"
expect "count zero" "$(read_oom_count "$tmp/count")" "0"
printf 'x\n' >"$tmp/count"
expect "count text" "$(read_oom_count "$tmp/count")" "unknown"
: >"$tmp/count"
expect "count empty" "$(read_oom_count "$tmp/count")" "unknown"
printf '1\n2\n' >"$tmp/count"
expect "count two lines" "$(read_oom_count "$tmp/count")" "unknown"

code="working tree" go_version="go1.26.0" cpu="Test CPU, 8 cores" cores=8 gomaxprocs=2 \
	goos=linux goarch=amd64 kernel="Linux 6.1.0" profile=vps-2c4g profile_cores=2 \
	profile_mem_mib=4096 startup_oom=false soak_oom=true web_hash=abc123 suite_wall=10.500 \
	suite_cpu=23.300 startup_version=12.346 startup_chat=0.850 soak_rss=0 soak_failed=true \
	binary_bytes=32400000 write_macro_json "$tmp/macro.json"
want='{
  "code": "working tree",
  "go": "go1.26.0",
  "cpu": "Test CPU, 8 cores",
  "cores": 8,
  "gomaxprocs": 2,
  "goos": "linux",
  "goarch": "amd64",
  "kernel": "Linux 6.1.0",
  "profile": "vps-2c4g",
  "profile_cores": 2,
  "profile_mem_mib": 4096,
  "startup_oom": false,
  "soak_oom": true,
  "web_source_hash": "abc123",
  "suite_wall_s": 10.500,
  "suite_cpu_s": 23.300,
  "startup_version_ms": 12.346,
  "startup_chat_ms": 0.850,
  "soak_max_rss_kib": 0,
  "soak_failed": true,
  "binary_bytes": 32400000
}'
expect "macro.json" "$(cat "$tmp/macro.json")" "$want"

# A fake go command first in PATH records each call and fails, so a go call
# before the profile check shows.
mkdir -p "$tmp/bin"
cat >"$tmp/bin/go" <<EOF
#!/usr/bin/env bash
echo "go \$*" >>"$tmp/calls"
exit 1
EOF
chmod +x "$tmp/bin/go"
# A fake bench-profile.sh records each call. Its check stops the script.
cat >"$tmp/fake-profile.sh" <<EOF
#!/usr/bin/env bash
echo "\$*" >>"$tmp/calls"
case "\$1" in
default) echo vps-2c4g ;;
check) echo "fake-profile: check stops here" >&2; exit 1 ;;
*) exit 3 ;;
esac
EOF
chmod +x "$tmp/fake-profile.sh"
script="$PWD/scripts/bench-macro.sh"
# A module with the built page and no scripts folder, like the before worktree.
mkdir -p "$tmp/full/internal/dashboard/dist"
: >"$tmp/full/go.mod"
: >"$tmp/full/internal/dashboard/dist/index.html"
mkdir -p "$tmp/mod" && : >"$tmp/mod/go.mod"
mkdir -p "$tmp/nomod"

# Runs bench-macro.sh in the folder $1 with the fake go and the fake profile
# file, and with the dry run on. The other arguments go to the script.
run_macro() {
	local dir="$1"
	shift
	: >"$tmp/calls"
	set +e
	msg="$(cd "$dir" && PATH="$tmp/bin:$PATH" BENCH_PROFILE_SH="$tmp/fake-profile.sh" \
		BENCH_PROFILE_DRYRUN=1 bash "$script" "$@" 2>&1)"
	rc=$?
	set -e
	calls="$(cat "$tmp/calls")"
}

# The usage, go.mod, and built-page checks come before the dry-run stop.
run_macro "$tmp/full"
expect "usage exit" "$rc" "2"
has "usage message" "$msg" "usage: bash scripts/bench-macro.sh <out-dir> <code-label>"
run_macro "$tmp/nomod" "$tmp/out" label
expect "no go.mod exit" "$rc" "1"
has "no go.mod message" "$msg" "bench-macro: run the script in the root of the module"
run_macro "$tmp/mod" "$tmp/out" label
expect "missing page exit" "$rc" "1"
has "missing page message" "$msg" "Run make web"
expect "missing page calls" "$calls" ""

# The dry-run stop comes before the profile and before any go command.
run_macro "$tmp/full" "$tmp/out" label
expect "dry-run exit" "$rc" "1"
expect "dry-run message" "$msg" "bench-macro: unset BENCH_PROFILE_DRYRUN. Only the tests use it."
expect "dry-run calls" "$calls" ""

# BENCH_PROFILE_SH points to the profile file. With no BENCH_PROFILE, the
# script asks for the default, then checks it. The failed check stops the
# script before any go command and before it makes the out folder.
: >"$tmp/calls"
set +e
msg="$(cd "$tmp/full" && PATH="$tmp/bin:$PATH" BENCH_PROFILE_SH="$tmp/fake-profile.sh" \
	bash "$script" "$tmp/out" label 2>&1)"
rc=$?
set -e
expect "fake check exit" "$rc" "1"
has "fake check message" "$msg" "fake-profile: check stops here"
expect "fake check calls" "$(cat "$tmp/calls")" "default
check vps-2c4g"
[ ! -e "$tmp/out" ] || fail "the script made the out folder before the profile check"

# With no BENCH_PROFILE_SH, the script finds bench-profile.sh in its own
# folder, also when the current folder has no scripts folder.
: >"$tmp/calls"
set +e
msg="$(cd "$tmp/full" && PATH="$tmp/bin:$PATH" BENCH_PROFILE=vps-2c \
	bash "$script" "$tmp/out" label 2>&1)"
rc=$?
set -e
expect "own folder exit" "$rc" "1"
has "own folder message" "$msg" 'bench-profile: unknown profile "vps-2c". Run make bench-profiles to see the profiles.'
expect "own folder calls" "$(cat "$tmp/calls")" ""

echo "bench_macro_test: PASS"
