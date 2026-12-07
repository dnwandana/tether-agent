# AGENTS.md

This file gives guidance to coding agents that work in this repository.

Tether Agent is a personal AI agent in one static Go binary (Go 1.26, `CGO_ENABLED=0`). It
works from the CLI, from Telegram, and from cron. Many behaviors copy Hermes Agent, the
open-source agent that Tether Agent follows. "Hermes" in a comment points to the source of a
rule or a text.

Naming has three forms:

- Prose (docs, comments, prompts, and skills) says `Tether Agent`.
- The repository, the Go module, and the release archives are `tether-agent`.
- Everything at run time is `tether`: the binary (`cmd/tether`), the commands
  (`tether setup`), the data dir (`~/.tether`), and the systemd unit (`tether.service`).

## Commands

```sh
make build                                   # bin/tether
make test                                    # CGO_ENABLED=0 go test ./...
make lint                                    # gofmt -l, go vet, staticcheck
CGO_ENABLED=0 go test ./internal/agent/ -run '^TestName$' -v   # one test
go test -short ./...                         # skips the startup test, which builds a binary
make fuzz FUZZTIME=30s                       # the targets in FUZZ_TARGETS of the Makefile
make bench BENCH_OUT=<dir>                   # runs the benchmarks of the working tree into <dir>
make bench-compare                           # runs the benchmarks on d507ab8 and on the working tree
make bench-report                            # writes docs/BENCHMARKS.md
make bench-profiles                          # shows the benchmark profiles
go run ./cmd/tether gen-tools-doc > docs/TOOLS.md
make web                                     # builds web/ into internal/dashboard/dist/ (needs Node)
make web-test                                # the Vitest tests of web/
make web-lint                                # oxlint and the Prettier check of web/
make web-format                              # formats web/ with Prettier
go run ./cmd/tether gen-dashboard-types      # writes web/src/api/types.gen.ts
go run ./cmd/tether gen-dashboard-hash       # writes internal/dashboard/dist/.source-hash (make web runs it)
```

`make bench-compare` needs the snapshot of `db.go` and `terminal.go` that `make bench-harness`
saved on this machine before the speed changes. The compare stops when the snapshot is missing.
For a short compare, set fewer runs: `BENCH_RUNS=5 BENCH_SUITE_RUNS=1 make bench-compare`.

