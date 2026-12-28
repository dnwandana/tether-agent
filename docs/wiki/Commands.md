# Commands

Tether Agent has two kinds of commands:

- **CLI subcommands** run in your shell, for example `tether setup`.
- **Slash commands** go into a chat, for example `/new`. They work in Telegram and in
  `tether chat`.

## CLI subcommands

### Help

Each of these forms shows the help of one command:

```sh
tether help update
tether update help
tether update --help
```

`tether` with no command shows the main help. An unknown command shows the nearest match.

### The data dir

Most commands take `--data-dir DIR`. Tether Agent selects the data dir in this order:

1. `--data-dir`
2. the `TETHER_HOME` environment variable
3. `~/.tether`

Use the same data dir for all commands. A different `TETHER_HOME` in another terminal changes a
different `state.db`.

You can put flags after the positional arguments.

### The table

| Command | Purpose | Flags | Example |
|---|---|---|---|
| `setup` | Runs the setup wizard in five steps: the primary provider (a preset or Custom), the fallback chain, Telegram, the host programs, and the systemd unit. See [Providers](Providers). | `--system` writes a system unit instead of a user unit. Under `sudo`, the data dir and its files belong to the user who called `sudo`. | `tether setup` |
| `doctor` | Checks the config, `.env`, each provider entry, Telegram, `state.db`, the last answer, the data folder, the memory, the host programs, the systemd unit, MCP, the coding agents of `acp` (when `acp.enabled` is `true`), the disk, the release, the automatic snapshots, the cron jobs, the last stop, and the file checkpoints. Exits with 1 if a check fails. `--issues` shows the repeated failures of the last 7 days in place of the checks, and always exits with 0. See [Troubleshooting](Troubleshooting#repeated-failures). | `--issues`, `--days N` (with `--issues`; the default is 7, the maximum is 90) | `tether doctor`, `tether doctor --issues --days 30` |
| `chat` | Starts a chat in the terminal. | `--log-stderr`, `--log-level` | `tether chat` |
| `gateway` | Runs Telegram, cron, and the dashboard (when it is on) until it gets SIGINT or SIGTERM. | `--log-stderr`, `--log-level` | `tether gateway` |
| `sessions list` | Shows the 50 newest sessions. | | `tether sessions list` |
| `sessions export <id>` | Writes one session as redacted JSONL. The default file is `<data dir>/exports/<id>.jsonl`. | `--out FILE` | `tether sessions export <id> --out chat.jsonl` |
| `sessions trace <id>` | Prints the last finished turn of a session: each model call and each tool call, with its time, its cost, and its error flag. Each tool call of an `execute_code` script gets its own `script` line. `--turn N` counts back: `--turn 2` is the turn before the last. An unknown ID prints the usage of `sessions`. | `--turn N` | `tether sessions trace <id> --turn 2` |
| `skills` | The subcommands are `list`, `install`, `uninstall`, `check`, `update`, `reset`, `stale`, `keep`, `unkeep`, `restore`, `archived`, `log`, `undo`, and `curate`. See [Skills](Skills). | `--available`, `--skill`, `--ref`, `--yes`, `--force` | `tether skills install openai/skills --skill playwright` |
| `pairing` | The subcommands are `list`, `approve`, and `revoke`. See [Telegram](Telegram#pairing). | | `tether pairing approve K7Q2MXRP` |
| `dashboard` | The subcommands are `link` (a one-time sign-in link, 5 minutes), `devices` (the signed-in devices), and `signout-all` (ends every device session). Each needs a terminal: the agent cannot run them. See [Dashboard](Dashboard). | | `tether dashboard link` |
| `usage [today\|7d\|30d\|all]` | Shows the calls, the tokens, the cached input tokens, the cache hit rate, the speed, and the cost of each model. A line under the table shows the total cache and hit rate, and the cache writes when there are any. A range counts all chats and all groups. The default range is `today`. `all` shows all stored usage. The cost comes from the price that Tether Agent stored with each call. | | `tether usage 7d` |
| `backup` | Writes a backup archive of the data dir. | `--out PATH` or `--out -` | `tether backup` |
| `restore FILE` | Restores a backup archive. `-` reads from stdin. | `--yes` | `tether restore --yes backup.tar.gz` |
| `update` | Installs the latest release over the binary. It keeps the old binary as `<binary>.prev`. `--rollback` puts it back and restarts the gateway. See [Running as a Service](Running-as-a-Service#the-rollback-guard). | `--check`, `--tag vX.Y.Z`, `--force`, `--restart`, `--no-restart`, `--rollback` | `tether update --check` |
| `version` | Shows the version. | | `tether version` |
| `help [command]` | Shows the main help or the help of one command. | | `tether help skills` |

`chat` can run at the same time as the gateway. Only one gateway can run for each data dir.

For backup, restore, and update, see [Running as a Service](Running-as-a-Service).

## Slash commands

Send a slash command as a chat message. The "Busy" column shows if the command works while a
task runs.

| Command | Arguments | Effect | Telegram buttons | Busy |
|---|---|---|---|---|
| `/new`, `/reset` | | Stops the task, clears the queue, and starts a new session. The new session has no `/model` pin, no `/effort` level, and no `/prompt` text. Only `/fork` copies them. The reply shows the model and the context size. An active goal of the old session pauses. The coding agent sessions of the old session close. | | yes |
| `/sessions` | `[page] [search]` or `archived` | Lists the sessions of this chat, 8 for each page (`gateway.session_page_size`). | A number button for each session. ◀ Prev and Next ▶. | yes |
| `/resume` | `[<id>]` or `[page] [search]` | Changes to another session. With no ID, it shows the list. It also takes a session out of the archive. An active goal of the current session pauses. An active goal of the session that you change to continues. | Number buttons | no |
| `/rename` | `[<id>] <title>` | Changes the title of the session. With no argument, it shows the title. The dashboard can name the ID of another dashboard session. | | yes, with the ID of a session that does not run a turn |
| `/archive` | `[<id>]` | Hides the session from `/sessions`. An active goal of the current session pauses. The dashboard can name the ID of another dashboard session. | ↩️ Undo, 🆕 New session. After an archive by ID, Undo runs `/unarchive <id>`. Else Undo runs `/resume <id>`. | yes, with the ID of a session that does not run a turn |
| `/unarchive` | `[<id>]` | Takes a session out of the archive. It does not change to the session, and the goal of the current session does not pause. With no ID, it shows the archived sessions. Owner only. | | yes |
| `/delete` | `[<id>] [confirm]` | Deletes a session after a confirmation. With no ID, it shows the list. It also deletes the goal of the session and closes its coding agent sessions. The dashboard can name the ID of another dashboard session. | 🗑 Delete, Cancel | no |
| `/model` | `[<provider>[:<model>]]`, `<provider> config`, `providers`, or `clear` | With no argument or with `providers`, it shows the provider entries and the model that answers now. `/model <provider>` shows the model list of the entry. A model from the list, `config`, or `<provider>:<model>` sets the model for this session. `clear` uses the primary provider again. | One button for each provider entry. The list has 8 model buttons for each page (`gateway.model_page_size`), ◀ Prev and Next ▶, ↩ Providers, and ↻ Refresh. After a change, ↺ Use the default. | no |
| `/effort` | `[<level>]` or `default` | Sets the reasoning effort for this session. See [/model and /effort](#model-and-effort). | `default` and the seven levels. After a change, ↺ Use the default. | no |
| `/prompt` | `set <text>`, `show`, or `clear` | Replaces the base prompt for this session only. | 🧹 Use the base prompt | no |
| `/fork` | `[title]` or `from <id> [title]` | Copies the session and changes to the copy. An active goal of the current session pauses. On the dashboard, `/fork from <id>` copies any session, also a Telegram or CLI session, into a new dashboard session and changes to it. The copied messages of a cron run, a subagent run, or a user who is not an owner do not count as your words for the check of auto mode. | `↩️ Back to "<title>"` | no |
| `/compact` | | Summarizes the older messages now, also in the wait after a failed compaction. The reply shows the number of replaced messages and the context size before and after. When the compaction fails, the reply shows the cause, and the chat keeps all its messages. | | no |
| `/reload-mcp` | | Reloads the MCP servers. The next request does not use the prompt cache. For each server, the reply lists the tools that are read-class only from the read-only hint of the server, at most 10 names. | | no |
| `/usage` | `[today\|7d\|30d\|all\|session]` | Shows the tokens, the cached input tokens, the cache hit rate, and the cost for each model. A line under the table shows the cache writes, when there are any. The default range is `today`. A range counts all chats and all groups, and the header says "all chats". `all` shows all stored usage. `session` counts the current session and its subagents, reviews, goal judge calls, and side calls (compaction, `view_image`, smart approval, and the check of auto mode). A fork counts only the calls after the fork. `session` also shows the number of compactions. In the terminal, the last line shows the ranges. A member gets the `session` form. See [Owners and members](#owners-and-members). | Today, 7 days, and 30 days in the first row. All and Session in the second row. | yes |
| `/trace` | `[N]` | Shows the time and the cost of the last finished turn of this session: the model calls, the subagents, the reviews, the 5 slowest tools with their error count, the approvals, and the count of script calls. The approvals line also counts the decisions of the subagents of the turn, for example `approvals: 2 by auto check, 1 by auto block`. A subagent of a subagent does not count. `/trace 2` shows the turn before it. A turn that still runs does not count. It makes no model call. Owner only. | | yes |
| `/help` | `[skills]` | Shows the main commands and the first 10 skill commands (`gateway.help_max_skills`). `/help skills` shows all skill commands. For a member, it lists only the member commands and the skill commands. | | yes |
| `/stop` | `[keep]` | Stops the task. `keep` keeps the waiting messages. It also pauses an active goal. | | yes |
| `/steer` | `<text>` | Adds guidance to the running task. | ⚡ Do this now | yes |
| `/now` | | Stops the task and runs your waiting message now. | | yes |
| `/wait` | `[cancel\|now\|ok]` | Shows or stops the wait for a usage limit, or tries again at once. Owner only. See [The wait for a usage limit](#the-wait-for-a-usage-limit). | ❌ Cancel, then ▶ Try now | yes |
| `/goal` | `[<text>]`, `status`, `show`, `draft <text>`, `pause`, `resume`, `clear`, `wait <pid> [reason]`, `unwait`, or `gate list\|add <command>\|remove <n> [<hash8>]\|clear` | Sets a goal and starts the first goal turn. After each turn, a judge model checks the answer, and the next goal turn starts until the goal is done. With no argument, it shows the status. On the dashboard, `--session <id>` acts on the goal of another session. See below. See [Goals](Goals). | Pause and Clear for an active goal. Resume and Clear for a paused goal. On a goal pause notice: Resume and Clear. For a dangerous gate: Add gate and Cancel. | yes, except a new goal text and `draft` |
| `/subgoal` | `[<text>]`, `remove <n> [<hash8>]`, or `clear` | Adds a criterion to the goal. With no argument, it lists the criteria. See [Goals](Goals). | | yes |
| `/todo` | | Shows the task list of the session. It makes no model call. See [Goals](Goals#the-task-list). | | yes |
| `/rollback` | `[<n> \| <hash> [go\|all]]` | Lists the 10 newest file checkpoints of the sessions of this chat, shows one checkpoint, or restores it. `go` restores the files that did not change after the turn. `all` restores each file of the checkpoint. The list also has the checkpoints of the cron jobs that this chat made, and of their subagents. A restore is refused while a turn, a background subagent, or a cron agent run is active. A restore does not wait for a background command. The preview lists each background command that still runs, and the reply of a restore warns you. A restore never deletes a file that the checkpoint did not store, and it lists such a file under "Not restored:". The Telegram reply to a restore ends with `Undo: /rollback <hash7> all`. Needs `checkpoints.enabled: true`. Owner only. See [Checkpoints](Checkpoints). | A number button for each checkpoint. ❌ Cancel, then ↩️ Restore <n> and ↩️ Restore all <m>. After a restore, ↩️ Undo this restore. | yes, except `go` and `all` |
| `/memory` | `[log [page]\|held\|tidy]`, `delete <id> [confirm]`, `undo <edit id>.<stamp>`, `redo <edit id>.<stamp>`, `save <held id>.<stamp>`, or `drop <held id>.<stamp>` | With no argument, shows the rules, the memory, and the user profile, each with its fill. `/memory log` shows 10 changes a page, newest first, with an Undo for each and `« Back` and `More ›`. `delete` removes an entry by its ID `m-<8 hex>` after a confirmation, and puts it on the block list. `held` shows the held writes and the changes of a memory tidy that wait for you. `tidy` starts a memory tidy run. It asks you with a card before it moves an entry of a note into a memory file, and before it puts new words into `memory.md`. Owner only. It works in read-only mode. In a group with a member, the reply goes to your private chat. | 🗑 for each entry, More ›. Undo on each row of `log`, with « Back and More ›. Cancel, 🗑 Delete. ❌ Drop, ✅ Save. | yes |
| `/notice` | `undo\|redo\|ok\|pick <id>.<stamp> [n]` | Answers a change card. The card buttons send it. `ok` answers the ✓ OK button of an old card. A button of a card older than 30 days answers "This notice is older than 30 days. Use /memory log or /skills log." Owner only. | ↩ Undo, Undo one ›, ↪ Redo | yes |
| `/skills` | `stale`, `keep <name>`, `unkeep <name>`, `restore <name>`, `archived`, `log [page]`, or `undo <copy id>.<stamp>` | Shows the skills that the curator can archive, keeps a skill, restores an archived skill, and shows or undoes the skill copies. `log` shows 10 copies a page, with `« Back` and `More ›`. Owner only. See [Skills](Skills#the-skill-curator). | | yes |
| `/doctor` | | Runs the checks of `tether doctor` in the gateway and shows one line for each check. A second `/doctor` within one minute shows the last result and its age. It is not available in `tether chat`. In a group, the reply goes to your private chat, and the group gets "Sent to your private chat." Owner only. | | yes |
| `/restart` | | Restarts the gateway. It waits for the running turns first. | | yes |

In the Telegram command menu, `/reload-mcp` is `/reload_mcp`, because Telegram does not permit
`-` in a command name. The two names do the same thing. The menu does not show `/start`,
`/reset`, `/resume`, `/unarchive`, `/subgoal`, and `/notice`, but they work.

### Owners and members

In Telegram, the bot has owners and members. A user that only
`telegram.group_allowed_chats` admits is a member. The CLI and the dashboard are always the owner. See
[Telegram](Telegram#owners-and-members).

A member can run `/help`, `/new`, `/reset`, `/stop`, `/steer`, `/now`, `/todo`, `/sessions`,
and `/usage`. Each other command is owner-only, also a new command. A member gets
`⛔ Only the owner can use /<word>.` `<word>` is the name of the command, for example
`reload-mcp`.

- In a shared session, `/new`, `/reset`, `/stop`, and `/now` are owner-only for a member. The
  reply is `⛔ Only the owner can use /<word> in a shared session.`
- `/help` from a member in a shared session adds the line
  `In a shared session, only the owner can use /new, /stop, and /now.` A busy reply to such a
  member has no **⚡ Do this now** button.
- `/usage` from a member shows the `session` form, with no range buttons. A range gets
  `⛔ Only the owner can see the usage of all chats. Send /usage session.`
- The reply to a member does not show the buttons of owner-only commands, for example the
  actions of `/sessions`.
- A skill command is a model turn, and a member can use it.

### Skill commands

Each skill also has a slash command. `/<skill> [request]` runs the skill with the request, for
example `/arxiv transformers 2026`. A built-in command wins over a skill with the same name. So a skill named `memory`, `notice`, or `skills` gets no command. In
the CLI, an unknown name gets `Unknown command /<name>. Send /help to see the commands.` In
Telegram, a slash text that is not a command and not a skill goes to the agent as a normal
message. See [Skills](Skills#run-a-skill-with-a-slash-command).

### /model and /effort

`/model` and `/effort` change only the current session. The change applies from the next
message. `/model` does not change `config.yaml`.

`/model` takes these forms:

| Form | Result |
|---|---|
| `/model` | Shows the provider entries and the model that answers now. |
| `/model <provider>` | Shows the model list of the entry, page 1. |
| `/model <provider> <n>` | Shows page `n` of the list. A page past the end shows the last page. |
| `/model <provider> refresh` | Gets a new list from the provider, then shows page 1. |
| `/model <provider> config` | Uses the model that `config.yaml` sets for the entry. |
| `/model <provider>:<model>` | Uses that model. Each model ID works, also an ID that is not in the list. |
| `/model clear` | Uses the default again. |
| `/model providers` | Shows the same reply as `/model`. The ↩ Providers button sends this form. After a tap, the reply replaces the message of the button. |
| `/model <provider> use <i> <stamp>` | The form that a model button sends. It uses the model at position `i` of the list. The `stamp` identifies the list, so an old button does not select a wrong model. |

> **Caution:** send `/model <provider> config` to use the model of `config.yaml`.
> `/model <provider>` now shows the model list, and it does not change the model.

- The reply names an entry with its provider when the two names are not the same, for
  example `primary (OpenRouter)`.
- The list comes from the provider. It does not show models that cannot chat. Refer to
  [Providers](Providers).
- For OpenRouter, the list has two groups: the 10 models that are most used this week, then
  the 5 best models for agents. It shows only models with tool support.
- The ✓ marks the model that this session uses with the entry: the model of the session, else
  the model in `config.yaml`.
- `/model` keeps a list for 1 hour (`provider.model_cache_ttl_s`). `/model <provider> refresh` and ↻ Refresh get a new list.
- A list call can take up to 10 seconds (`provider.model_list_timeout_s`). The chat waits for the call.
- When the list call fails, the reply shows the cause. Send `/model <provider>:<model>`. When
  the entry has a model in `config.yaml`, tap `Use <model>` to use that model.
- An unknown provider entry gets a reply with the list of provider entries.
- An entry is not usable when it has no API key or no `model`. Its button has the ⚠️ mark.
  On the CLI, its label has `not usable` in the brackets, for example
  `zai (Z.AI Coding Plan, not usable)`. Each `/model <provider>` form for the entry shows the cause, for
  example `⚠️ **zai is not usable**`, and changes nothing.
- When the stored model of the session names an entry that is not usable, `/model` shows a
  ⚠️ line, for example `⚠️ zai has no API key, so calls go to primary.` The calls go to the
  default chain. Tap ↺ Use the default, or send `/model clear`. After you fix the config and
  restart, the stored model works again.
- Another form gets the reply `⚠️ **Unknown form: <args>**` with the line
  `Send /model, /model <provider>, /model <provider>:<model>, or /model clear.`
- The words `clear` and `providers` are always commands. Thus an entry with one of these names
  cannot open its list with `/model <entry>`. Send `/model <entry> 1` for page 1 of its list.
- A `stamp` has 4 characters from `0-9` and `a-f`. When the list changed after the bot sent the
  button, the model does not change. The reply is page 1 of the new list with the line
  `The list changed. Select the model again.`

The first entry of the fallback chain gets a wait time of 60 seconds (`provider.failure_skip_s`) after it fails,
or until the reset time of a used-up plan quota. When no entry can answer because of a limit, the
task waits. See [The wait for a usage limit](#the-wait-for-a-usage-limit). In that wait time, the
replies of `/model` and `/new` change:

- `/model` names the entry that answers now and its model.
- `/new` shows `Model: <model> (fallback)`, with the model of the entry that answers now.
- Both replies add a ⚠️ line with the cause and the entry that answers now. An example is
  `⚠️ The primary model <model> failed less than 1 min ago (HTTP 503). Calls go to <entry> until the primary answers again.`

After the wait time, the replies show the first entry again. See
[How It Works](How-It-Works#fallback-chain).

`/effort <level>` takes one of these levels: `none`, `minimal`, `low`, `medium`, `high`,
`xhigh`, or `max`. The command does these steps:

1. With no argument, it shows the reasoning effort, the provider entry, the model, and the
   source of the value.
2. `default` removes the value of the session. Then the `effort` key of the provider entry
   applies, else the provider default.
3. When the model rejected the level, the reply shows a ⚠️ line, and the provider default
   applies.

The source is "this session", "from config", or "provider default". For the `effort` key, see
[Providers](Providers#reasoning-effort). For the fallback chain, see
[Providers](Providers#the-fallback-chain).

### /restart

`/restart` exists only in the gateway. The gateway waits up to `agent.restart_drain_timeout_s`
for the running turns, and then restarts. With the default config, a turn that the restart
cuts continues after the restart. The chat that sent `/restart` gets "♻ The gateway
restarted. Your session continues." The reply also names each running coding task of
`acp_delegate`: "A coding task of <agent> runs. It stops if it does not end in <drain>." See
[Running as a Service](Running-as-a-Service).

### Commands for one channel or one role

| Command | Where | Effect |
|---|---|---|
| `/start` | Telegram only | Shows a welcome message with 📋 Sessions, 🧠 Model, and 📊 Usage buttons. |
| `/sethome` | Telegram only | Owner only. Makes this chat or topic the home channel for cron results. |
| `/approve` | Telegram and the dashboard | Owner only. Answers only the approvals of the same topic. On the dashboard, it answers the open cards of the dashboard. `[session\|always] [all]`. Approves the oldest waiting command, or all of them with `all`. `all` leaves the human-only requests open, and the reply says "N human-only requests still wait for a tap." `/approve` and `/approve all` also leave each card that needs a tap open: a pin card of a secret, a card of a command with a handle, a script card of a cron job, the card that removes the draft-only limit of a job, and the target card of a cron job. The reply then ends with "1 request still waits for a tap on its card." or "N requests still wait for a tap on their cards." On the dashboard, `all` also leaves each send card with findings open. Answer such a card on the card. On a coding agent request, `always` gives `session`, or `once` when the request has no session answer. |
| `/deny` | Telegram and the dashboard | Owner only. Answers only the approvals of the same topic. `[all]`. Denies the oldest waiting command, or all of them. On the dashboard, it answers the open cards of the dashboard. `all` leaves the human-only cards and the sign-in cards open. A deny closes a card that needs a tap. |
| `/fork from <id>` | Dashboard only | Copies a session of another channel into the dashboard. |
| `--session <id>` | Dashboard only | Acts on the goal of another dashboard or Telegram session, on the key of that session. It works after `/goal pause`, `/goal clear`, `/subgoal remove <n> <hash8>`, `/subgoal clear`, `/goal gate remove <n> <hash8>`, and `/goal gate clear`. The reply names the session, for example `Paused the goal of "<title>".` after the Pause icon. A CLI session stays view only. Resume, set, draft, and wait work only in the chat of the goal. |
| `/mode` | All channels | Owner only. Works while a task runs. Shows the mode of this chat or topic and three buttons. A mode that no command set shows `(default)`. `/mode read-only` and `/mode guarded` set the mode at once. `/mode auto` asks for a confirm tap first. `/mode full` is the old form and sets `auto`. The line of `auto` in the menu says that a check model reads a command that is hard to undo or that changes a skill or the memory. The line also gives the rule for outside content. After such content in the turn, the check model reads each inline script. A shell write to a skill or to the memory then asks you. It also says that a change of the config, the database, the secrets, or a program start, and a request of a group member, still ask. The confirm says that the check can be wrong, and that it sends your messages of this chat to the default model. With `approvals.mode: off`, both say that the topic has no check. In the CLI, it asks a y/N question, or you send `/mode auto confirm`. See [Security](Security#modes-for-a-chat-or-a-topic). |
| `/approvals` | All channels | Owner only. Lists the `always` answers of the approval gate. Each row shows the rule, the date, the code, and the command preview with its workdir. A group shows no preview and no workdir. The text shows the newest 20 rows. `log [all]` shows the last 15 approval decisions of this topic, or of all topics in a private chat or the CLI. A row of the check model of auto mode also shows the reason, cut to 120 characters. In a group, `log` shows no command and no reason, and it names `/approvals log all` for a private chat. `remove <number> <code>` removes one answer. `remove all <list code>` removes all answers in the list. It asks first, unless the last word is `confirm`. A removed answer makes the gate ask again. |
| `/secrets` | All channels | Owner only. Works while a task runs. Lists each bound secret of `exec_secrets`, its state, its commands, and its allowed programs. `set NAME` saves a new value: Telegram sends a card in the private chat, and the CLI reads the value with no echo. `unpin NAME` removes the allowed programs of a name, so the next use asks again. `unpin NAME PATH` removes one allowed program. PATH is the rest of the line, so a path with a space works. In a group, it replies "Send /secrets in a private chat with me." See [Security](Security#bound-secrets). |
| `/jobs` | All channels | Owner only. Works while a task runs. `[<id or name>]`, `pause <id>`, `resume <id>`, `run <id>`, `runs <id>`, or `delete <id> [confirm]`. Lists the cron jobs, or shows one job with buttons. It makes no model call. In `tether chat`, `run` makes the job due, and the gateway runs it. See [Cron](Cron#jobs). |
| `/brief` | All channels | Owner only. Works while a task runs. Shows what needs you: failing and paused jobs, held sends, paused goals, and costly runs. It makes no model call. In a group, it replies "Send /brief in a private chat." See [Cron](Cron#brief). |
| `/restart` | Gateway only | `tether chat` does not have it. |
| `/exit`, `/quit` | CLI only | Ends the chat. |

`/start`, `/sethome`, `/approve`, and `/deny` do not go through the gateway queue. Thus they
work also while a task waits for an approval. On the dashboard, `/approve` and `/deny` work the
same way.

On the dashboard, `/help` shows `/approve` and `/deny`, and not `/sethome`.

### Buttons in the CLI

The CLI shows no buttons. Each reply gives the command to type instead, for example `Send
/resume <id> to undo.` The CLI asks for a confirmation with `[y/N]`.

In the CLI, `/model <provider>` prints the full list with full model IDs, on one page. The last
line gives the command to type:

```text
🧠 primary (OpenRouter) · 15 models
Most used this week (1 to 10), then best for agents (11 to 15). Only models with tool support.
   1) deepseek/deepseek-v4.1-flash-1017
   …
   9) z-ai/glm-5.3  ✓
   …
  15) meta/muse-spark-1.3
Send /model primary:<model> to use a model.
```

## While the agent is busy

The gateway runs one turn at a time for each session. This section tells you what happens when
you send a message while a turn runs. It applies to Telegram.

### Text becomes a steer

A plain text message goes into the running task as guidance.

1. The gateway joins the texts that arrive within 350 ms. It waits a maximum of 1 second (`gateway.debounce_s` and `gateway.debounce_max_s`).
2. The agent gets the text after the current tool step, as "User guidance: …".
3. The bot replies "↪️ Got it. I'll do this after the current step." with a **⚡ Do this now**
   button.
4. When the agent reads the text, the bot edits the reply to "✅ The agent read your note." and
   removes the button.

If the turn ends before the agent reads the steer, the text runs as the next turn. Then the bot
edits the reply to "↪️ The task ended first. Your note runs as a new message." This also applies
to a steer that arrives in the last tool round of a turn.

### Media waits in the queue

A photo, a file, or a voice note waits in the queue. The bot replies "⏳ Queued. I'll answer after
the current task." with a **⚡ Do this now** button. The queued messages run after the task, one
at a time. When the queued message starts, the bot edits its reply to "▶️ The agent works on your
message now."

The bot sends a maximum of one steer reply and one queue reply for each session every 30 seconds.
A new turn can get a busy reply at once. After the bot edits a busy reply, the next message gets a
new reply at once.

### Commands during a task

- A command with "yes" in the Busy column runs at once.
- Another command gets the reply "⏳ **Busy** `/x` cannot run during a task. Wait for the
  answer, or stop the task." with a **⏹ Stop the task** button.
- `/compact`, `/reload-mcp`, and `/model` when it loads the model list count as a task in
  their topic.
- A slash text that is not a command, for example a skill command, waits in the queue like a
  normal message. The bot replies "⏳ Queued. I'll answer after the current task."

During a goal, the session stays busy from one goal turn to the next. A command that does
not work while a task runs gets the line "A goal runs. Send /goal pause first."

### Stop or take over

| Command | Effect |
|---|---|
| `/stop` | Stops the task. Clears the queue and the waiting steer. Stops the background subagents. The status message of a background delegation changes to "⏹ Background delegation stopped". The reply is "⏹ Stopped. The session is safe. Send a message to continue." The steer reply and the queue replies change to "⏹ Not sent. The task stopped." An active goal pauses, also when no task runs. The reply adds "⏸ Goal paused. Use /goal resume to continue." With no task, the reply is only this line. It also ends the [wait for a usage limit](#the-wait-for-a-usage-limit). |
| `/stop keep` | Stops the task. Keeps the queue and the waiting steer. The waiting messages run one at a time. The steer reply changes to "↪️ The task ended first. Your note runs as a new message." An active goal pauses, also when no task runs. The reply adds "⏸ Goal paused. Use /goal resume to continue." With no task, the reply is only this line. It also ends the wait for a usage limit. |
| `/now` | Stops the task. The waiting steer runs first, and then the queue. The reply is "⚡ Taking over. The current answer stopped." The steer reply changes to "↪️ The task ended first. Your note runs as a new message." An active goal stays active. A goal judge call that runs stops. |
| `/steer <text>` | Adds the text to the running task, like a plain text. With no task, the text runs as a normal message. |

`/now` does nothing when no message of yours waits. Then the task continues, and the reply is
"✅ Nothing waits. The agent already has your message." A message that the gateway made, for
example a background result, does not count as waiting. A skill command in the queue counts as
waiting.

The **⚡ Do this now** button sends `/now` for the turn of the reply. The bot edits the message of
the button with the result. A button from an older turn stops nothing. After such a tap, the bot
still edits the message when the queued message starts. The button goes away when the steer or
the queued message is over, and when the gateway restarts.

When the agent did not start yet, `/steer <text>` replies "⏩ Note saved". The text then
waits in the queue.

### The wait for a usage limit

A turn of yours can stop because a usage limit is active and no provider entry can answer. Then
the task waits, and it continues by itself. `agent.limit_wait_max_s` sets the longest wait. With
`0`, no wait starts. The chat shows the partial answer, and then one card:

```text
⏸ Paused: the quota of `opencode-go` is used up
I continue this task at Sat 26 Dec 18:41 WIB.
```

- The card has **❌ Cancel** alone on the first row, and **▶ Try now** on the second row. The CLI
  and a channel with no buttons show `/wait cancel stops the wait. /wait now tries again.`
- With no known reset time, the card says
  `The reset time is not known. I try again at <time>, and then at longer intervals until <end>.`
- When the provider is busy, the first line of the card is
  ``⏸ **Paused: `<entry>` refuses more calls now**``.
- Some limits end when you change the model. Then the card adds
  `Switch to an OpenCode Go model with /model to continue now.`
- The continuation starts with `▶ The quota is available again. I continue the task.` It is a new
  turn on the stored history.
- A try that gets the limit again is silent. A new card comes only when the provider names a later
  reset time, or after **▶ Try now**.

Some limits get no wait, and the chat gets one of these texts:

| Case | First line of the text |
| --- | --- |
| The reset time is too far away | ``⚠️ **The quota of `<entry>` is used up**`` |
| The tries with no known reset time ran for 24 hours | ``⚠️ **The quota of `<entry>` is still used up**`` |
| The account has no credit | ``⚠️ **The account of `<entry>` has no credit**`` |

Only the owner can use `/wait`. It also works while a task runs.

| Form | Effect |
| --- | --- |
| `/wait` | Shows the card of the wait, or `Nothing waits for a limit.` During a continuation, it shows `▶ I try now.` |
| `/wait cancel` | Ends the wait, and stops a continuation that runs. The reply is `⏹ **The wait is cancelled**` with the line `The finished steps stay in the chat. Send a message to continue.` |
| `/wait now` | Tries at once. The reply is `▶ I try now.` |
| `/wait ok` | Starts again a wait that stopped and asked you. It continues at the planned time, or at once when that time passed. |

The buttons of a card send these commands with a reference `<id>.<stamp>` of the wait. A button of
an old card gets `This wait ended.` When a goal has the wait, `/wait` shows the goal notice.
Then `/wait cancel` pauses the goal, and `/wait now` does the same as `/goal unwait`.

You can send a message during the wait. The agent tries it at once. When the model works again,
you get the answer, and the wait ends. When the limit is still active, the reply is
`⏸ Still paused. I read your message at <time>.` The continuation reads the message.

In some cases, the task does not continue by itself. The card then has one button:

| Case | First line of the card | Button |
| --- | --- | --- |
| The task continued 3 times with no message from you | ``⏸ **The quota of `<entry>` is used up again**`` | `▶ Continue at <time>` |
| The planned time passed more than 24 hours ago, because the gateway did not run | `⏸ **A paused task waits for you**` | `▶ Continue` |
| Another person wrote in a shared group or topic during the wait | ``⏸ **The quota of `<entry>` is available again**`` | `▶ Continue` |
| The gateway restarted during each of 3 continuations | `⏸ **A paused task stopped 3 times**` | `▶ Continue` |

These events end a wait:

- `/wait cancel`, `/stop`, `/stop keep`, `/new`, or `/reset`. With no running task, `/stop` gives
  the reply of `/wait cancel`.
- `/resume`, `/fork`, or `/archive`, because the chat then has another session. The wait ends with
  no message at its planned time. A wait that stopped and asked you ends after 30 days. In
  `tether chat`, each wait ends at once.
- The person who started the task is not an owner now. The chat gets
  `The wait ended, because the owner of this chat changed.`

A turn of a group member never waits. The member gets
`The model is not available now. Ask the owner.`

### In the CLI

`tether chat` runs one turn at a time and reads input only between turns. It has no queue and
no steer.

- Ctrl-C during a turn stops the turn. The CLI prints "⚡ Stopped. You can continue this
  session."
- Ctrl-C at the prompt, Ctrl-D, `/exit`, or `/quit` ends the chat.
- SIGTERM ends the chat. SIGHUP also ends it, for example when the terminal closes. Under
  `nohup`, SIGHUP is ignored, and the chat continues.
- Ctrl-C during a goal turn also pauses the goal. The CLI prints "⏸ Goal paused — turn was
  interrupted. Use /goal resume to continue, or /goal clear to stop."
- A goal runs its turns one after the other, with no input between them.
- The end of the chat, for example with `/exit`, pauses an active goal. The CLI prints "⏸ Goal
  paused. Use /goal resume to continue."
- All `tether chat` processes of one OS user share one active session. The start and the end
  of a second `tether chat` also pause the goal of the first chat. Run one `tether chat` at a
  time for a goal, or send `/goal resume` in the first chat.
- `/stop` and `/stop keep` reply "💤 No task to stop". When a goal waits at the prompt, they
  pause the goal and reply "⏸ Goal paused. Use /goal resume to continue." instead. When the chat
  waits for a usage limit, they end the wait and reply "⏹ **The wait is cancelled**".
- The [wait for a usage limit](#the-wait-for-a-usage-limit) is in memory, and it lasts only while
  the chat is open. The card ends with
  "Keep this chat open. /wait cancel stops the wait. /wait now tries again."
- Ctrl-C during a continuation stops the turn and ends the wait.
- At the end of the chat during a wait, the CLI prints "The wait ended because the chat closed.
  The finished steps stay in the session."
- `/new`, `/resume`, and `/stop` end the wait. When the planned time passed more than 24 hours
  ago, the chat asks first. Send `/wait now` to continue.
- `/now` replies "✅ Nothing waits. The agent already has your message."
- `/steer <text>` runs the text as a normal message.

## See also

- [Telegram](Telegram): the bot setup and the chat display.
- [Cron](Cron): scheduled jobs.
- [Running as a Service](Running-as-a-Service): `/restart`, update, and backup.
