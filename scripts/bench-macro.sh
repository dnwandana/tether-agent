#!/usr/bin/env bash
# Measures the whole program in the module of the current folder.
# Usage: bash scripts/bench-macro.sh <out-dir> <code-label>
# It writes <out-dir>/macro.json with parsed numbers and machine facts only.
# It writes no host name, no home path, and no raw output.
# BENCH_SUITE_RUNS sets the count of suite runs, an odd number (default 3).
# BENCH_PROFILE names the benchmark profile of scripts/bench-profile.sh. When
# it is not set, the script uses the default profile of that file. The startup
# test and the soak run with the limits of the profile. The builds, the suite,
# and the binary size run with no limit. On a vps-* profile, a slow startup and
# a stop by the memory limit are results, not failures.
# BENCH_PROFILE_SH sets the path of bench-profile.sh. Only the tests set it.
set -euo pipefail
# The C locale makes time print a decimal point, which awk reads.
export LC_ALL=C

# Prints the startup time of one command (version or chat) in milliseconds.
# Reads the output of TestStartupUnder100ms from stdin.
startup_ms() {
	local name="$1" dur
	dur="$(sed -n "s/.*[[:space:]]${name}: best startup \([^ ]*\) (.*/\1/p" | head -n 1)"
	if [ -z "$dur" ]; then
		echo "bench-macro: no startup line for $name" >&2
		return 1
	fi
	awk -v d="$dur" 'BEGIN {
		if (!match(d, /^[0-9.]+/)) { exit 1 }
		n = substr(d, 1, RLENGTH) + 0
		u = substr(d, RLENGTH + 1)
		if (u == "ns") { n = n / 1e6 }
		else if (u == "µs" || u == "us") { n = n / 1e3 }
		else if (u == "ms") { }
		else if (u == "s") { n = n * 1e3 }
		else { exit 1 }
		printf "%.3f\n", n
	}' || {
		echo "bench-macro: bad startup duration '$dur'" >&2
		return 1
	}
}

# Prints the max RSS in KiB from the output of scripts/soak.sh (stdin).
soak_rss_kib() {
	local n
	n="$(sed -n 's/.*soak: max RSS \([0-9][0-9]*\) KiB.*/\1/p' | head -n 1)"
	if [ -z "$n" ]; then
		echo "bench-macro: no max RSS line in the soak output" >&2
		return 1
	fi
	printf '%s\n' "$n"
}

# Decides the result of the startup test. $1 is the output file, $2 the exit
# code, and $3 the oom_kill count of the scope (a number or "unknown").
# Sets startup_version, startup_chat, and startup_oom. Returns 0 to record
# the values and 1 to stop the script. The global profile names the profile.
# shellcheck disable=SC2154
startup_result() {
	local file="$1" rc="$2" oom="$3" v c
	startup_oom=false
	if [ "$rc" -eq 0 ]; then
		if ! startup_version="$(startup_ms version <"$file")" ||
			! startup_chat="$(startup_ms chat <"$file")"; then
			cat "$file" >&2
			return 1
		fi
		return 0
	fi
	if [ "$profile" != host ] && [[ "$oom" =~ ^[0-9]+$ ]]; then
		if [ "$oom" -gt 0 ]; then
			startup_oom=true
			startup_version="$(startup_ms version <"$file" 2>/dev/null)" || startup_version=0
			startup_chat="$(startup_ms chat <"$file" 2>/dev/null)" || startup_chat=0
			echo "bench-macro: the startup test was stopped by the memory limit of $profile." >&2
			return 0
		fi
		if v="$(startup_ms version <"$file" 2>/dev/null)" &&
			c="$(startup_ms chat <"$file" 2>/dev/null)"; then
			startup_version="$v"
			startup_chat="$c"
			return 0
		fi
	fi
	cat "$file" >&2
	echo "bench-macro: the startup test failed" >&2
	return 1
}

# Decides the result of the soak. $1 is the output file, $2 the exit code, and
# $3 the oom_kill count of the scope (a number or "unknown"). Sets soak_rss,
# soak_failed, and soak_oom. Returns 0 to record the values and 1 to stop the
# script.
soak_result() {
	local file="$1" rc="$2" oom="$3" n
	soak_failed=false
	if [ "$rc" -ne 0 ]; then
		soak_failed=true
	fi
	soak_oom=false
	if [[ "$oom" =~ ^[0-9]+$ ]] && [ "$oom" -gt 0 ]; then
		soak_oom=true
		echo "bench-macro: the soak was stopped by the memory limit of $profile." >&2
	fi
	if n="$(soak_rss_kib <"$file" 2>/dev/null)"; then
		soak_rss="$n"
		return 0
	fi
	# An OOM kill of the gateway always gives this case, because soak.sh stops
	# before it prints the max RSS line.
	if [ "$soak_oom" = true ]; then
		soak_rss=0
		return 0
	fi
	cat "$file" >&2
	echo "bench-macro: no max RSS line in the soak output" >&2
	return 1
}

