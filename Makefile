VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)

# The release targets. Each entry is <goos>-<goarch>.
PLATFORMS := linux-amd64 linux-arm64 darwin-arm64

# staticcheck is a tool, not a module dependency. The lint target uses the
# staticcheck in PATH. If there is none, it uses "go run", which does not
# change go.mod.
STATICCHECK_VERSION ?= 2026.2.2
STATICCHECK ?= $(shell command -v staticcheck 2>/dev/null)
ifeq ($(STATICCHECK),)
STATICCHECK := go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION)
endif

.PHONY: build test test-race lint cross test-release fuzz startup-check soak bench bench-harness bench-compare bench-report bench-profiles web web-test web-lint web-format

# The fuzz targets, as <package>:<target>. "make fuzz" runs each one for
# FUZZTIME. A failing input goes to testdata/fuzz/ in its package. The target
# runs all of them, then fails if one of them failed.
FUZZ_TARGETS := \
	./internal/tools:FuzzFuzzyFind \
	./internal/tools:FuzzFuzzyFindSpans \
	./internal/tools:FuzzParseDDG \
	./internal/provider:FuzzReadSSE \
	./internal/provider:FuzzResponsesParse \
	./internal/security:FuzzMatchAllDangerous \
	./internal/security:FuzzReadCommand \
	./internal/security:FuzzScan \
	./internal/security:FuzzBindSecrets \
	./internal/telegram:FuzzMarkdownV2 \
	./internal/telegram:FuzzSplitUTF16 \
	./internal/telegram:FuzzSplitMarkdownV2 \
	./internal/telegram:FuzzApprovalMessages \
	./internal/telegram:FuzzRichMessage
FUZZTIME ?= 30s

# The soak length in minutes. For the full release soak, run
# "make soak SOAK_MINUTES=60".
SOAK_MINUTES ?= 5

build:
	@test -f internal/dashboard/dist/index.html || \
		echo "build: the dashboard page is not built, so the dashboard shows only a note. Run make web first."
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/tether ./cmd/tether

test:
	CGO_ENABLED=0 go test ./...

test-race:
	go test -race ./...

# The web dashboard. "make web" needs Node and npm. It builds web/ into
# internal/dashboard/dist/, and the binary embeds it. Git keeps only the
# placeholder dist/.keep, so the release (the GoReleaser "before" hook) runs
# this target and needs Node too.
web:
	rm -rf internal/dashboard/dist
	npm --prefix web ci
	npm --prefix web run build
	node web/scripts/compress.mjs internal/dashboard/dist
	CGO_ENABLED=0 go run ./cmd/tether gen-dashboard-hash
	@# The build deletes dist/. Write the placeholder that git keeps again.
	@printf '%s\n' 'This folder holds the built page of the web dashboard. Run make web to build it.' \
		'Git keeps only this file, so the Go build works before make web runs.' > internal/dashboard/dist/.keep

# The Vitest tests of the web dashboard. "make test" does not run them.
web-test:
	@test -d web/node_modules || npm --prefix web ci
	npm --prefix web run test

# oxlint and the Prettier check of web/. "make lint" does not run them.
web-lint:
	@test -d web/node_modules || npm --prefix web ci
	npm --prefix web run lint
	npm --prefix web run format:check

# Formats web/ with Prettier.
web-format:
	@test -d web/node_modules || npm --prefix web ci
	npm --prefix web run format

# gofmt -l exits 0 also when it lists files, so the target checks its output.
# The target checks only the .go files that git tracks or finds untracked and not ignored, because web/node_modules/
# can hold .go files.
lint:
	@files="$$(git ls-files -z --cached --others --exclude-standard '*.go' | xargs -0 gofmt -l)"; \
	if [ -n "$$files" ]; then \
		echo "lint: gofmt found files that are not formatted. Run gofmt -w on these files:"; \
		echo "$$files"; \
		exit 1; \
	fi
	CGO_ENABLED=0 go vet ./...
	CGO_ENABLED=0 $(STATICCHECK) ./...

