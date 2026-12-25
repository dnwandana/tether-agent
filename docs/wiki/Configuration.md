# Configuration

Tether Agent reads all settings from one YAML file, `config.yaml`, in the data folder. This page
explains how the file works and gives the settings that most users change. The full list of keys
and defaults is in
[docs/CONFIG.md](https://github.com/dnwandana/tether-agent/blob/main/docs/CONFIG.md).

`tether setup` writes the first version of the file. See [Getting Started](Getting-Started).

## Files

The data folder is `~/.tether` by default. The `--data-dir` flag or the `TETHER_HOME`
environment variable moves it. The order is `--data-dir`, then `TETHER_HOME`, then `~/.tether`.

| File | Content |
|---|---|
| `config.yaml` | All settings. Keep no secrets in this file. |
| `.env` | API keys, the bot token, and other secrets, as `NAME=value` lines. |

`tether setup` writes the two files with the mode `0600`. Before it changes a file, it saves a
`.bak` copy.

`.env` must have the mode `0600`. The program does not start when the group or other users have
a permission on the file. To fix it, run this command:

```sh
chmod 600 ~/.tether/.env
```

The agent tools cannot write `config.yaml` or `.env`. See [Security](Security#protected-paths).

## How the file works

- Every key has a default. A key that you do not set keeps its default.
- A missing file is valid, but `providers.primary` is necessary. Without it, `tether chat` and
  `tether gateway` stop with an error that tells you to run `tether setup`.
- A string value can refer to a variable with `${NAME}`. The program reads the value from the
  process environment first, then from `.env`.
- A `${NAME}` that is not set stops the load. The error names the variable and the key.
- An enum key with an unknown value stops the load. The error gives the permitted values.
- A number below its minimum, or above its maximum, stops the load. A time in seconds has a
  maximum of 2592000 (30 days). Some pairs must be in order, for example `cron.grace_min_s` and
  `cron.grace_max_s`. The error names the key.
- A value of the wrong type stops the load.
- An unknown key does not stop the load. The program ignores it, so check the spelling of each key.
- `telegram.bot_token` is a special case. When the file does not set it, the program uses
  `$TELEGRAM_BOT_TOKEN`.

### When a change applies

A config change applies after a restart of `tether chat` or `tether gateway`. There are two
exceptions:

- The program reads the skills again at the start of each session. Send `/new` to use a new
  skill.
- The `/reload-mcp` command reloads the MCP servers with no restart.

To restart the gateway, send `/restart` in a chat, or run `systemctl --user reload tether`. See
[Running as a Service](Running-as-a-Service).

## Sections

| Section | What it controls |
|---|---|
| `providers` | The model endpoints: the primary provider and other named entries. See [Providers](Providers). |
| `provider` | Rules for all provider entries: the skip time of a failed entry, the Anthropic output limit, the model list cache and timeout, and the default context window. |
| `agent` | The turn loop: the tool round limit, parallel tools, the vision and delegation providers, the fallback list, the restart drain, the resume of cut turns, the stream idle limit, the limit of same tool failures, and the length of a tool preview. |
| `context` | Compaction, the size limit of tool output, and the limits of the compaction summary. |
| `sessions` | How long the automatic sessions stay in the database, and the result and window limits of `session_search`. |
| `memory` | The size limits of the three memory files, the memory review interval, and the limits of one entry, the lock wait, a read, a search, and the topic list of the prompt. |
| `review` | The background memory and skill review: the rounds, the parallel reviews, and the minimum number of user turns. |
| `skills` | More skill folders, the skill review interval, the skill guard, the git timeout, and the size limits of `skill_manage` and `skill_view`. |
| `web` | `web_search` and `web_fetch`: the backend, the URL limits, the private network block, the HTTP timeout, and the result counts. |
| `browser` | The Chrome path, the idle stop time, the action timeout, the length of the page excerpt, and the settle wait. |
| `terminal` | The command timeout and the secrets that child processes can see. |
| `exec_secrets` | The secrets that go only to the commands that you name, for example `twine upload`. See [Security](Security#bound-secrets). |
| `code_execution` | The limits and the callable tools of `execute_code`. |
| `files` | The line limits of `read_file` and the context lines of `patch`. |
| `checkpoints` | The file checkpoints of `/rollback`: on or off, the count for each project, the size limits, and the age limit. See [Checkpoints](Checkpoints). |
| `todo` | The item count and the item length of the todo list. |
| `delegation` | The limits of `delegate_task` child runs. |
| `approvals` | The approval mode for dangerous commands, in chats and in cron runs. |
| `outbound` | The scan of each send to a target that is not private, the chats that count as private, and `model_guard` with its provider. See [Security](Security#outbound-scan). |
| `goals` | The `/goal` loop: the turn budget, the judge, the gates, and the waits. |
| `toolsets` | The toolsets that each channel can use. |
| `cron` | Parallel cron jobs, the time limits of a run, the rule for missed runs, the run history, and the limit of failures in a row. |
| `gateway` | The message queue, the debounce wait, the page sizes of `/model` and `/sessions`, the skill count of `/help`, the cleanup interval, and the files that an answer can send. |
| `telegram` | The bot: who can use it, group rules, home chat, streaming, status lines, the Bot API timeouts, the media limits, the menu size, and the pairing code time. |
| `dashboard` | The web dashboard: the listen address, the optional TLS files, the proxies and hosts that count, the session life, and the upload limit. |
| `mcp` | The MCP servers and the dial tries of each server. |
| `acp` | Coding agents for the `acp_delegate` tool: the adapter programs, the permission presets, the folders where they can work, and the result size limit. |
| `media` | The backends of text to speech, speech to text, and image generation, their timeouts, the image size, and the limits of `view_image`. |
| `pricing` | The price data sources and manual prices. |
| `update` | The download timeout and the API timeout of `tether update`. |
| `doctor` | The check timeouts of `tether doctor`, and the free disk limit of `tether doctor` and of the low disk notice. |
| `log` | The log level and the log file rotation. |

## Providers

A provider entry is one model endpoint. The entry `primary` is necessary. It is the primary
provider. You can add more entries with names that you choose. The [Providers](Providers) page
gives the presets, the wire formats, the API keys, the fallback chain, and the reasoning effort.

Each entry has these keys:

| Key | Default | Effect |
|---|---|---|
| `preset` | `""` | The id of a preset, for example `openrouter`. It fills `format`, `base_url`, and the API key. |
| `format` | `""` | The wire format: `openai`, `anthropic`, or `responses`. An entry with no preset must set it. |
| `base_url` | `""` | The base URL of the API. |
| `api_key` | `""` | The API key. Use `${NAME}` and keep the value in `.env`. |
| `model` | `""` | The model name that the agent sends. Each entry must set it. |
| `vision` | `false` | When `true`, images go inline to this model. |
| `context_window` | `0` | The context window in tokens. `0` takes the value from the price data, else `provider.default_context_window` (128000). |
| `price_key` | `""` | The LiteLLM price key. Set it when the automatic price match fails. |
| `effort` | `""` | The reasoning effort: `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, or `max`. `""` sends no effort field. The `/effort` level of a session wins. |

A `primary` entry that is not usable stops the load. For example, an entry with no model or a
preset entry with no API key is not usable. Another entry that is not usable loads, but the
fallback chain skips it.

This example has a primary provider and a fallback chain of two entries:

```yaml
providers:
  primary:
    preset: anthropic
    model: claude-sonnet-5-5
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
ANTHROPIC_API_KEY=...
DEEPSEEK_API_KEY=sk-...
OPENROUTER_API_KEY=sk-or-...
```

A preset entry with no `api_key` reads the key env of the preset, for example
`ANTHROPIC_API_KEY`. The fallback chain goes to the next entry only when a call fails before the
first byte of the answer, after the retries of the entry. See
[Providers](Providers#the-fallback-chain).

## Important keys

These keys are the ones that most users change. The full list is in
[docs/CONFIG.md](https://github.com/dnwandana/tether-agent/blob/main/docs/CONFIG.md).

| Key | Default | Effect |
|---|---|---|
| `providers.primary.*` | `""` | The main model endpoint. Necessary. |
| `agent.fallback` | absent | The ordered list of entries for an outage of the primary provider. When the key is absent, the list is the entry `fallback`, if it exists. `[]` turns off the fallback chain. |
| `agent.max_turns` | `90` | The maximum number of tool rounds in one turn. After the last round, the model writes a summary. |
| `agent.tool_concurrency` | `4` | The maximum number of tool calls that run at the same time in one round. It also limits the parallel tool calls of one `execute_code` script. |
| `agent.delegation_provider` | `""` | The provider for child runs. `""` uses the provider of the parent. |
| `agent.vision_provider` | `""` | The provider for `view_image`. `""` uses `primary` when it has `vision: true`. |
| `agent.restart_drain_timeout_s` | `180` | The maximum time in seconds that a stop or a restart waits for the running turns. |
| `agent.resume_freshness_s` | `3600` | A turn that a restart or a crash cut continues at the next start when the cut is not older than this time, in seconds. `0` turns off the resume. An active goal also continues only within this time. Else it pauses. `0` pauses each goal. A goal that waits for a usage limit keeps its wait. |
| `agent.limit_wait_max_s` | `691200` | The longest wait for the reset of a used-up quota, in seconds. Work that stops at a limit continues by itself after the reset: chats, goals, cron jobs, and an open `tether chat`. `0` turns the wait off. Another value must be from 60 to 2764800. |
| `context.compact_threshold` | `0.5` | Compaction starts when the context is above this part of the context window, or above `context.compact_at_tokens`. |
| `context.compact_at_tokens` | `200000` | Compaction also starts when the context is above this number of tokens. `0` turns the cap off. Another value must be from 50000 to 2147483647. |
| `context.tool_output_max_chars` | `50000` | A longer tool output keeps its head and tail. The full output goes to a spill file. |
| `memory.review_interval_turns` | `10` | A background memory review starts after this number of user turns. `0` stops the reviews. |
| `memory.notifications` | `on` | `off` sends no line after a review or a chat turn. `on` sends one silent line with the kind of each change after a review, and the full line with the quote after each chat-turn write to `rules.md`. `verbose` also shows the new text, and a chat turn with a memory write also sends the line. A held write always sends its card. Undo goes through `/memory log` and `/skills log`. |
| `memory.rules_char_limit` | `1000` | The maximum size of the owner rules file, `memory/rules.md`, in characters. The owner rules load first in the system prompt. A rule that does not fit is refused. |
| `skills.review_max_changes` | `3` | The maximum number of skill changes in one background review. The review refuses each change after this number. |
| `skills.history_keep` | `5` | The number of copies that `skills/.history/` keeps for each skill. The copies let you undo a skill change. |
| `skills.curator.enabled` | `true` | When `true`, the gateway runs the skill curator. The curator moves a skill with no read to `skills/.archive/`. It never deletes a skill. `/skills restore <name>` puts a skill back. |
| `skills.curator.interval_hours` | `168` | The minimum time between two curator runs, in hours. |
| `skills.curator.min_idle_hours` | `2` | The curator runs only after this number of hours with no active chat session. |
| `skills.curator.stale_after_days` | `14` | A skill with no read for this number of days is stale. |
| `skills.curator.archive_after_days` | `30` | The curator archives a skill with no read for this number of days. A lower value than `skills.curator.stale_after_days` uses that value. |
| `approvals.mode` | `smart` | The approval mode for dangerous commands: `manual`, `smart`, or `off`. |
| `approvals.chat_mode` | `auto` | The `/mode` of the CLI, the dashboard, and a Telegram private chat of an owner with no stored mode: `guarded` or `auto`. The value `full` is the old spelling of `auto`. An older version reads only the old spelling, so write `full` while a downgrade is possible, or remove the key. A group or forum topic with no stored mode is always `guarded`. Restart the gateway and each open `tether chat` after a change. |
| `approvals.smart_members` | `[]` | The Telegram user ids of the group members whose dangerous commands can go to the smart judge. The judge skips each other member request, and the gate asks the owner. |
| `approvals.cron_mode` | `deny` | The result for a dangerous command and for each `execute_code` script in a cron run: `deny` or `approve`. |
| `approvals.human_only` | `[]` | More rules that need the owner to tap Approve each time. Each entry is a rule ID, for example `git_force_push`, or an MCP tool as `mcp:<server>.<tool>`. The list can only raise a rule. The built-in human-only rules always apply. |
| `approvals.log_retention_days` | `180` | The gateway deletes an approval log row when it is older than this number of days. It also clears the stored args of the inner calls of `execute_code` scripts. `0` keeps all rows and args. |
| `cron.script_timeout_s` | `120` | The time limit of one cron script run, in seconds. It applies to a script job and to the data script of an agent job. At the limit, the program stops the script. A script job sends an alert. In an agent job, the failure goes into the prompt, and the model reports it. The minimum is 1. |
| `cron.agent_timeout_s` | `0` | The time limit of the agent turn of one cron job, in seconds. `0` means no limit. At the limit, the program stops the turn and sends an alert. A partial answer follows the alert. The script of the job does not count. The maximum is 2592000. |
| `cron.quiet_hours` | `""` | A window in the host time zone, `HH:MM-HH:MM`, for example `22:00-07:00`. In the window, cron sends go out with no sound. Nothing is held. The window can cross midnight. `""` turns it off. |
| `cron.brief_at` | `""` | A time in the host time zone, `HH:MM`. Each day from that time, for 2 hours, the gateway tries to send the status text of `/brief`, when one or more things need the owner. `""` turns it off. |
| `goals.max_turns` | `20` | The turn budget of a new goal. |
| `goals.judge_provider` | `""` | The provider entry of the goal judge and of `/goal draft`. `""` uses the chain of the session. |
| `goals.judge_timeout_s` | `30` | The timeout of one judge call or draft call, in seconds. |
| `toolsets.<channel>` | `[all]` | The toolsets for the channels `cli`, `telegram`, `dashboard`, and `cron`. |
| `toolsets.member` | `[web, ask, todo]` | The toolsets that a member turn can use. A member is a user that only `telegram.group_allowed_chats` admits. An empty list gives no tools. |
| `telegram.enabled` | `false` | When `true`, the gateway runs the Telegram channel. |
| `telegram.allowed_users` | `[]` | The Telegram user ids that can use the bot. |
| `sessions.retention_days` | `90` | The gateway deletes cron, subagent, review, and goal judge sessions after this number of days. Chat sessions always stay. |
| `media.cache_retention_days` | `7` | The gateway deletes the files in `cache/media/` and `cache/screenshots/` after this number of days. `0` keeps all files. |
| `log.level` | `info` | The log level: `debug`, `info`, `warn`, or `error`. |

## Toolsets per channel

A toolset is a group of tools, for example `web` or `browser`. The [Tools](Tools) page lists all
toolsets. Each channel has a list of toolsets:

- `cli`: the `tether chat` terminal chat.
- `telegram`: the Telegram bot.
- `dashboard`: the web dashboard.
- `cron`: the scheduled jobs.

The default for each channel is `[all]`. A hidden tool is removed from the request, so the model
does not see it. A cron job or a child run can make its channel list smaller, but it cannot add a
toolset.

`toolsets.member` is not a channel. It limits the turns of a member. A member turn gets the
toolsets of its channel that `toolsets.member` also names. The default is `[web, ask, todo]`. An
empty list gives no tools. A member never gets `cronjob` or `delegate_task`. An unknown toolset name
stops the start. `tether doctor` reports it.

```yaml
toolsets:
  cli: [all]
  telegram: [web, file, memory, skills, ask]
  cron: [web, file, terminal]
```

## Common recipes

### Use a cheaper model for subagents

Add a `cheap` entry under your existing `providers:` block, next to `primary`. Then set
`agent.delegation_provider` to its name. Do not add a second `providers:` key, because YAML
does not allow a duplicate key.

```yaml
providers:
  cheap:
    preset: openrouter
    model: <small model>
agent:
  delegation_provider: cheap
```

### Ask before each dangerous command

These two keys make the gate ask you before each dangerous command, in each chat.
`approvals.mode: manual` makes the gate ask you in a guarded chat. `approvals.chat_mode: guarded`
makes the CLI, the dashboard, and a Telegram private chat guarded. Without this key, these chats
run in `/mode auto`: a command runs with no question, and a check model blocks a dangerous command
that you did not ask for. Restart the gateway and each open `tether chat` after the change. See
[Security](Security#the-approval-gate).

```yaml
approvals:
  mode: manual
  chat_mode: guarded
```

### Limit the tools in Telegram

```yaml
toolsets:
  telegram: [web, memory, skills, ask, vision]
```

### Add an MCP server

```yaml
mcp:
  servers:
    github:
      command: [npx, -y, some-mcp-server]
      env:
        GITHUB_TOKEN: ${GITHUB_TOKEN}
      tools:
        exclude: [delete_*]
        class:
          create_draft: write
```

The tools of this server have the names `mcp_github_<tool>`. The server starts at the first call
and stops when it is idle. See [Tools](Tools#mcp-servers).

- `tools.include` and `tools.exclude` take raw MCP tool names or patterns with `*`. An exclude
  wins.
- `tools.class` sets `read`, `write`, or `send`. It cannot change a human-only tool. See
  [Tools](Tools#tool-classes).
- Send `/reload-mcp` after a change.

### Give coding tasks to Claude Code

Install the adapter, and log in to `claude` one time as the user that runs `tether`. Then
add this block:

```yaml
acp:
  enabled: true
  workdir_allowlist: [~/projects]
  agents:
    claude-code:
      command: [/home/me/.nvm/versions/node/v24.22.2/bin/claude-agent-acp]
```

The model can then call `acp_delegate` with a task and a folder in `~/projects`. Each
permission request of Claude Code comes to you as an approval message.

- `claude-code` and `codex` are built-in agents. An entry with no value turns on the agent
  with the defaults.
- On a host with nvm, set `command` to the absolute path of the adapter. The `tether`
  service does not have the `PATH` of your shell.
- `permission_preset` is `auto` by default. Use `all` or `risky` for more approval prompts.
- Do not put an API key in `env`. The load fails, because the adapter must use the login of
  the host user.

The full list of keys is in
[docs/CONFIG.md](https://github.com/dnwandana/tether-agent/blob/main/docs/CONFIG.md#acp).
See [Security](Security#coding-agents) for the limits of a coding agent.

### Set a price manually

When the usage report shows no cost for a model, set a price in USD for 1M tokens:

```yaml
pricing:
  overrides:
    <model name>:
      input: 0.5
      output: 1.5
      cache_read: 0.05
      cache_write: 0.625
```

`cache_write` is the price of a cache write with the 5-minute cache time. A cache write with
the 1-hour cache time costs 2 times `input`.

An override applies to a provider when the name is its `price_key` or its `model`.