# Reads an odd number of lines "<wall> <user> <sys>" (seconds) from stdin.
# Prints "<wall> <user+sys>" of the line with the middle wall time.
median_run() {
	awk 'NF >= 3 { print $1, $2 + $3 }' | sort -n -k1,1 | awk '
		{ line[NR] = $0 }
		END {
			if (NR == 0 || NR % 2 == 0) { exit 1 }
			split(line[(NR + 1) / 2], f, " ")
			printf "%.3f %.3f\n", f[1], f[2]
		}'
}

# Prints the text as a JSON string. It escapes the backslash and the double quote.
json_str() {
	local s="$1"
	s="${s//\\/\\\\}"
	s="${s//\"/\\\"}"
	printf '"%s"\n' "$s"
}

# Prints the oom_kill count in the count file $1, or "unknown" when the file
# is missing or does not hold one number.
read_oom_count() {
	local v
	if [ -f "$1" ]; then
		v="$(cat "$1")"
		if [[ "$v" =~ ^[0-9]+$ ]]; then
			printf '%s\n' "$v"
			return 0
		fi
	fi
	echo unknown
}

# Writes the JSON object of the contract to the file in $1.
# It reads the shell variables that the contract names.
# shellcheck disable=SC2154
write_macro_json() {
	local file="$1"
	{
		echo '{'
		printf '  "code": %s,\n' "$(json_str "$code")"
		printf '  "go": %s,\n' "$(json_str "$go_version")"
		printf '  "cpu": %s,\n' "$(json_str "$cpu")"
		printf '  "cores": %s,\n' "$cores"
		printf '  "gomaxprocs": %s,\n' "$gomaxprocs"
		printf '  "goos": %s,\n' "$(json_str "$goos")"
		printf '  "goarch": %s,\n' "$(json_str "$goarch")"
		printf '  "kernel": %s,\n' "$(json_str "$kernel")"
		printf '  "profile": %s,\n' "$(json_str "$profile")"
		printf '  "profile_cores": %s,\n' "$profile_cores"
		printf '  "profile_mem_mib": %s,\n' "$profile_mem_mib"
		printf '  "startup_oom": %s,\n' "$startup_oom"
		printf '  "soak_oom": %s,\n' "$soak_oom"
		printf '  "web_source_hash": %s,\n' "$(json_str "$web_hash")"
		printf '  "suite_wall_s": %s,\n' "$suite_wall"
		printf '  "suite_cpu_s": %s,\n' "$suite_cpu"
		printf '  "startup_version_ms": %s,\n' "$startup_version"
		printf '  "startup_chat_ms": %s,\n' "$startup_chat"
		printf '  "soak_max_rss_kib": %s,\n' "$soak_rss"
		printf '  "soak_failed": %s,\n' "$soak_failed"
		printf '  "binary_bytes": %s\n' "$binary_bytes"
		echo '}'
	} >"$file"
}