`BENCH_PROFILE` sets the limits of a benchmark run. The default is `vps-2c4g`.
`make bench-profiles` shows the profiles. A `vps-*` profile limits the cores and the RAM of
your PC. It is not a real VPS: the CPU model, the disk, and the kernel stay the values of your
PC. A `vps-*` profile needs Linux with `taskset` and a running `systemd --user`. Set
`BENCH_PROFILE=host` to run with no limit. See the
[Benchmarks](https://github.com/dnwandana/tether-agent/wiki/Benchmarks) page of the wiki.

## Architecture

- `cmd/tether/main.go`: `run()` returns an exit code and never calls `os.Exit`, so tests
  call it directly. The subcommands are `chat`, `gateway`, `setup`, `doctor`, `skills`,
  `sessions`, `pairing`, `dashboard`, `usage`, `backup`, `restore`, `update`, `version`, `help`, and the
  hidden `gen-tools-doc`, `gen-dashboard-types`, and `gen-dashboard-hash`. Each subcommand has
  its own file in `cmd/tether`.
- `internal/app` is the composition root. `app.New` builds config, DB, providers, tools, MCP,
  and the agent. When `acp.enabled` is true, it also builds the ACP manager (`acp.Manager`) and
  its idle reaper, but it starts no adapter process. Only `Options.Role` `RoleGateway` builds the cron scheduler and the background
  `delegate_task` batches, in the build step `gatewayParts`. When `checkpoints.enabled` is true, `app.New` also builds the
  checkpoint manager (`checkpoint.New`), but it starts no process and makes no folder. Only the
  gateway role runs the skill curator, the sweeps of held memory writes and old notice cards,
  the weekly copy of `state.db`, and the prune of the file checkpoints. `App.tick` runs
  them in the tick of `cron.Scheduler`, from a table of named tasks: `snapshot`, `learn`,
  `curator`, `ckprune`, and `held`. A panic in one task does not stop the next task. The curator check runs at most once an hour, and the
  checkpoint prune at most once a day. `app.New` does no work for them. Only the gateway role
  polls Telegram.
- `internal/dashboard` is one more gateway channel, `dashboard`. It has its own `net/http`
  server, device sessions, an SSE event hub, and JSON routes. `App.AddDashboard` builds it only
  in the gateway role, and `runGateway` starts the listener.
  The hub keeps the last 30 answered cards in memory (`Hub.Answered`), newest first, with the
  header and the preview redacted and cut at 300 characters. It sends them in
  `Snapshot.Answered` and in each `card.done` event. A restart clears them. The scheduler sends
  `job.run` through `cron.Scheduler.RunEnd`, and the goal manager sends `goal.state` through
  `goals.Deps.Changed`. `app` sets both function fields. Each function reads `a.Dashboard` at
  call time and does nothing when the dashboard is off. So `cron` and `goals` never import
  `dashboard`. The old `goal` event (`{"line"}`) of the chat goal line does not change.
  `web/` holds the page (Vue, TypeScript, Tailwind CSS, and shadcn-vue components on Reka UI).
  Run `make web` before `make build`, because git keeps only the placeholder
  `internal/dashboard/dist/.keep`. `TestDashboardTypesCurrent` fails when `types.gen.ts` is
  old. `TestDashboardAssetsCurrent` fails with "Run make web" when the built page is older than
  `web/`. Both tests skip when no page is built.
- Message flow:
  1. `telegram.Channel` or `gateway.CLI` receives the message.
  2. `gateway.Gateway` runs one turn per session key. On a busy key, a plain text goes into
     the running turn as a steer (`agent.SteerQueue`), and other messages wait in the queue.
     Under `Gateway.mu`, one admission step (`admitLocked`) gives the key to a message, steers
     it, merges it, or queues it. One halt step (`haltLocked`) serves `/stop`, `/stop keep`, and
     `/now`.
     A slow command (`Command.Slow`: `/compact`, `/reload-mcp`, and the network forms of
     `/model`) takes its key and runs in its own goroutine. The poll worker of the chat is free
     at once. The key is busy until the command ends.
  3. `agent.Agent.RunTurn` runs the loop. It saves each message as soon as the message exists.
     The first round reads the full history. Each later round reads only the new rows
     (`turnHistory`). The `memory` and `skill_manage` tools put the ids of their changes into the env
     (`tools.AddEdit`). The agent turns them into one silent line (`agent.Notice` with `Line`),
     or, for a command or a held write, a `notices` row and a card, and the gateway adds the
     buttons. `memory.notifications` controls the line. A memory write after outside content
     waits for the owner (`tools.HeldStore`).
  4. When the session has an active goal, `goals.Manager` runs the after-turn step: the wait
     check, the gates, and the judge. On `continue`, the gateway adds a continuation turn to
     the end of the queue. The CLI runs it at once.
  5. `tools.Registry.Dispatch` runs the tool calls. The `terminal` tool goes through
     `security.Gate.Check` (the approval gate). The script text of `execute_code` goes through
     `security.Gate.CheckScript` (through `tools.Gate`). The tool calls of the script
     come back over a Unix socket to `tools.RPCServer`. It checks `tools.CodeCallable` and waits
     for a slot of `max(agent.tool_concurrency, 1)`. Then it takes a read/write lock: the read
     side for a parallel-safe tool, the write side for any other tool. Then it calls
     `Registry.Dispatch` and writes one `code_calls` row for each call. The permission requests
     of the coding agent of `acp_delegate` go through `security.Gate.AskACP`. An MCP tool call
     that is not `read` goes through `security.Gate.CheckMCP` (through
     `tools.Gate`). In read-only mode, `Registry.Dispatch` refuses each call that the
     read-only allow list does not allow. After that check and before `Tool.Run`,
     `Registry.Dispatch` calls the `tools.Checkpointer` when `checkpoints.enabled` is true. It
     takes one checkpoint for each project in each turn (`tools.Env.CheckpointTurn`). A failed
     checkpoint never stops the call.
  6. `provider` streams the answer (`openai`, `anthropic`, or `responses` wire format). An
     OpenCode preset picks the wire format for each model (`provider.routed`). Each model
     call goes through a `provider.Chain` from `provider.Set.ChainFor`. The chain order
     is the pinned entry, `primary`, and then `agent.fallback`. The chain goes to the next
     entry when `provider.Classify` gives a class that allows it. `provider.Health` keeps
     the failures and skips a failed entry for `provider.failure_skip_s` (default 60 s). Before
     it goes to the next entry, the chain tries the same entry again on a Retry class error
     (`provider.Classify`). A used-up quota skips the entry until its reset time. All chains
     share one `Health`.
- State: the data dir is `--data-dir`, else `TETHER_HOME`, else `~/.tether`. `state.db` is
  pure-Go SQLite (`modernc.org/sqlite`) with one connection. Do not run a second query while
  rows are open, because it deadlocks. Migrations are `internal/db/migrations/NNN_*.sql`
  (embedded, applied in name order). `approval_grants` holds the Always answers, `chat_modes`
  holds the `/mode` value of each scope, and `approval_log` holds the decisions. `memory_edits`
  holds one row for each memory change, and `memory_blocks` holds the entries that the owner
  deleted. `memory_held` holds the memory writes that wait for the owner. `notices` holds the
  change cards. `skill_reads`, `skill_flags`, and `skill_copies` hold the skill reads, the curator
  flags, and the skill copies. `messages.outside` holds the outside sources of a message.
  `messages.member` is 1 when a member, not an owner, sent the user row.
  `messages.is_error` and `messages.duration_ms` hold the error flag and the run time of a
  tool row. Older rows have NULL there, and each reader treats NULL as no data.
  `messages.cache_write_tokens` holds the cache writes. In an older Anthropic row, the writes
  are part of `input_tokens`.
  `approval_log.tool_call_id` links a decision to its tool call.
  `code_calls` holds one row for each inner tool call of an `execute_code` script. A
  `tool_call_id` can repeat in a session, so each reader of `code_calls` limits `at` to the
  time window of the call or of the turn. Before a migration of a file
  that has a schema, `db.migrate` copies `state.db` to `snapshots/pre-<NNN>-<time>.db`. The
  `kv` key `rollback_note:<session id>` holds the note of a `/rollback` restore until the
  next turn of that session.
  `Gate.ModeOf` queries `chat_modes` at each decision, so close all rows first. The gateway holds a `flock` on `gateway.lock`.
- Import rules: `tools` cannot import `agent` (`tools.ChildSpecLite` mirrors
  `agent.ChildSpec`), and `gateway` cannot import `app` (`app` builds `gateway.Deps`).
  `goals` cannot import `gateway`, `agent`, or `app`. `app` gives it the provider, cost, and
  batch functions. `internal/acp` imports only `config`, `security`, `db`, `fsutil`, `textutil`, the SDK
  `github.com/coder/acp-go-sdk`, and the standard library. `tools` reaches it through the
  `tools.ACPDelegator` interface. `internal/brief` imports only `cron`, `goals`, `obs`, `db`,
  `sessions`, `textutil`, and the standard library. `cron` cannot import `brief`, `gateway`, or `app`. `internal/dashboard` cannot import `app`,
  `telegram`, or `setup`. `gateway` cannot import `dashboard`. `internal/media` cannot import
  `gateway`. `internal/memory` and `internal/skills` cannot import `db`, `learn`, `tools`, or
  `agent`. `app` gives them `memory.History`, `skills.CopyRecorder`, and `skills.CuratorStore`
  from `internal/learn`. `internal/learn` imports only `db`, `memory`, `skills`, `config`,
  `textmatch`, and the standard library. `tools` cannot import `learn`.
  `internal/checkpoint` imports only `config`, `security`, `fsutil`, and the standard library. `tools`
  reaches it through `tools.Checkpointer`, `agent` through `agent.CheckpointTurns`, and
  `gateway` through `gateway.CheckpointSource`. `app` sets all three. `internal/issues`
  imports only `db`, `sessions`, `textutil`, and the standard library.
  `internal/fsutil` and `internal/textutil` import only the standard library. `TestImportRules` in
  `internal/archtest` checks these rules. Only test files import `internal/dbtest`.
- The browser, MCP servers, media programs, and ACP adapters (`claude-agent-acp`,
  `codex-acp`) start on the first call and stop when idle. `app.New` must not do network work, because `TestStartupUnder100ms` measures startup. For
  example, `provider.ModelCache` makes no call before the first `/model <entry>`.

## Rules that span files

- Keep the system prompt of a session byte-stable. The provider prompt cache needs the same
  bytes. `agent.PromptCache` keys a prompt by session, model override, prompt override,
  compaction count, compaction time (`PromptKey.CompactedAt`), MCP generation, and mode.
  Memory and skill edits do not change a prompt that already exists. CONTEXT is the last
  section of the system prompt, and it holds only stored values: the session start or the time
  of the latest compaction. Do not put the current time or another value that changes into
  CONTEXT. Put a new section before CONTEXT. The agent splits the system prompt at
  `"\n\n## CONTEXT\n"` (`agent.contextHeader`) and sends the length of the part before it as
  `provider.Request.SystemStable`, so a cache marker covers only that part. The observed block
  of each user message (`agent.withObserved`) is a pure function of the stored rows, so each
  request starts with the bytes of the request before it. Each block ends with
  `agent.CurrentHeader` (`[Addressed message]`). The note after a `/rollback` restore goes in
  front of the next user message, not into the system prompt.
- A new tool implements `tools.Tool` and registers in `App.registerTools` (or
  `registerDelegation`). Then do these steps:
  1. Put the tool in a toolset from `internal/tools/toolsets.go`. A new set also goes into
     `AllToolsets()`.
  2. Add a row to `builtinSpecs` in `internal/tools/spec.go`. Give a callable tool its slot in
     `coreCallableOrder` or `allCallableOrder`. A tool with no callable tier is never callable
     from a script. Then check the allow lists and block lists of `agent`:
     `agent.ChildBlockedTools` and `agent.ReviewAllowedTools`.
  3. Give a tool with the rule `ReadOnlyPerCall` a `ReadOnlyCall` method.
     `TestEachToolHasSpec` in `internal/tools` fails until the tool has a complete row.
  4. Generate `docs/TOOLS.md` again. `TestGeneratedDocIsCurrent` fails when it is out of date.
  5. Give the tool an icon in `tools` of `web/src/lib/glyphs.json` when its row has an
     `Emoji` value. `TestGlyphsCover` in `internal/dashboard` fails until it has one.
- A change to a struct in an `internal/dashboard/api*.go` file needs
  `go run ./cmd/tether gen-dashboard-types` and then `make web`. A named string type with a fixed
  set of values, for example `dashboard.SetupState`, registers its values with `registerEnum` in
  `internal/dashboard/gentypes.go`. The generator then writes a string union in `types.gen.ts`,
  for example `type SetupState = "done" | "open" | "unknown"`. A Go test checks that the
  constants match the registry.
- A change in `web/` must pass `make web-lint` (oxlint and Prettier) and `make web-test`.
  `make web-format` fixes the format. Prettier skips `web/src/api/types.gen.ts`, because
  `TestDashboardTypesCurrent` compares it byte for byte with the generator output.
- `web/src/components/ui/` holds shadcn-vue code that the shadcn-vue CLI copies. Load the
  `shadcn-vue` skill before you change `web/`. To add a component, run
  `npx shadcn-vue@2.9.0 add <name>` in `web/`. Then make sure that each version in
  `web/package.json` stays exact. The copied files are part of the source, so keep them in the
  repository.
- `web/package.json` pins each version and each `overrides` value exactly. `web/.npmrc` sets
  `min-release-age=14`, so `npm install` takes only versions that are 14 days old or older. A
  package with an install script needs a name-only entry in `allowScripts` of
  `web/package.json`. The default entry is `false`. `web/package.test.ts` fails until each
  install script in the lock file has an entry. For a security fix that is newer than 14 days,
  run one `npm install` with `--min-release-age=0`. Do not remove the line from `.npmrc`. These
  settings need npm 11.16 or later (the `engines` of `web/package.json`).
- Colors come from the tokens in `web/src/styles/app.css`, for example `bg-primary` and
  `text-muted-foreground`. Do not use a Tailwind palette class such as `bg-blue-500`.
- The dashboard shows no emoji. It draws Lucide icons in place of the emoji of Telegram and
  the CLI, and it keeps their words. A Go text that reaches the page with a new mark needs a
  key in `web/src/lib/glyphs.json`. `TestGlyphsCover` in `internal/dashboard` fails until it
  has one. A source file under `web/src` has no mark. `web/src/lib/glyphs.guard.test.ts`
  fails on one.
- The component and page tests of `web/` find elements by role, label, and text, with
  `@testing-library/vue`.
- Each `DataTable` passes a `pageKey` and a `pageLabel`, and gives each column a `type`.
  `DataTable` is generic. Give it typed rows, and do not cast a row. The pager and the fixed
  column widths come from `DataTable`. Do not write a pager in a page.
- `web/src/styles/app.css` keeps the classes `.scroll`, `.aside-slot`, `.announce`, and `.pulse`,
  because code outside the templates reads them.
- A new config key goes into the structs in `internal/config/config.go` and into `Default()` in `internal/config/defaults.go`. Add
  its row to `docs/CONFIG.md`. `internal/config/docs_test.go` compares each yaml key and its
  default with that table.
- Each memory change goes through `memory.Store.ApplyContext` (or `Apply`), `Undo`, or `Redo`, so
  `memory_edits` records it. A new memory writer sets `Op.Source` to a `memory.Source*` value. A
  new skill writer passes a `skills.Origin` to the `skills.Manager` method. A new button action of
  a card carries the 4-hex stamp of its row, and it stays within `ActionMaxBytes`.
- A slash command replies with a `gateway.Reply` through `CommandCtx.send`. The text is common
  Markdown. Do these steps:
  1. Escape user text, for example a title, a model name, or an error, with
     `gateway.EscapeMarkdown`. Keep `markdownEscapes` in `internal/gateway/markdown.go` and
     `mdEscapes` in `internal/telegram/format.go` the same. `TestEscapeListsMatch` checks it.
  2. Check `c.interactive()`. The CLI shows no buttons, so give it a line with the command to
     send.
  3. Keep a button action short. Telegram callback data has a limit of 64 bytes, and
     `telegram.encodeCmd` cuts a longer action. Keep each action at most `ActionMaxBytes`
     bytes (`internal/gateway/modellist.go`). The `/model` buttons also use `modelEntryMaxBytes`.
     A tap runs the action as a typed command through `Gateway.Submit`.
- A new provider preset needs these steps:
  1. Add a row to `presets` in `internal/config/presets.go`. The table order is the wizard
     order. Put the row in its place in ascending order of the ID. `TestPresetsSorted` fails
     on a row out of order.
  2. Add a row to the preset table in `docs/CONFIG.md`, in the same order. No test checks that
     table.
  3. Add the ID to the two ID lists of `TestPresetTable` in `internal/config/presets_test.go`.
  4. Change the menu numbers in the wizard tests and in the menu lists of
     `docs/wiki/Getting-Started.md` and `docs/wiki/Providers.md`. Custom is always the last
     item.
  5. Give the row an `EffortStyle` that `mapEffort` in `internal/provider/effort.go` handles.
     `mapEffort` maps an unknown style like `chat`.
  6. A preset with `Routes` ends with a default route, with no `Models` and no `Prefixes`.
     Give each route an `EffortStyle` that `mapEffort` handles.
     `TestPresetRoutesEndWithDefault` and `TestPresetRouteStyles` check the routes.
- All Telegram sends and edits of one chat share one budget, `telegram.ChatPace`. A new send
  or edit goes through a typed method of `telegram.Client` that has the chat id.
  `Client.Call` gives no chat, so its calls skip the budget. Select the class of the call:
  1. A direct reply to the user, for example a command reply, an ack, or a prompt, uses
     `replyClient`. It waits for the 1 s slot and the flood end, but not for the group window.
  2. A send with no turn, for example a cron delivery, keeps the default class. It also
     waits for the group window.
  3. A status or preview message uses `queueClient` or `interimClient`. A full budget gives a
     `*paceHold` at once. A hold is not a flood and not a try.
- Reuse `fsutil.Lock`, `fsutil.WriteAtomic`, and `textutil`. Do not write a new copy.
- Tests reset global state: `security.ResetPolicy()`, `provider.SetUserAgent("")`, the command table of
  `gateway.Register`, and `gateway.pickTip` and `gateway.nowFunc`.
- `internal/skills/testdata/guard_golden.json` is the output of the Hermes threat patterns.
  No tool regenerates it.
- A test that needs `state.db` uses `dbtest.Open`. A speed change adds or updates a `Benchmark*`
  function. `make bench-report` writes `docs/BENCHMARKS.md`.
- No code changes or deletes a stored row of a running session, because `turnHistory` reads only
  the new rows. The steer update and the retention delete are the only writers.
  `TestMessageWriters` fails on a new one.

## Docs to sync

A change updates its docs in the same change. A spec has a "Docs" section with one row for each
place that changes: the file, the `path:line` or the heading, the text today, and the change. Write
"no change" for each doc family with no hit. Find the places with a search, not from memory:

1. List the terms that the change adds, renames, or removes: commands, flags, config keys, tool
   names, user-facing texts, file names, and behaviors.
2. Search each term and the old text of each changed behavior in each doc family below.
3. Search all tracked files last: `git ls-files | xargs grep -nE '<pattern>'`. For a short term
   such as `now`, use a pattern with boundaries, for example `(^|[^a-z-])/now\b`.
4. If the change renames a heading in `docs/wiki/`, search the wiki for links to its anchor
   (`#<heading-slug>`).

| Doc family | Files | Update it when |
| --- | --- | --- |
| README | `README.md` | The feature list, the install, the quick start, or a command example changes. |
| Agent rules | `AGENTS.md` | The architecture, the message flow, a command, a package rule, or a rule that spans files changes. |
| Config | `docs/CONFIG.md` | A config key, its default, or a preset changes. |
| Tools | `docs/TOOLS.md` | A tool changes. Generate it with `go run ./cmd/tether gen-tools-doc`. |
| Security | `docs/SECURITY.md` | The approval gate, a protected path, a secret, or a sandbox rule changes. |
| Wiki | `docs/wiki/*.md` | The behavior that a page describes changes. A new page also goes into `_Sidebar.md`. |
| Help text | `cmd/tether/help.go`, the command table of `gateway.Register`, `helpTelegram` and `helpCLI` in `internal/gateway/helpcmd.go`, the Telegram `BotCommands` | A command, a flag, or its description changes. |
| Web dashboard | `web/src/` | A command, a setting, or a behavior that the page shows changes. |
| Text that the agent reads | `internal/agent/base_prompt.md`, `internal/skills/bootstrap/*/SKILL.md` | A tool, a command, or a behavior that the agent tells the user about changes. |
| Credits | `NOTICE` | The change ports code from Hermes or from another project. |

Code comments change with their code.

## Writing style

- Write comments, docs, and user-facing strings in ASD-STE100 Simplified Technical English,
  like the existing text.
- Do not cite planning notes in committed text: no section numbers, feature codes such as
  `G2.5`, or task numbers. Those notes are not in the repository. State the fact directly.
