# Tether Agent

Tether Agent is a personal AI agent in one static Go binary. It works from the CLI, from
Telegram, from an optional web dashboard, and from cron jobs. It has tools for the shell, files,
the web, a browser, memory, skills, a task list, delegation, MCP servers, and media. An
`execute_code` script can call these tools in a loop and in parallel. It can give coding tasks
to Claude Code and Codex over the Agent Client Protocol (ACP). With `/goal`, the
agent keeps working over several turns until a judge model says that the goal is done. With the optional file checkpoints, `/rollback`
puts the files of a project back to the state before a turn. `/trace` shows the time and the cost
of the last turn.

The agent uses little CPU and RAM when it is idle. Heavy parts start on the first call and
stop when they are idle. These parts are the browser, the MCP servers, the media programs, and
the adapters of the coding agents.

The [wiki](https://github.com/dnwandana/tether-agent/wiki) has the full guide.

## Quick start

1. Download the archive for your platform from the releases page. The platforms are
   linux/amd64, linux/arm64, and darwin/arm64.

   ```sh
   tar -xzf tether-agent_<version>_linux_amd64.tar.gz
   install -m 0755 tether ~/.local/bin/tether
   ```

   Run `tether` with no command to see all the commands.

2. Run the setup wizard. The wizard asks for your provider from a list of presets. The last
   item, Custom, is for an endpoint with no preset. Then the wizard gets the model list from
   the provider. Type a number, a text to filter the list, or a model ID. If the list call
   fails, type the model ID.

   Then the wizard asks for an optional list of fallback providers and an optional Telegram
   bot. It sends a test call to each provider. It writes `~/.tether/config.yaml` and
   `~/.tether/.env`.

   ```sh
   tether setup
   ```

3. Run the checks. Each line shows ✓, ⚠, or ✗, and a next action. It also tells you when a
   newer release is available.

   ```sh
   tether doctor
   ```

4. On Linux, start the gateway as a systemd user service. The gateway runs Telegram and cron.
   The setup wizard can write the unit file for you. `loginctl enable-linger` keeps the service
   on after you log out.

   ```sh
   systemctl --user daemon-reload
   systemctl --user enable --now tether
   loginctl enable-linger $USER
   ```

5. Chat from the terminal. A `chat` process can run next to the gateway.

   ```sh
   tether chat
   ```

6. Later, get the newest release with `tether update`. Run `tether update --check` to only see
   if there is one. On a terminal, the command asks to restart the gateway. When a new release
   cannot start 3 times in a row, the systemd unit puts the previous binary back, and
   `tether update` skips that release. `tether update --rollback` puts the previous binary
   back by hand. The automatic rollback needs the new unit. After the update, run `tether setup`
   once and answer yes at "Write the systemd unit?". Then run `systemctl --user daemon-reload`.
   The new unit also has the stop settings of v0.7.0.

   ```sh
   tether update
   ```

## Configuration example

This example uses OpenAI as the primary provider. DeepSeek and OpenRouter are the fallback
providers, in that order. Each entry uses a preset, so it needs only a model. The preset gives
the format, the base URL, the name of the key variable, and the provider quirks. Put the API
keys in `~/.tether/.env` (mode 0600).

```yaml
# ~/.tether/config.yaml
providers:
  primary:
    preset: openai
    model: gpt-6.1-sol
  deepseek:
    preset: deepseek
    model: deepseek-v4-pro
  openrouter:
    preset: openrouter
    model: z-ai/glm-5.3
agent:
  fallback: [deepseek, openrouter]
```

```sh
# ~/.tether/.env
OPENAI_API_KEY=...
DEEPSEEK_API_KEY=...
OPENROUTER_API_KEY=...
```

Each model call goes through a chain of entries. The order is the entry of the `/model` pin,
then `primary`, then the entries of `agent.fallback`. The call goes to the next entry only on
one of these failures before the first byte of the answer:

- No connection.
- HTTP 5xx, 429, 401, 402, 403, or 408.
- An HTTP 400 with a billing or quota text.

Other errors stop the call. The chain skips an entry that is not usable, for example an entry
with no API key. The chain skips a failed entry for 60 seconds (`provider.failure_skip_s`).
Before the chain goes to the next entry, it tries the same entry again on a short error (a 429,
a 5xx, or a dropped connection). A used-up plan quota goes to the next entry at once, and the
chain skips the entry until the reset time.
When no entry works because of a limit, the task waits and continues by itself after the reset.
This applies to chats, goals, cron jobs, and an open `tether chat`.
`agent.limit_wait_max_s: 0` turns it off.
A turn stays on the entry that answered. `agent.fallback: []` turns off the fallback.
If the config has no `agent.fallback` key, an entry with the name `fallback` is the list. See
[The fallback chain](https://github.com/dnwandana/tether-agent/wiki/Providers#the-fallback-chain) in the wiki.

Send `/model` to change the model of a session. It shows the providers. `/model <provider>`
shows the model list of that entry: buttons in Telegram, and a numbered list in the CLI. Send
`/effort` to change the reasoning effort. All keys and their default values are in
[docs/CONFIG.md](docs/CONFIG.md).

## Backup and restore

`tether backup` saves `state.db`, `config.yaml`, the memory, the skills, and the scripts to one
`.tar.gz` archive in `~/.tether/backups/`. The archive holds no `.env` and no literal keys. It
holds your messages, so keep it private.

To make a backup each night, add this line to your user crontab (`crontab -e`). Cron does
not read your shell `PATH`, so give the full path of the binary:

```sh
0 3 * * * $HOME/.local/bin/tether backup
```

Each backup is a new file. Delete the old archives in `~/.tether/backups/` from time to time.

Tether Agent also copies `state.db` by itself into `~/.tether/snapshots/`, before each schema
migration and each week. It keeps the 2 newest copies of each kind. `tether backup` does
not include them.

To move Tether Agent to a new host, do these steps:

1. Run `tether backup` on the old host.
2. Copy the archive and `~/.tether/.env` to the new host.
3. Run `tether restore FILE` on the new host.
4. Run `systemctl --user start tether`.

Stop the gateway and close `tether chat` before a restore. The restore moves the replaced data
to `~/.tether/pre-restore-<time>/`.

## Install a skill

A skill is a folder with a `SKILL.md` file. The binary has an index of public skills. Show the
index, and filter it with a word:

```sh
tether skills list --available
tether skills list --available pdf
```

Install a skill by its name in the index, or from a local folder, a git URL, or a GitHub repo:

```sh
tether skills install pdf
tether skills install openai/skills --skill playwright
tether skills install ./my-skills
```

The install scans the skill with the skill guard, shows the findings, and asks you to confirm.
The guard does not catch everything, so read the files of a skill before you use it. The
install records the skill in `~/.tether/skills/.hub/lock.json`. A remote install needs the `git`
program. A session that already runs keeps its skill list. Send `/new` to use the new skill.

To see if an installed skill has a newer version at its source, run:

```sh
tether skills check
```

Before each change of a skill, the program keeps a copy of the skill folder. `tether skills log`
shows the changes, and `tether skills undo <copy id>` puts a skill back. The skill curator moves a
skill that nobody reads or changes for 30 days to `~/.tether/skills/.archive/`.
`tether skills stale` shows the skills that it can move, `tether skills keep <name>` keeps a
skill, and `tether skills restore <name>` brings an archived skill back.

## Memory

The agent keeps three memory files in `~/.tether/memory/`: `rules.md` holds your standing
rules, `memory.md` holds facts, and `user_profile.md` holds facts about you. A background review
sends one silent line with its changes. `/memory log` shows the last changes and undoes one.
`/memory` shows the files, and `/memory tidy` merges entries. A memory write after outside
content, for example a web page, waits for your answer in `/memory held`.

## Architecture

- One binary has two roles: `gateway` runs Telegram, cron, and the optional web dashboard, and
  `chat` runs the CLI.
- Both roles share `state.db` (SQLite in WAL mode) in the data folder `~/.tether`.
- Each agent run is a goroutine: a chat turn, a cron run, a child task, or a review.
- A run calls a provider (OpenAI, Anthropic, or Responses wire format) with the tools of its
  toolsets.
- An approval gate checks dangerous shell commands and MCP tool calls before they run. A goal
  gate is checked when you add it and again before each run.
- The browser, MCP servers, media programs, and the adapters of the coding agents start on the
  first call and stop when idle.

## Build from source

You need Go 1.26 or later, and Node 24.18 or later (or Node 26.3 or later) with npm 11.16 or later
for the page of the web dashboard. The build does not use CGO.

Git keeps no built page. Run `make web` before `make build`. It builds the page from `web/` into
`internal/dashboard/dist/`, and the binary embeds it. A binary that you build before `make web`
works, but its dashboard shows only a note.

To install with Go, run `go install github.com/dnwandana/tether-agent/cmd/tether@latest`. That
binary has the version `dev`. `tether update` then needs `--force`, and `tether doctor` does
not check for a newer release. It also has no dashboard page, because `go install` cannot run
`make web`. Use `make web` and then `make build VERSION=v1.2.3` to set a version.

```sh
make build          # bin/tether
make test           # all tests
make test-race      # all tests with the race detector (needs CGO)
make lint           # gofmt, go vet, staticcheck
make cross          # bin/tether-<os>-<arch> for the three release platforms
make test-release   # runs cross and the release checks
make fuzz           # runs each fuzz target for FUZZTIME (default 30s)
make startup-check  # checks that the startup takes less than 100 ms
make soak           # runs the soak test for SOAK_MINUTES (default 5)
make bench-compare  # runs the benchmarks on d507ab8 and on the working tree
make bench-report   # writes docs/BENCHMARKS.md
make bench-profiles # shows the benchmark profiles
make web            # rebuilds internal/dashboard/dist/ from web/ (needs Node)
make web-test       # runs the frontend tests (needs Node)
make web-lint       # runs oxlint and the Prettier check on web/ (needs Node)
make web-format     # formats web/ with Prettier (needs Node)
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

## Documentation

- [docs/CONFIG.md](docs/CONFIG.md): all configuration keys and their defaults.
- [docs/TOOLS.md](docs/TOOLS.md): the tools and their toolsets.
- [docs/SECURITY.md](docs/SECURITY.md): approvals, protected paths, secrets, and redaction.
- [docs/wiki/Dashboard.md](docs/wiki/Dashboard.md): the web dashboard, its sign-in, and its pages.

## Credits

Tether Agent is inspired by [Hermes Agent](https://github.com/NousResearch/hermes-agent) from
Nous Research. Some parts are ports of Hermes Agent code to Go, for example the approval rules,
the secret redaction, the skill guard, and some prompts. Hermes Agent uses the MIT License. See
[NOTICE](NOTICE) for the list of these parts and the Hermes Agent copyright notice. NOTICE also
lists the packages and the copied code in the web dashboard page.

## License

Tether Agent uses the MIT License. See [LICENSE](LICENSE).