cross:
	@for p in $(PLATFORMS); do \
		os=$${p%-*}; arch=$${p#*-}; \
		echo "build bin/tether-$$p"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" \
			-o bin/tether-$$p ./cmd/tether || exit 1; \
	done

test-release:
	bash scripts/check_release_test.sh

fuzz:
	@fail=0; \
	for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t#*:}; \
		echo "fuzz: $$name in $$pkg for $(FUZZTIME)"; \
		CGO_ENABLED=0 go test -run='^$$' -fuzz="^$$name\$$" -fuzztime=$(FUZZTIME) $$pkg || fail=1; \
	done; \
	exit $$fail

startup-check:
	CGO_ENABLED=0 go test -count=1 -run '^TestStartupUnder100ms$$' -v ./cmd/tether/

soak:
	bash scripts/soak.sh $(SOAK_MINUTES)

# The benchmark profile: the cores and the RAM of each measured run. "make bench-profiles"
# shows the profiles. scripts/bench-profile.sh holds the same default, and
# scripts/bench_compare_test.sh checks that the two values are equal.
BENCH_PROFILE ?= vps-2c4g
export BENCH_PROFILE
# The folder for one side of a run. "make bench" needs it.
BENCH_OUT ?=
# The commit of the "before" side of "make bench-compare".
BENCH_BASE ?= d507ab8
# The folder that holds the before and after results of the profile.
BENCH_ROOT ?= docs/benchmarks/$(BENCH_PROFILE)
# golang.org/x/perf has no version tags, so the pin is a pseudo-version that is 14 days
# old or older. It runs with "go run" and does not go into go.mod or into the binary.
BENCHSTAT_VERSION ?= v0.0.0-20261117185222-4febdb082b2c
# The folder of the two production files that the "before" side needs.
BENCH_HARNESS_DIR := $(shell go env GOCACHE)/../tether-bench/harness-$(BENCH_BASE)

# One side only: the Go benchmarks and the whole-program numbers. Each bench recipe checks
# the profile name first, so a typo stops before make puts the name in a path.
bench:
	@bash scripts/bench-profile.sh facts "$(BENCH_PROFILE)" >/dev/null
	@test -n "$(BENCH_OUT)" || { echo "bench: set BENCH_OUT, for example make bench BENCH_OUT=/tmp/bench" >&2; exit 1; }
	bash scripts/bench-side.sh $(BENCH_OUT)

# Saves the two production files that the harness changed. A later run would save
# the changed terminal.go, so an existing snapshot needs BENCH_HARNESS_FORCE=1.
bench-harness:
	@if [ -f "$(BENCH_HARNESS_DIR)/db.go" ] && [ -f "$(BENCH_HARNESS_DIR)/terminal.go" ] && [ -z "$(BENCH_HARNESS_FORCE)" ]; then \
		echo "bench-harness: the snapshot exists. Set BENCH_HARNESS_FORCE=1 to write it again." >&2; exit 1; \
	fi
	mkdir -p $(BENCH_HARNESS_DIR)
	cp internal/db/db.go $(BENCH_HARNESS_DIR)/db.go
	cp internal/tools/terminal.go $(BENCH_HARNESS_DIR)/terminal.go

bench-compare:
	@bash scripts/bench-profile.sh facts "$(BENCH_PROFILE)" >/dev/null
	bash scripts/bench-compare.sh $(BENCH_BASE) $(BENCH_ROOT)

bench-report:
	@bash scripts/bench-profile.sh facts "$(BENCH_PROFILE)" >/dev/null
	@test -f "$(BENCH_ROOT)/before/go.txt" || { echo "bench-report: no data for profile $(BENCH_PROFILE) in $(BENCH_ROOT). Run make bench-compare BENCH_PROFILE=$(BENCH_PROFILE), or set BENCH_PROFILE to a profile that has a folder in docs/benchmarks/." >&2; exit 1; }
	go run golang.org/x/perf/cmd/benchstat@$(BENCHSTAT_VERSION) -format csv $(BENCH_ROOT)/before/go.txt $(BENCH_ROOT)/after/go.txt > $(BENCH_ROOT)/bench.csv
	go run ./scripts/benchreport -csv $(BENCH_ROOT)/bench.csv -before $(BENCH_ROOT)/before -after $(BENCH_ROOT)/after -out docs/BENCHMARKS.md

# Shows the benchmark profiles.
bench-profiles:
	@bash scripts/bench-profile.sh list
