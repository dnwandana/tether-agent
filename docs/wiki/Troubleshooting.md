# Troubleshooting

Start with `tether doctor`. It checks the setup and gives a next action for each problem. If
the doctor does not find the cause, look at the problem list and the logs on this page.

## What `tether doctor` checks

```sh
tether doctor
```

Each line shows one of three marks:

| Mark | Meaning |
|---|---|
| ✓ | The check passed. |
| ⚠ | A warning. Tether Agent works, but a feature is lost or a change is recommended. |
| ✗ | A failure. Tether Agent cannot work correctly until you fix it. The command exits with code 1. |

The `/doctor` command in the chat runs the same checks. It shows ✅, ⚠️, and ❌ in place of ✓,
⚠, and ✗. The examples on this page show the marks of `tether doctor`.

The doctor runs the checks in this order:

1. **config**: `config.yaml` loads with the values of `.env`. The check fails for each of these
   problems:
   - `providers.primary` is missing, or it is not usable, for example with no API key.
   - A preset is not known, or it is removed.
   - An enum key has an unknown value, for example `format` or `effort`.
   - The `agent.fallback` list is not valid.
   - A number is below its minimum or above its maximum, or a pair is out of order.

   A second **config** line gives a warning for each provider entry with the removed key
   `flat_rate`.
2. **.env**: the file has mode 0600, and each line is correct. A missing file is not a
   problem. A file that other users can read is a failure.
3. **provider** (one line for each provider entry): a test call with a limit of one output
   token. The order is `primary`, then the fallback chain, then the other entries by name. The
   line names the preset, for example `provider primary (openrouter)`. An entry with no API
   key or no model fails with no test call.
4. **telegram**: the bot token works. A warning tells you when the BotFather privacy mode
   blocks group messages that your config needs.
5. **state.db**: the database opens, and the migrations are current.
6. **last answer**: the provider entry and the model of the newest answer. A warning tells
   you that an entry other than the first entry of the turn gave that answer.
7. **exec_secrets**: one warning line for each bound name with a problem, for example
   `exec_secrets PYPI_TOKEN`:
   - `PYPI_TOKEN is bound but has no value in .env`. Send `/secrets set PYPI_TOKEN` in a
     private chat with the bot, or add the value to `.env`.
   - `PYPI_TOKEN is marked for a check: a command got an auth failure at <time>`. Save a new
     value with `/secrets set PYPI_TOKEN`.

   When each bound name has a value and no mark, one line shows the count, for example
   `2 bound secrets; each has a value in .env`. With no bound name, the doctor shows no line.
8. **outbound guard**: a warning when `outbound.guard` is on, Telegram or an MCP server can send,
   and Tether Agent has no private chat with the owner: `outbound.guard is on, but Tether Agent has no private chat with the owner. A held send then blocks.`
   Only a numeric entry of `telegram.allowed_users` or an approved paired user counts as an
   owner chat. A `*` entry and `telegram.allow_all_users` do not count. Add your numeric user ID
   to `telegram.allowed_users`, or approve your pairing code.
9. **data folder**: the mode of the data folder `~/.tether`. A warning tells you when other
   users can read it. Run `chmod 700` on the folder. On a file system with no Unix modes, the
   warning tells you to move the data folder to a Linux file system and to set `TETHER_HOME`.
10. **memory**: the entries of `rules.md`, `memory.md`, and `user_profile.md` that the memory threat scan
    blocks. A warning lists each blocked entry. Ask the agent to remove each entry with the
    memory tool.
11. **skills**: the doctor scans each local skill with the skill guard, also when `skills.guard`
    is `false`. A warning lists each skill with dangerous content and no owner override, with the
    first rule that matched:
    `<n> skills have content that the guard rates dangerous, with no owner override: <name> (<rule>), ….`
    A skill that the guard cannot scan, for example a skill over the size limit, is in the list
    with the rule `cannot scan: <reason>`. Read the files, or remove the skill. The loader does
    not scan a local skill. When `skills.guard` is `true`, the gateway scans the local skills at
    most one time in 5 minutes. It sends you one message that lists the new results.
    `tether restore` prints the list too. With no gateway, run the doctor after an edit of a
    skill by hand.
12. **host programs**: Chrome, `python3`, `pdftotext`, `git`, `ffmpeg`, and the programs of the
    text to speech and speech to text commands. A missing program is a warning, and the line
    names the feature that is lost. A missing `ffmpeg` is OK when no feature needs it, for
    example when Telegram voice is off.
13. **systemd unit**: a warning when the unit file is from an older release, or when it has no
    rollback guard or an old one. The doctor shows this line only when a unit file exists.
