# AGENTS.md

This file gives guidance to coding agents that work in this repository. It holds the key facts
and the rules that the code does not show. `docs/wiki/How-It-Works.md` describes the full
design: the packages, the message flow, the provider layer, the system prompt, and the database.

Tether Agent is a personal AI agent in one static Go binary (Go 1.26, `CGO_ENABLED=0`). It
works from the CLI, from Telegram, from the web dashboard, and from cron. Many behaviors copy
Hermes Agent, the open-source agent that Tether Agent follows. "Hermes" in a comment points to
the source of a rule or a text.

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
make web                                     # builds web/ into internal/dashboard/dist/ (needs Node)
make web-test                                # the Vitest tests of web/
make web-lint                                # oxlint and the Prettier check of web/
make web-format                              # formats web/ with Prettier
go run ./cmd/tether gen-tools-doc > docs/TOOLS.md
go run ./cmd/tether gen-dashboard-types      # writes web/src/api/types.gen.ts
```

The `make bench*` targets and `BENCH_PROFILE` are in `docs/wiki/Benchmarks.md`.

## Architecture

- `cmd/tether`: each subcommand has its own file. `run()` returns an exit code and never calls
  `os.Exit`, so tests call it directly.
- `internal/app` is the composition root. `app.New` builds config, DB, providers, tools, MCP,
  and the agent. It does no network work and starts no process, because
  `TestStartupUnder100ms` measures startup. The browser, MCP servers, media programs, and ACP
  adapters start on the first call and stop when idle.
- Only the gateway role (`Options.Role` `RoleGateway`) polls Telegram and builds the cron
  scheduler, the background `delegate_task` batches, and the dashboard. `App.tick` runs the
  periodic tasks of that role from a table of named tasks.
- Message flow: a channel (`telegram.Channel`, `gateway.CLI`, or `dashboard`) gives the
  message to `gateway.Gateway`. The gateway runs one turn per session key. On a busy key, it
  steers or queues the message. `agent.Agent.RunTurn` runs the loop. `tools.Registry.Dispatch`
  runs the tool calls behind the approval gate (`security.Gate`). Each model call goes through
  a `provider.Chain`: the pinned entry, `primary`, and then `agent.fallback`. A chat turn of an
  owner that stops at a usage limit writes a row of `limit_waits`, and a tick task starts its
  continuation.
- `internal/dashboard` is a gateway channel with its own `net/http` server. `web/` holds the
  page (Vue, TypeScript, Tailwind CSS, and shadcn-vue). Run `make web` before `make build`,
  because git keeps only the placeholder `internal/dashboard/dist/.keep`.
- State: the data dir is `--data-dir`, else `TETHER_HOME`, else `~/.tether`. `state.db` is
  pure-Go SQLite (`modernc.org/sqlite`) with one connection. Do not run a second query while
  rows are open, because it deadlocks. `Gate.ModeOf` queries `chat_modes` at each decision, so
  close all rows before a gate call.
- Migrations are `internal/db/migrations/NNN_*.sql` (embedded, applied in name order). Older
  rows have NULL in a new column, and each reader treats NULL as no data. A `tool_call_id` can
  repeat in a session, so each reader of `code_calls` also limits `at` to a time window.
- Import rules: the table `importRules` in `internal/archtest/imports_test.go` holds the rules,
  and `TestImportRules` checks them. Read the table before you add an import between
  `internal` packages. A package reaches a forbidden package through an interface or a function
  field that `app` sets, for example `tools.Checkpointer`. Only test files import
  `internal/dbtest`. Only `internal/db` and `internal/dbtest` call `db.OpenWith`.

## Rules that span files

- Keep the system prompt of a session byte-stable, because the provider prompt cache needs the
  same bytes. Memory and skill edits do not change a prompt that already exists. CONTEXT is the
  last section, and it holds only stored values. Do not put the current time or another value
  that changes into the prompt. Put a new section before CONTEXT. The observed block of a user
  message (`agent.withObserved`) is a pure function of the stored rows.
- No code changes or deletes a stored row of a running session, because `turnHistory` reads
  only the new rows. `TestMessageWriters` fails on a new writer.
- A new tool implements `tools.Tool` and registers in `App.registerTools` (or
  `registerDelegation`). Then do these steps:
  1. Put the tool in a toolset from `internal/tools/toolsets.go`.
  2. Add a row to `builtinSpecs` in `internal/tools/spec.go`. Give a callable tool its slot in
     `coreCallableOrder` or `allCallableOrder`. Give the row its draft-only rule (`Draft`):
     `DraftAllow` only when the tool cannot send data to a destination that the model selects,
     else `DraftDeny`. A row with no rule fails a test, and a draft-only cron run refuses the
     tool. Set the `Timer` rule of the row: `TimerOwn` when the tool shows its own run time,
     as `terminal` does, and `TimerNone` when the tool waits for the user. The zero value
     `TimerShow` shows the run time of a long call.
  3. Check `agent.ChildBlockedTools` and `agent.ReviewAllowedTools`.
  4. Generate `docs/TOOLS.md` again.
  5. Give the tool an icon in `tools` of `web/src/lib/glyphs.json` when its row has an `Emoji`
     value.
- A new config key goes into `internal/config/config.go`, into `Default()` in
  `internal/config/defaults.go`, and into the table of `docs/CONFIG.md`.
- Each memory change goes through `memory.Store.ApplyContext` (or `Apply`), `Undo`, or `Redo`,
  so `memory_edits` records it. A new memory writer sets `Op.Source`. A new skill writer passes
  a `skills.Origin`.
- A slash command replies with a `gateway.Reply` through `CommandCtx.send`. The text is common
  Markdown.
  1. Escape user text with `gateway.EscapeMarkdown`. Keep `markdownEscapes`
     (`internal/gateway/markdown.go`) and `mdEscapes` (`internal/telegram/format.go`) the same.
  2. Check `c.interactive()`. The CLI shows no buttons, so give it a line with the command to
     send.
  3. Keep each button action at most `ActionMaxBytes` bytes, because Telegram callback data
     has a limit of 64 bytes. An action of a card also carries the 4-hex stamp of its row.
- A new provider preset is a row in `presets` of `internal/config/presets.go`, in ascending
  order of the ID. Add the ID to the two ID lists of `TestPresetTable`, and change the menu
  numbers in the wizard tests. A preset with `Routes` ends with a default route. No test checks
  these places, so update them by hand:
  1. The preset table in `docs/CONFIG.md`, in the same order.
  2. The menu lists in `docs/wiki/Getting-Started.md` and `docs/wiki/Providers.md`. Custom is
     always the last item.
  3. The `EffortStyle` of the row. `mapEffort` in `internal/provider/effort.go` maps an unknown
     style like `chat`.
- A new limit signal of a provider is a row of the class rules in `internal/provider/class.go`,
  a row of its table test, and a row of the limit table in `docs/wiki/Providers.md`. A limit
  that resets by itself is `ClassQuota`. An account that needs a payment is `ClassNoCredit`, and
  it never waits.
- `internal/limitwait` holds the schedule and the texts of each wait. Do not write a second
  schedule. No text has a part of a provider body.
- All Telegram sends and edits of one chat share one budget, `telegram.ChatPace`. A new send
  or edit goes through a typed method of `telegram.Client` that has the chat id. Select the
  class of the call:
  1. A direct reply to the user uses `replyClient`.
  2. A send with no turn, for example a cron delivery, keeps the default class.
  3. A status or preview message uses `queueClient` or `interimClient`.
- A channel that can edit a sent message implements the optional `gateway.StatusChannel`.
  `Gateway.ShowStatus` finds the channel and the target of a key, runs the redactor, and calls
  it. A status text holds no model text and no tool output, so the channel does not mask it.
  Send text with model text or tool output through `Channel.Send`. A status message writes no
  `messages` row.
- A change to a struct in an `internal/dashboard/api*.go` file needs
  `go run ./cmd/tether gen-dashboard-types` and then `make web`. A named string type with a
  fixed set of values registers its values with `registerEnum` in
  `internal/dashboard/gentypes.go`.
- A change in `web/` must pass `make web-lint` and `make web-test`. Load the `shadcn-vue` skill
  before you change `web/`. These rules apply to `web/`:
  1. `web/src/components/ui/` holds code that the shadcn-vue CLI copies. To add a component,
     run `npx shadcn-vue@2.9.0 add <name>` in `web/`.
  2. `web/package.json` pins each version exactly. `web/.npmrc` sets `min-release-age=14`. Do
     not remove that line. A package with an install script needs an entry in `allowScripts`.
  3. Colors come from the tokens in `web/src/styles/app.css`, for example `bg-primary`. Do not
     use a Tailwind palette class such as `bg-blue-500`.
  4. The dashboard shows no emoji. It draws Lucide icons from `web/src/lib/glyphs.json`. A Go
     text that reaches the page with a new mark needs a key in that file.
  5. The tests find elements by role, label, and text, with `@testing-library/vue`.
  6. Each `DataTable` passes a `pageKey` and a `pageLabel`, gives each column a `type`, and
     gets typed rows. Do not write a pager in a page. The optional `phone` field of a column
     (`web/src/lib/table.ts`) changes the place of the column in the phone row.
  7. `web/src/styles/app.css` keeps the classes `.scroll`, `.aside-slot`, `.announce`, and
     `.pulse`, because code outside the templates reads them.
- Reuse `fsutil.Lock`, `fsutil.WriteAtomic`, and `textutil`. Do not write a new copy.
- Code that starts a long child process, for example a command, a script, or a server, calls
  `hostos.StopFirst` directly after the start and before `Wait`. The kernel then stops that
  process for memory before the gateway. A short helper call and the Chrome of the browser tools
  do not call it.
- A test that needs `state.db` uses `dbtest.Open`. Tests reset global state:
  `security.ResetPolicy()`, `provider.SetUserAgent("")`, the command table of
  `gateway.Register`, and `gateway.pickTip` and `gateway.nowFunc`.
- A speed change adds or updates a `Benchmark*` function.
- `internal/skills/testdata/guard_golden.json` is the output of the Hermes threat patterns.
  No tool regenerates it.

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
| Agent rules | `AGENTS.md` | A key fact of the architecture, a command, or a rule that spans files changes. |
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