main() {
	if [ "$#" -ne 2 ]; then
		echo "usage: bash scripts/bench-macro.sh <out-dir> <code-label>" >&2
		exit 2
	fi
	if [ ! -f go.mod ]; then
		echo "bench-macro: run the script in the root of the module" >&2
		exit 1
	fi
	if [ ! -f internal/dashboard/dist/index.html ]; then
		echo "bench-macro: internal/dashboard/dist/index.html is missing, so the dashboard tests skip. Run make web first." >&2
		exit 1
	fi
	if [ -n "${BENCH_PROFILE_DRYRUN:-}" ]; then
		echo "bench-macro: unset BENCH_PROFILE_DRYRUN. Only the tests use it." >&2
		exit 1
	fi
	# The before worktree of bench-compare.sh has no bench script, so the
	# profile file comes from the folder of this script.
	local script_dir profile_sh profile profile_cores profile_mem_mib facts
	script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
	profile_sh="${BENCH_PROFILE_SH:-$script_dir/bench-profile.sh}"
	profile="${BENCH_PROFILE:-$(bash "$profile_sh" default)}"
	bash "$profile_sh" check "$profile" || exit 1
	facts="$(bash "$profile_sh" facts "$profile")"
	read -r profile_cores profile_mem_mib <<<"$facts"
	mkdir -p "$1"
	local out_dir
	out_dir="$(cd "$1" && pwd)"
	local work
	work="$(mktemp -d)"
	# shellcheck disable=SC2064
	trap "rm -rf '$work'" EXIT

	local go_version goos goarch cores gomaxprocs kernel cpu web_hash
	go_version="$(go env GOVERSION)"
	goos="$(go env GOOS)"
	goarch="$(go env GOARCH)"
	cores="$(getconf _NPROCESSORS_ONLN)"
	# On a vps-* profile, Go takes GOMAXPROCS from the CPU mask of the scope,
	# and bench-profile.sh run removes the GOMAXPROCS variable.
	if [ "$profile" = host ]; then
		gomaxprocs="${GOMAXPROCS:-$cores}"
	else
		gomaxprocs="$profile_cores"
	fi
	kernel="$(uname -sr)"
	cpu=""
	if [ -r /proc/cpuinfo ]; then
		cpu="$(sed -n 's/^model name[[:space:]]*:[[:space:]]*//p' /proc/cpuinfo | head -n 1)"
	elif command -v sysctl >/dev/null 2>&1; then
		cpu="$(sysctl -n machdep.cpu.brand_string 2>/dev/null || true)"
	fi
	web_hash="$(tr -d '\n' <internal/dashboard/dist/.source-hash)"

	# The builds run with no limit. Only the measured runs get the limits of
	# the profile.
	CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' -o "$work/tether" ./cmd/tether
	CGO_ENABLED=0 go build -o "$work/soakfake" ./scripts/soakfake
	# This build fills the compile cache of the soak link, so only the link
	# runs inside the limit.
	CGO_ENABLED=0 go build -trimpath -ldflags '-s -w -X main.telegramBaseURL=http://127.0.0.1:1' \
		-o "$work/x" ./cmd/tether
	CGO_ENABLED=0 go test -c -o "$work/tether.test" ./cmd/tether

	# The suite: BENCH_SUITE_RUNS runs, the median wall time.
	local i t times="" suite_runs="${BENCH_SUITE_RUNS:-3}"
	if ! [[ "$suite_runs" =~ ^[1-9][0-9]*$ ]] || ((suite_runs % 2 == 0)); then
		echo "bench-macro: BENCH_SUITE_RUNS must be an odd number, not \"$suite_runs\"" >&2
		exit 1
	fi
	for ((i = 1; i <= suite_runs; i++)); do
		if ! t="$( { TIMEFORMAT='%R %U %S'; time CGO_ENABLED=0 go test -short -count=1 ./... >"$work/suite$i.txt" 2>&1; } 2>&1 )"; then
			cat "$work/suite$i.txt" >&2
			echo "bench-macro: the test suite failed" >&2
			exit 1
		fi
		times+="$t"$'\n'
	done
	local med suite_wall suite_cpu
	med="$(median_run <<<"$times")"
	suite_wall="${med% *}"
	suite_cpu="${med#* }"

	# The startup test runs the built binary inside the limits of the profile.
	local startup_version startup_chat startup_oom startup_rc=0
	(cd cmd/tether && TETHER_STARTUP_BIN="$work/tether" \
		bash "$profile_sh" run "$profile" --oom-file "$work/oom.startup" -- \
		"$work/tether.test" -test.run '^TestStartupUnder100ms$' -test.v -test.count 1) \
		>"$work/startup.txt" 2>&1 || startup_rc=$?
	startup_result "$work/startup.txt" "$startup_rc" "$(read_oom_count "$work/oom.startup")" || exit 1

	# The soak runs inside the limits of the profile. A failed soak and an OOM
	# kill are results, and the script goes on.
	local soak_failed soak_rss soak_oom soak_rc=0
	SOAK_FAKE_BIN="$work/soakfake" \
		bash "$profile_sh" run "$profile" --oom-file "$work/oom.soak" -- \
		make soak SOAK_MINUTES=10 >"$work/soak.txt" 2>&1 || soak_rc=$?
	soak_result "$work/soak.txt" "$soak_rc" "$(read_oom_count "$work/oom.soak")" || exit 1

	# The binary size.
	local binary_bytes
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '-s -w' -o "$work/tether" ./cmd/tether
	binary_bytes="$(wc -c <"$work/tether" | tr -d ' ')"

	local code="$2"
	write_macro_json "$out_dir/macro.json"
	echo "bench-macro: wrote $out_dir/macro.json"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then main "$@"; fi
