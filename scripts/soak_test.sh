#!/usr/bin/env bash
# Checks that soak.sh uses the soakfake binary in SOAK_FAKE_BIN and does not
# build one. Run it with: bash scripts/soak_test.sh
# It takes about 10 s, because soak.sh waits for the fake servers.
set -euo pipefail
unset BENCH_PROFILE BENCH_ROOT BENCH_PROFILE_DRYRUN
cd "$(dirname "$0")/.."

fail() { echo "soak_test: FAIL $*" >&2; exit 1; }
expect() { [ "$2" = "$3" ] || fail "$1: got '$2', want '$3'"; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"

# A fake go command: it records each call and fails.
cat >"$tmp/bin/go" <<EOF
#!/usr/bin/env bash
echo "go \$*" >>"$tmp/go.calls"
exit 1
EOF
chmod +x "$tmp/bin/go"

# A fake soakfake: it records its arguments and exits without ready.env.
cat >"$tmp/soakfake" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$@" >"$tmp/fake.args"
exit 0
EOF
chmod +x "$tmp/soakfake"

set +e
msg="$(PATH="$tmp/bin:$PATH" TMPDIR="$tmp" SOAK_FAKE_BIN="$tmp/soakfake" \
	bash scripts/soak.sh 1 2>&1)"
rc=$?
set -e

expect "exit code" "$rc" "1"
case "$msg" in *"soak: build the fake servers"*) fail "soak.sh built the fake servers: $msg" ;; esac
case "$msg" in *"the fake servers did not start"*) ;; *) fail "no start error: $msg" ;; esac
[ ! -e "$tmp/go.calls" ] || fail "soak.sh ran go: $(cat "$tmp/go.calls")"
[ -f "$tmp/fake.args" ] || fail "soak.sh did not run the binary in SOAK_FAKE_BIN"
grep -qx -- '-ready' "$tmp/fake.args" || fail "soakfake got no -ready flag: $(cat "$tmp/fake.args")"

echo "soak_test: PASS"