14. **mcp** (one line for each server): the server starts and lists its tools.
    The line also lists each tool that is read-class only from the hint of the server. This is
    information, not a warning. To change the class of a tool, set `tools.class`. See
    [Tools](Tools#tool-classes).
15. **acp** (only when `acp.enabled` is `true`): the doctor starts each enabled coding agent
    and stops it again. These lines show for each agent, for example `acp claude-code command`:
    - **command**: the adapter program exists.
    - **path**: a warning when the program comes from the `PATH` of your shell. The service does
      not have that `PATH`, so set an absolute command.
    - **node**: for a Node script, the Node version. A version before 22 is a failure.
    - **handshake**: the adapter starts and gives its protocol version and agent version. A
      warning tells you when the version is not `version_pin`.
    - **session**: a test session starts. `not logged in` is a failure.

    The lines of an agent stop at the first failure. The **acp allowlist** line gives a warning
    when `acp.workdir_allowlist` is empty. The **acp agents** line gives a warning when no agent
    is enabled.
16. **disk**: a warning when less than 2 GB (2,000,000,000 bytes) is free
    (`doctor.min_free_bytes`). The gateway also sends a message then. See
    [The disk is almost full](#the-disk-is-almost-full).
17. **release**: a warning when a newer release exists or when the check cannot go online.

The doctor also shows these lines:

- **telegram updates**: the count of the updates that wait at Telegram. A warning shows only
  when 2 readings, 5 seconds apart, are both above 0 and the gateway ran in the last 2
  minutes. Then the gateway does not take the updates. Look at the gateway log.
- **snapshots**: the count of the automatic copies of `state.db`, the age of the newest
  copy, and the size. A warning tells you that the newest copy is more than 14 days old
  while a gateway uses this data dir. See
  [Automatic snapshots](Running-as-a-Service#automatic-snapshots). A failed weekly copy waits
  24 hours before the next try. The gateway writes a copy as `<name>.part` and then renames
  it. After a crash, only a `.part` file stays, and the doctor does not count it.
- **cron <job>**: a warning for each paused job and for each enabled job whose last runs
  failed. The line has the last error, cut at 80 characters. The doctor masks the secrets in
  the error and in the name of the job before the cut. Send `/jobs` to see the job. A job that
  paused for a changed script shows "Paused: its script changed after you approved it." A job of
  a user who is no longer an owner shows "Paused: the user who made it is no longer an owner."
  Send `/jobs` to resume or delete the job.
- **cron owner check**: a warning for the enabled jobs that a group made with no stored user.
  Before each run, the scheduler checks that the user who made a job is still an owner. Such a
  job has no user, so it gets no check. The line is
  `<n> jobs from a group have no owner check: <names>.` The next step is
  `Delete the job with /jobs, then make it again from a private chat.`
- **last stop**: `⚠ last stop: the last run did not stop cleanly (<time>)`. The gateway stopped with
  no clean stop, for example after a crash or a kill, in the last 7 days. Look at the log
  of that time. The first start after a run of an older binary does not give this warning.
- **checkpoints**: off, or on with the size of the store. With checkpoints on and no
  usable `git`, the line is `⚠ checkpoints: on, but git 2.32 or later is not installed`.
  Install git 2.32 or later, or set `checkpoints.enabled: false`. See
  [Checkpoints](Checkpoints).

When the config does not load, the doctor skips the provider, telegram, exec_secrets, outbound
guard, mcp, and acp checks.

The doctor does not need the gateway lock, so you can run it while the gateway runs. It masks
the secrets in its output, also in the name and the last error of a cron job.

## Repeated failures

`tether doctor --issues` lists the failures that repeat in the last 7 days. `--days N`
sets the range, at most 90. The command runs no doctor check, and it works while the
gateway runs.

```sh
tether doctor --issues --days 30
```

Each line has the count, the tool or the case, and the failure text with no path and no
value. A failure with no row before the range shows `new`. The last column is the session of
the newest case. A tool name longer than 13 characters is cut with `…`. The command counts
these cases:

- a tool error;
- the same tool error 3 or more times in one turn;
- a turn that stopped at the round limit;
- a turn that cost more than $5, with its subagents.

For a tool that reads outside content, for example an MCP tool or `web_fetch`, the failure
text is the error text. It does not include the tag and the notice that mark outside content.

```
Failures since 2026-12-10 (the first row with an error flag), last 30 days:

  12×  terminal       exit code <n>: go test <path>                new  019ad3c1f2a0b7c4e15
   4×  patch          old_string not found in <path>                    019ad3c1f2a0b7c4e15
   3×  turn stopped   max tool rounds reached                           019ad2aa01b2c3d4e56
   2×  turn over $5   session "Deploy plan", $7.40 with subagents       019ad3c1f2a0b7c4e15
   2×  mcp_github_c…  MCP error -<n>: invalid params               new  019ad40011aa22bb337
   1×  repeat loop    cronjob failed 3 or more times in one turn        019ad2aa01b2c3d4e56

The last column is the session of the newest case.
Run tether sessions trace <id> for one turn.
```

Run `tether sessions trace <id>` with the session of a line to see one turn. Before the first start of the gateway of
this release, the command prints "No data yet. The error flag of tool calls starts with
schema 16. Start the gateway of this release once."

## Problems and fixes

### `config: providers.primary is missing`

**Cause:** `config.yaml` does not exist, or it has no `providers.primary` entry.
`tether chat` and `tether gateway` need a primary provider.

**Fix:** run `tether setup`.

### `.env has mode 0644; run chmod 600 ~/.tether/.env`

**Cause:** the group or other users have a permission on `.env`. The file holds your secrets,
so Tether Agent refuses to read it.

**Fix:** set the mode:

```sh
chmod 600 ~/.tether/.env
```

### `setup: another process gets the updates of this bot`

**Cause:** the gateway runs and reads the messages of the bot. Telegram lets only one program
read the messages of a bot, so it answers the wizard with error 409. The Telegram step of
`tether setup` then stops.

**Fix:**

1. Stop the gateway: `systemctl --user stop tether`.
2. Run `tether setup` again.
3. Start the gateway: `systemctl --user start tether`.

### A new Telegram user gets no answer

**Cause:** the setup wizard adds your user id to `telegram.allowed_users`. When an allow list
exists, the default action for an unknown user in a private chat is `ignore`, not `pair`.

**Fix:** use one of these methods:

- Add the user id to `telegram.allowed_users` in `config.yaml`, then restart the gateway.
- Set `telegram.unauthorized_dm_behavior: pair` and restart the gateway. An unknown user then
  gets a pairing code. Approve the code with `tether pairing approve <code>`.

Refer to [Telegram](Telegram#pairing).

### The bot does not answer one kind of Telegram message

**Cause:** the message has only content that the bot does not read, for example a video
note, a contact, a dice, or a poll. The bot drops such a message. The log then has the line
`telegram: message not accepted` with `reason=no_content` and `fields=`:

```json
{"time":"2026-11-10T09:15:02.118+07:00","level":"INFO","msg":"telegram: message not accepted","chat":"-1001234567890","reason":"no_content","fields":"video_note"}
```

`fields` names the fields of the message that the bot does not read. The line has field
names only. It has no content of the message. The line is at the info level for an allowed
sender. For each other sender, it is at the debug level.

**Fix:** send the content in a type that the bot reads. Refer to
[Telegram](Telegram#media-that-you-send).

### The log shows `telegram: update cannot be read, skip it`

**Cause:** Telegram sent one update that the bot cannot read. The bot did not read that
update, and it went on with the next update. The field `update` of the line is the id of the
update. The line has no content of the update. Before this line, the log has the line
`telegram: cannot read the update batch, read one update at a time`.

**Fix:** the sender must send the message again, because the bot did not get it. If the
line shows again for the same type of message, report the problem. Refer to
[Report a problem](#report-a-problem).

### A command shows old data, or `state.db` does not exist

**Cause:** the command uses a different data dir. This happens when `TETHER_HOME` is set in
one terminal and not in another, or when the gateway runs with `--data-dir`.

**Fix:** use the same data dir for every command. The systemd unit shows the data dir of the
gateway in its `ExecStart=` line.

### The doctor warns that the systemd unit is old

**Cause:** the unit file is from an older release. It has one of these problems:

- The unit is from a release before v0.7.0. It does not have the current stop and restart
  settings.
- The unit has no rollback guard: the `ExecStartPre` guard lines and `StartLimitBurst`. Then
  a release that cannot start restarts forever, and no automatic rollback occurs.
- The unit has an old rollback guard. In a system unit, the old guard writes in the data
  folder as root. The current unit has three `tether-guard` `ExecStartPre` lines. Only the
  second line runs as root in a system unit.
- The unit has no `OOMPolicy=continue`. When the server has no free memory and the kernel stops
  one command, systemd stops the whole gateway.
- The unit has a `StartLimitBurst` under 10. Some restarts before a bad update then use the
  starts that the rollback guard needs.

The doctor line names each problem, for example
`The unit has no KillMode=mixed, so systemd stops the running tool commands at the start of the drain.`
or
`The unit has no rollback guard (ExecStartPre and StartLimitBurst), so a release that cannot start restarts forever.`
or
`The unit has an old rollback guard. In a system unit, the old guard writes in the data folder as root.`
or
`The unit has no OOMPolicy=continue, so systemd stops the gateway when the kernel stops one command for memory.`
or
`The unit has StartLimitBurst=5, so some restarts before a bad update can stop the automatic rollback.`

To fix each problem, write the unit again with `tether setup`.

**Fix:**

1. Run `tether setup`.
2. Answer yes at `Write the systemd unit?`.
3. Run `systemctl --user daemon-reload`.
4. Run `systemctl --user restart tether`.

For a system unit, use `sudo tether setup --system`, `sudo systemctl daemon-reload`, and
`sudo systemctl restart tether`.

### The browser tools fail with `no Chrome or Chromium found`

**Cause:** Tether Agent cannot find Chrome or Chromium.

**Fix:** install it. For example:

- Ubuntu: `sudo apt install chromium-browser`
- Debian: `sudo apt install chromium`
- macOS: `brew install --cask google-chrome`

If Chrome is in an unusual place, set `browser.chrome_path` in `config.yaml` or the
`CHROME_PATH` environment variable.

### Voice messages are not transcribed

**Cause:** speech to text is not set up, or its program is missing. The agent then gets the
note `[voice message received, but transcription is not set up]`.

**Fix:**

1. Set `media.stt` in `config.yaml`. Refer to [Tools](Tools).
2. Install the program of the command, for example `whisper-cli`, and its model file.
3. Install `ffmpeg`. Tether Agent uses it to convert the audio before the transcription.
4. Run `tether doctor` to check the programs.

### `web_search` fails with `DuckDuckGo blocked the search`

**Cause:** DuckDuckGo sometimes answers with a captcha page instead of results. This happens
more often from a server address.

**Fix:** the agent can search with the browser tools instead, and the error tells it so.
Install Chrome or Chromium so that the browser tools are available.

### A new skill does not show

**Cause:** Tether Agent reads the skills when a session starts.

**Fix:** send `/new` to start a new session.

### `⚠️ Automatic compaction stopped`

**Cause:** the system prompt, the tool schemas, and the protected messages are over the
compaction trigger: `context.compact_threshold` of the context window, or
`context.compact_at_tokens`. Compaction cannot make them smaller. When the cap
`context.compact_at_tokens` was the lower trigger, automatic compaction runs again at
`context.compact_threshold` of the context window.
In that case the warning is ``⚠️ Compaction at `context.compact_at_tokens` stopped.``, and
you do not need to send `/new`.

**Fix:** send `/new`. If it comes again in a new session, use fewer toolsets, or set a larger
`context.compact_at_tokens`, or check the context window of the model
(`providers.<name>.context_window`, see [Providers](Providers)).

### `Context compaction failed`

After 3 failures in a row (`context.compact_max_failures`), and again after 6, 9, and so on, you
see this message:

`⚠️ Context compaction failed 3 times in a row. Cause: <cause>. The chat keeps all its messages. The next automatic try is in 15 minutes or later. Send /compact to try now.`

**Cause:** the summary call failed, or the agent refused the summary. A refused summary never
replaces messages. The message names the cause:

| Cause | What to do |
|---|---|
| `the summary reached the output limit` | The model used all its output tokens. Set a larger `context.summary_max_tokens` or `context.summary_target_ratio`, or use another model. |
| `the provider blocked the summary` | The content filter of the provider stopped the answer. Use another model. |
| `the model sent an empty summary` | Send `/compact`. If the cause comes again, use another model. |
| `the summary has no headings` | The model did not write the summary in parts with headings. Use another model. |
| `the summary call took too long` | Set a larger `context.summary_timeout_s`, or use a faster model. |
| `the summary could not be saved` | The agent could not write `state.db`. Check the free disk space. |
| `HTTP <status>`, `no connection`, or `error` | The call to the provider failed. The log has the full error. |

After a failure, the next automatic try waits 1 minute, then 5 minutes, and then 15 minutes after
each later failure. When the context is over 85% of the context window, the wait is at most 1
minute.

**Fix:**

1. Send `/compact`. It ignores the wait. If it fails, the reply shows the cause.
2. If it fails again, select another model with `/model`, and send `/compact` again.
3. If no model can write the summary, send `/new`. The old chat stays in `/sessions`.

When the context window is full, the provider refuses each call of the chat. Select a model with
a larger context window with `/model`, and then send `/compact`. Or send `/new`.

### `The disk is almost full`

The gateway sends this message to your private chat:

```text
⚠️ **The disk is almost full**
1.8 GB of 33.0 GB is free.

The largest folders and files:
• `~/projects`: 2.5 GB
• `~/tools`: 2.1 GB

With a full disk, I cannot save the chat. Ask me to free some space.
```

**Cause:** the free space of the data folder is under `doctor.min_free_bytes` (default
2,000,000,000 bytes). With a full disk, SQLite cannot write `state.db`.

**Fix:** ask the agent to free some space, or delete files that you do not need. The message
comes again after 7 days while the disk stays low. When the free space was 1 GiB or more above
the limit, the next low disk gives a message at once. To get the message at a different amount of
free space, set `doctor.min_free_bytes` in `config.yaml` and restart the gateway.

The list has at most 5 folders and files, and each one is over 100 MB. It covers your home folder
and the data folder. It counts only the files on the file system of the data folder. In these cases
the list is not full, or the message has no list:

- The scan stopped after 20 seconds. A list then has a line which says that a size can be too low
  and that a folder can be missing.
- No folder or file is over 100 MB.
- The gateway runs on macOS. It does not scan the folders there.

### The agent does not use a new memory entry

**Cause:** the system prompt of a session does not change after it is made. This keeps the
provider prompt cache valid. A change to `rules.md`, `memory.md`, or `user_profile.md` shows in the
prompt only after the prompt is made again. A memory note never loads into the prompt. The
`## MEMORY TOPICS` section shows a new note from the next session. An entry whose `until` date
is past does not load. A restart of the process also makes the prompt again. When memory and
skills did not change, the new prompt has the same bytes, so the provider prompt cache stays valid.

**Fix:** send `/new`, or wait for the next compaction of the session. In the current
session, ask the agent to search its memory. The `search` action of the `memory` tool
finds a new entry at once.

### A memory write is held

**Cause:** the turn read outside content before the write: a web page, a browser page, an MCP
tool, or the result of a background subagent. The write waits for you, so text from outside
cannot reach the system prompt without you.
A move of a memory tidy from a note into a memory file also waits for you, with or without
outside content. The card shows the full entry of the note. An entry that a tidy adds to
`memory.md`, and a change there with a new word, also wait for you.

**Fix:** tap ✅ Save on the card, or send `/memory held` and save the write there. Tap ❌ Drop
when you do not want the text. After 24 hours with no answer, the text goes to the note
`held-memory`. The dashboard Memory page shows that note.
A held write of a memory tidy is different. After 24 hours with no answer, Tether Agent drops
it, and the notes and the file do not change.

### A cron job shows `BLOCKED` for `python3 - <<EOF`

**Cause:** `approvals.cron_mode` is `deny` (the default), and the agent used inline code. Each
spelling of inline code is a dangerous command, for example `python3 -c`, `node --eval`, and
`python3 - <<EOF`. A shell read of `~/.tether/.env` is blocked for the same reason.

**Fix:** change the prompt of the job. Tell the agent to write the code to a file in one call and
to run the file in the next call. For `.env`, tell it to use `read_file`. You can also set
`approvals.cron_mode: approve` in `config.yaml`. Each dangerous command of each cron job then runs
with no question. A hardline command, a human-only action, and a command that the gate cannot read
stay blocked.

### A skill is gone

**Cause:** the skill curator moved it to `skills/.archive/`, because no chat turn, skill
command, or cron run read it for 30 days (`skills.curator.archive_after_days`).

**Fix:** send `/skills archived` to see the archived skills. Send `/skills restore <name>`, or
run `tether skills restore <name>`. Send `/skills keep <name>` so the curator never archives it.

### `acp: <agent> is not logged in`

The full text is
`acp: <agent> is not logged in. Run "claude" on the host once and sign in, then send the task again.`

**Cause:** the coding agent has no login for the user that runs Tether Agent. The adapter
gets no API key from Tether Agent, so it uses the login of the host user.

**Fix:**

1. Run `claude` once on the host, as the user that runs Tether Agent.
2. Sign in.
3. Send the task again.

The stored ACP session stays, so the next call continues it.

### `acp: cannot start <agent>`

The full text is `acp: cannot start <agent>: <cause>. Run tether doctor.`

**Cause:** the adapter program is not installed, the command is wrong, or the adapter stops
before the handshake.

**Fix:**

1. Install the adapter, for example `@agentclientprotocol/claude-agent-acp` for
   `claude-code` or `codex-acp` for `codex`. Or set `acp.agents.<agent>.command`.
2. Run `tether doctor`. The **acp** lines show the step that fails.

## Provider problems

Refer to [Providers](Providers) for the presets, the wire formats, the fallback chain, and the
reasoning effort.

### `setup: the test call to provider <name> failed two times`

**Cause:** the wizard sends a test call for each provider entry. It asks the questions one
more time after a failure. A second failure stops the setup. The error gives the cause of the
last failure.

**Fix:** find the cause in the sections below. Then run `tether setup` again. The wizard saves
an entry only after a good test call, so the old values of the entry stay.

### The doctor passes, but the service has no key

**Cause:** the key is in a variable of your shell, not in `.env`. The doctor in your shell
finds the key. The systemd service does not get the variables of your shell.

**Fix:** put the key in `~/.tether/.env`, for example `OPENROUTER_API_KEY=...`. Then restart
the service.

### The test call fails with HTTP 401 or HTTP 403

**Cause:** the API key is wrong, or the key has no access to the model. The doctor line shows
`the test call to provider <name> failed: provider <name>: provider failed before the first byte: HTTP 401: <body>`.

**Fix:**

1. Get a new key from your provider.
2. Run `tether setup` and type the key at the key question of the entry.
3. Run `tether doctor`.

> **Caution:** a variable in the process environment wins over the same variable in `.env`.
> If a shell variable holds an old key, `unset` it or correct it.

An HTTP 401, 402, 403, 408, 429, or 5xx starts the fallback chain. A 408, a 429, or a 5xx
usually gets 2 retries on the same entry first. A billing error, a used-up quota, and a
`Retry-After` from 10 to 60 seconds go to the next entry with no retry. See
[Retries of one entry](Providers#retries-of-one-entry). Thus the chat can still answer through
a fallback provider while the key of the primary provider is bad. With no working entry, a
used-up quota makes the work wait. An account with no credit does not wait.

### `config: providers.<name> needs an API key`

The full text is
`config: providers.<name> needs an API key. Set <KEY_ENV> in ~/.tether/.env, or set providers.<name>.api_key`.

**Cause:** the entry uses a preset, but the key variable of the preset has no value.

**Fix:** add the key to `~/.tether/.env`, for example `OPENROUTER_API_KEY=...`. Or run
`tether setup` again.

The result depends on the entry:

- For `primary`, the config does not load. `tether chat` and `tether gateway` do not start.
- For another entry, the config loads. The gateway log has the warning
  `provider entry is not usable`. The doctor line of the entry is a failure. The fallback
  chain skips the entry and goes to the next entry. `/model` marks the entry with ⚠️, and
  `/model <name>` shows the same cause.

A second form is
`needs an API key, because its base_url is not the URL of the preset`. The entry sets a
`base_url` that is not the URL of its preset. A preset never sends its key to another host.
Set `providers.<name>.api_key`, or remove `base_url`.

### `config: providers.<name>.model is empty`

**Cause:** the entry has no `model`. A preset does not give a model.

**Fix:** set `providers.<name>.model` in `config.yaml`, or run `tether setup`.

The result depends on the entry:

- For `primary`, the config does not load. `tether chat` and `tether gateway` do not start.
- For another entry, the config loads, but the entry is not usable. The log has the warning
  `provider entry is not usable`. The doctor line of the entry is a failure. The fallback chain
  skips the entry and goes to the next entry. `/model` marks the entry with ⚠️, and
  `/model <name>` shows the same cause.

### `config: providers.<name>.preset "<id>" is not known`

**Cause:** the preset id has a spelling error, or it is not in the preset table. The error
lists the known ids.

**Fix:** use an id from the list. Refer to [Providers](Providers#presets) for the table.

### `config: providers.<name>.preset "ollama" is removed`

The full text is
`config: providers.<name>.preset "ollama" is removed. For a local server, remove the preset line and set format: openai and base_url: http://localhost:11434/v1. For Ollama Cloud, use preset: ollama-cloud`.

**Cause:** the entry uses the preset `ollama`, which is not in the preset table any more. The
config does not load.

**Fix:** change the entry in `config.yaml`:

- For a local Ollama server, remove the `preset` line. Set `format: openai` and
  `base_url: http://localhost:11434/v1`.
- For Ollama Cloud, set `preset: ollama-cloud`.

Refer to [Local models](Providers#local-models) for a local server.

### `config: providers.<name>.format cannot be set on preset <id>`

The full text is
`config: providers.<name>.format cannot be set on preset <id>, because the preset picks the format of each model. Remove the format line, or also set base_url to the full API URL`.

**Cause:** the entry uses the preset `opencode-zen` or `opencode-go` on the preset URL, and it
has a `format` line other than `openai`. These presets pick the wire format of each model, so
a `format` line has no effect. The config does not load.

**Fix:** do one of these steps in `config.yaml`:

- Remove the `format` line. The preset then picks the format of each model.
- Keep the `format` line, and set `base_url` to the full API URL of that format. Refer to
  [Notes for some providers](Providers#notes-for-some-providers) for the URLs.

### `config: ${NAME} is not set (key providers.<name>.api_key)`

**Cause:** `config.yaml` refers to a variable that is not in `.env` or in the environment.

**Fix:** add `NAME=value` to `~/.tether/.env`.

### The test call fails with HTTP 404 or HTTP 400

**Cause:** the wire format, the base URL, or the model is wrong. Each wire format adds its own
path to the base URL:

| Wire format | Request URL |
|---|---|
| `openai` | `<base_url>/chat/completions` |
| `responses` | `<base_url>/responses` |
| `anthropic` | `<base_url>/v1/messages`, or `<base_url>/messages` when the base URL ends with `/v1` |

**Fix:**

1. Read the API docs of your provider. Find the wire format and the base URL.
2. Use a preset if one exists for your provider. A preset sets the wire format and the base
   URL for you.
3. For a custom entry, correct `format`, `base_url`, and `model` in `config.yaml`.
4. For OpenCode, the model ID has no vendor part. Use `deepseek-v4.1-flash`, not
   `deepseek/deepseek-v4.1-flash-1017`.
5. Run `tether doctor`.

An HTTP 404 or a usual HTTP 400 does not start the fallback chain. The same request fails on
each provider, so the error goes to the chat at once. An HTTP 400 about a credit balance or a
quota is different: it starts the fallback chain. For an account with no credit, see
[Paused: the quota is used up](#the-chat-shows-paused-the-quota-is-used-up).

### The wizard or `/model` shows no model list

The wizard shows `The model list is not available: <cause>.` `/model <provider>` shows
`⚠️ No model list from <provider>` and the cause.

**Cause:** the list call to the provider failed. The cause line tells you why:

- `HTTP 401` or `HTTP 403`: the key is wrong or missing. For OpenCode Go, the key must come
  from a workspace with an active Go plan.
- `HTTP 404`: the provider has no model list, or the base URL is wrong.
- `HTTP 5xx`, for example `HTTP 503`: the server of the provider failed.
- `no connection`: the host cannot be reached, for example because of a wrong base URL or a
  network error.
- `no chat models`: the list has only models that cannot chat.
- `error`: the provider did not answer in 10 seconds (`provider.model_list_timeout_s`), or the response is not a model list.

**Fix:**

1. In the wizard, type the model ID. The wizard accepts each ID, except an OpenCode ID with
   `/`. The test call checks the ID.
2. In a chat, send `/model <provider>:<model>`.
3. When the entry has a model in `config.yaml`, use that model. In Telegram, tap
   `Use <model>`. In the CLI, send `/model <provider> config`.
4. Send `/model <provider>` again later. A failed list call is not kept, so each try calls the
   provider again.

For an HTTP 401 or an HTTP 404, also read the test call sections above.

### `config: providers.<name>.format is "<value>", which is not a known value`

**Cause:** the wire format is not `openai`, `anthropic`, or `responses`.

**Fix:** correct `providers.<name>.format`. An entry with a preset needs no `format`. On the
presets `opencode-zen` and `opencode-go`, a `format` line is an error, unless the entry also
sets `base_url`.

### `provider: a redirect to <host> is refused`

The full text is
`provider: a redirect to <host> is refused. Set base_url to the final URL`.

**Cause:** the provider answered with a redirect to another host, or from `https` to `http`.
The provider clients do not follow such a redirect, because the request carries the API key of
the entry.

**Fix:** set `providers.<name>.base_url` to the final URL of the provider. The final URL is the
URL in the error, with the path of the API.

### `config: agent.fallback ...`

These errors stop the load of the config:

| Error | Fix |
|---|---|
| `config: agent.fallback must not contain primary` | Remove `primary` from the list. `primary` is always in the chain. It is the first entry, unless the session pins an entry with `/model`. |
| `config: agent.fallback names "<name>" two times` | Remove the second copy of the name. |
| `config: agent.fallback names "<name>", which is not in providers` | Add the entry under `providers`, or remove the name from the list. |

### The answers come from a fallback provider

**Cause:** an entry of the fallback chain failed before the first byte of an answer. A
connection error, an HTTP 408, 429, or 5xx first gets 2 retries on the same entry. When the
retries also fail, the chain goes to the next entry. It then skips the failed entry for 60
seconds (`provider.failure_skip_s`). After that time, the next call tries the entry again.
Possible reasons are a network error, a bad key, an HTTP 429, or an HTTP 5xx from the entry.

A used-up plan quota goes to the next entry at once, with no retry. The chain then skips the
entry until the reset time of the quota. When the reset time is not known, the skip is 60
seconds, and it doubles for each quota error in a row, up to 4 hours. A limit of a free model
skips only that model. The first chat turn that the next entry
answers shows one of these notices, one time for each quota episode:

- ``⚠️ The quota of `<entry>` is used up. It resets at <time>. Until then, the calls go to `<next entry>` (`<model>`).``
- ``⚠️ The quota of `<entry>` is used up. The reset time is not known. The calls go to `<next entry>` (`<model>`) until `<entry>` works again.``

A wait of more than 10 seconds before a retry shows this notice:
``⏳ `<entry>` is busy (<cause>). The next try is in <N> s.``

The signs are these:

- The doctor shows a ⚠ on the **last answer** line, with this next action:
  `the primary failed at that time; see "provider fallback" in the gateway log`.
- The reply to `/new` shows `Model: <model> (fallback)`.
- The reply to `/new` or `/model` shows a warning line. The line shows only in the 60 seconds
  after the failure (`provider.failure_skip_s`, default 1 min), or until the reset time of a
  used-up quota.

The warning line has one of two forms. `<entry>` is the entry that answers now:

- For a chain that starts at `primary`:
  `⚠️ The primary model <model> failed less than 1 min ago (HTTP 503). Calls go to <entry> until the primary answers again.`
- For a chain that starts at an entry that the session pins with `/model`:
  `⚠️ The model <model> of <pinned> failed less than 1 min ago (HTTP 503). Calls go to <entry> until <pinned> answers again.`

**Fix:**

1. Look for `provider fallback` in the log. `tether gateway` and `tether chat` write the same
   line. The line has the fields `from`, `to`, `from_model`, `to_model`, and `err`.
2. Correct the cause, for example the key or the network.
3. Run `tether doctor` to test each entry.

If the session pins an entry with `/model`, the chain starts at that entry. The doctor then
does not warn when that entry answers.

When all entries fail, the answer ends with `error:` and the error of each entry. The fallback
state lives in memory. A restart of the gateway clears it.

When the only entry of the chain has a used-up quota, see the next section.

### The chat shows "Paused: the quota is used up"

**Cause:** no entry of the chain works, and at least one entry has a used-up quota or a busy limit. A
busy limit is an HTTP 429 with no quota signal that stays after the retries. An account with no credit gives its own reply. See
[Usage limits and the wait](Providers#usage-limits-and-the-wait).

The chat shows one of these four replies.

**The wait.**

``⏸ **Paused: the quota of `<entry>` is used up**`` / `I continue this task at <time>.`

- **Cause:** the quota is used up, and the reset time is known.
- **Fix:** wait. To try before that time, tap **▶ Try now** or send `/wait now`. To stop the
  wait, tap **❌ Cancel** or send `/wait cancel`. To work with no wait, add an entry to
  `agent.fallback`.

With no known reset time, the second line is
`The reset time is not known. I try again at <time>, and then at longer intervals until <time>.`
A busy limit shows ``⏸ **Paused: `<entry>` refuses more calls now**``.

**No credit.**

``⚠️ **The account of `<entry>` has no credit**`` / `A wait does not help. Add credit or change the model with /model. Then send "continue".`

- **Cause:** the account of the entry has no credit.
- **Fix:** add credit, or change the model with `/model`. Then send "continue". An entry in
  `agent.fallback` also lets the chain answer.

**The reset is too far away.**

``⚠️ **The quota of `<entry>` is used up**`` / `It resets at <time>. That is too far away, so I do not continue by myself. Change the model with /model, or send "continue" after the reset.`

- **Cause:** the next start is later than `agent.limit_wait_max_s` permits.
- **Fix:** change the model with `/model`, or send "continue" after the reset. A larger
  `agent.limit_wait_max_s` permits a longer wait.

**The tries ended.**

``⚠️ **The quota of `<entry>` is still used up**`` / `I tried for 24 hours, so I stop here. Send "continue" to try again.`

- **Cause:** the reset time is not known, and the tries of 24 hours, or of a smaller
  `agent.limit_wait_max_s`, did not work.
- **Fix:** send "continue" to try again, or add an entry to `agent.fallback`.

**With the wait off** (`agent.limit_wait_max_s: 0`), the reply to a used-up quota is one of
these texts:

- ``⚠️ The quota of `<entry>` is used up. It resets at <time>. Add a fallback entry to keep working until then.``
- ``⚠️ The quota of `<entry>` is used up. The reset time is not known. Add a fallback entry to keep working until then.``

Add an entry to `agent.fallback`, or wait for the reset time.

### `Unknown effort` after `/effort`

**Cause:** the level is not known. The reply lists the permitted levels:
`default`, `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, and `max`.

**Fix:** send `/effort` with one of these levels. `/effort default` removes the reasoning
effort of the session.

### `config: providers.<name>.effort is "<value>", which is not a known value`

**Cause:** `providers.<name>.effort` in `config.yaml` has a value that is not a level.

**Fix:** use `""`, `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, or `max`. `default` is
only an argument of `/effort`. It is not a config value.

### The model rejects the reasoning effort

**Cause:** some models do not accept a reasoning effort. The provider then answers with an
HTTP 400 that names `effort`, `reasoning`, or `thinking`.

Tether Agent sends the call again with no reasoning effort. If that call works, it does these
steps:

1. It writes a warning to the log, for example
   `provider primary: model <model> rejects the effort "high". The provider default applies`.
2. It sends no reasoning effort to that entry and model for the rest of the gateway run.
3. The reply to `/effort` shows `⚠️ <model> rejects the effort "high". The provider default applies.`

A compaction summary is an exception. When the model rejects the level of the summary, only the
summary goes out again with no level. The agent does not do the three steps, and the chat keeps its
own level.

**Fix:** no fix is necessary, because the provider default applies. To remove the warning,
send `/effort default`, or remove `providers.<name>.effort`. A restart of the gateway clears
the record of the rejection.

### `/effort none` does not turn off the thinking

**Cause:** some models always think. On the presets `zai`, `zai-coding`, `moonshot`, `xai`, and
`anthropic`, `none` gives the lowest level of the provider. The `minimax` preset does the same
with `MiniMax-M3.1-Flash`, and the presets `opencode-zen` and `opencode-go` do the same with
their GLM, Kimi, Claude, and Grok models. The agent does not send
`thinking: {"type":"disabled"}`, because these models reject it.

**Fix:** no fix is possible on these presets. To get answers with no thinking, use a model that
can turn it off, for example on the `deepseek` or `alibaba` preset, or `MiniMax-M3` on the
`minimax` preset. Refer to
[Providers](Providers#effort-none-and-the-thinking).

### A local Ollama model forgets the start of the conversation

**Cause:** Ollama cuts the context to its context length. On a GPU with less than 24 GiB of VRAM,
the default is 4K tokens. The system prompt and the tools of the agent need more than that.

**Fix:**

1. Start the Ollama server with `OLLAMA_CONTEXT_LENGTH=64000` or a larger value.
2. Set `providers.<name>.context_window` to the same value.
3. Run `tether doctor`.

The `openai` wire format cannot send `num_ctx`, so only the server setting has an effect. Refer to
[Local models](Providers#local-models).

### A Moonshot K3 model fails, but the key is correct

**Cause:** the K3 models, for example `kimi-k3.1-pro`, unlock only after a top-up of at least $1.

**Fix:** add at least $1 to your Moonshot account. Then run `tether doctor`.

## Get debug logs

Run the command with the log on stderr and the debug level:

```sh
tether chat --log-stderr --log-level debug
tether gateway --log-stderr --log-level debug
```

Without `--log-stderr`, the log goes to `logs/tether.log` in the data dir. The systemd unit
sends the log to the journal:

```sh
journalctl --user -u tether -f
```

The log masks secrets, but read it before you share it.

## Report a problem

Open an issue on [GitHub](https://github.com/dnwandana/tether-agent/issues). Include these
items:

1. The output of `tether version`.
2. The output of `tether doctor`.
3. The steps that cause the problem.
4. The related lines of the log.

Remove all secrets, tokens, and private messages before you send the issue.
