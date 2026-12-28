# Telegram

Tether Agent uses a Telegram bot as its main chat channel. The `tether gateway` command runs the
bot. This page tells you how to set up the bot, who can talk to it, and what you see in the chat.

For all `telegram.*` keys, see
[docs/CONFIG.md](https://github.com/dnwandana/tether-agent/blob/main/docs/CONFIG.md#telegram).

## Set up the bot

### With the setup wizard

Stop the gateway before you start. Telegram permits only one program to read the updates of a
bot. If the gateway runs, the wizard stops with "Stop the tether gateway, then run tether setup
again".

1. Open [@BotFather](https://t.me/BotFather) in Telegram.
2. Send `/newbot` and follow the questions.
3. Copy the bot token.
4. Run `tether setup`.
5. At "Set up Telegram? [y/N]", type `y`.
6. Paste the token at "Bot token from @BotFather". The wizard checks the token and shows the bot
   name.
7. Send `/start` to your bot in a private chat. The wizard waits for 5 minutes.
8. At `Approve <name> (<id>) as the owner? [y/N]`, type `y`.

The wizard then does these steps:

- It writes the token to `.env` as `TELEGRAM_BOT_TOKEN`.
- It writes `telegram.bot_token: ${TELEGRAM_BOT_TOKEN}` to `config.yaml`.
- It adds your user id to `telegram.allowed_users`.
- It sets `telegram.enabled: true`.

If you type `n` at the owner question, the wizard prints a `tether pairing approve telegram
<code>` command. Run it later to approve yourself.

### With a manual config

You can also edit the files yourself.

1. Add the token to `<data dir>/.env`:

   ```sh
   TELEGRAM_BOT_TOKEN=123456:ABC...
   ```

2. Add the Telegram section to `<data dir>/config.yaml`:

   ```yaml
   telegram:
     enabled: true
     bot_token: ${TELEGRAM_BOT_TOKEN}
     allowed_users: [123456789]   # your Telegram user id
   ```

When `telegram.bot_token` is empty, Tether Agent uses the `TELEGRAM_BOT_TOKEN` variable.

### Start the gateway

1. Run `tether gateway`.
2. Send a message to the bot.

The gateway checks the token when it starts, and it stops at once if the token is bad. To keep
the bot on all the time, run the gateway as a systemd service. See
[Running as a Service](Running-as-a-Service).

The gateway reads the updates with the `getUpdates` long poll. It has these rules:

- It saves the update offset in `state.db` before it handles an update. Thus a restart does
  not handle an update a second time.
- When Telegram starts the update IDs again at a lower number, for example after a long
  time with no updates, the gateway handles the whole batch and saves the new offset. The
  log then has the warning `telegram: update ids restarted (offset <old>, got <id>), taking
  the batch`.
- The messages of one chat go to the gateway one at a time, in their order.
- A slow command (`/compact`, `/reload-mcp`, and `/model` when it loads the model list) runs
  after the gateway takes it, so the other topics of the chat do not wait for it. In its own
  topic, it works like a task.
- The messages of different chats run in parallel.
- A button tap does not wait for the messages of its chat.
- An edited message counts as a new message.
- After a failed call, the gateway waits 1 second, then 2, then 4, up to 30 seconds.

## Pairing

Pairing lets a new user ask for access without a config change. The bot replies to an unknown
user with a pairing code. The owner approves the code on the server.

The bot sends this reply:

```text
🔐 Pairing needed …
tether pairing approve telegram <code>
```

The pairing codes have these rules:

- A code has 8 characters from `A-Z` and `2-9`. The characters `0`, `O`, `1`, and `I` are not
  used, because they look the same.
- A code expires after 1 hour (`telegram.pairing_code_ttl_s`).
- A user can get one new code every 10 minutes.
- A platform can have a maximum of 3 codes that wait for approval.
- After 5 failed approvals, the platform locks for 1 hour.
- The database keeps only a salted SHA-256 hash of each code.

Use these commands on the server:

| Command | Effect |
|---|---|
| `tether pairing list [platform]` | Shows the waiting codes and the approved users. |
| `tether pairing approve [platform] <code>` | Approves the user of the code. |
| `tether pairing revoke [platform] <user id>` | Removes the access of a user. |

The default platform for `approve` and `revoke` is `telegram`. `tether pairing list` with no
platform lists all platforms. A running gateway sees a change at once. You do not have to
restart it.

You can also approve a code on the Access page of the dashboard. The page asks for a confirm first,
because the person becomes an owner. The same lockout applies.

The cron jobs of a user who is no longer an owner pause before their next run. See
[Cron](Cron#delivery).

## Who can talk to the bot

The bot checks a sender in this order:

1. `telegram.group_allowed_chats`: each user in these groups, as a member. `*` permits all groups.
2. `telegram.allow_all_users`: every user. Use it only for a test bot.
3. Users that you approved with pairing.
4. `telegram.allowed_users`, and in groups also `telegram.group_allowed_users`. `*` permits
   all users.

With no allow list and no `allow_all_users`, the bot permits nobody. The bot ignores an unknown
sender in a group. `telegram.group_allowed_users` does not permit direct messages.

`telegram.unauthorized_dm_behavior` controls the reply to a direct message from an unknown user:

- `pair`: the bot sends a pairing code.
- `ignore`: the bot does not reply.
- `""` (the default): `ignore` when an allow list is set, else `pair`.

> **Note:** The setup wizard adds your id to `telegram.allowed_users`. After that, the default
> is `ignore`, so the bot does not reply to new users. To let new users ask for a pairing code,
> set `telegram.unauthorized_dm_behavior: pair`.

### Owners and members

The bot has owners and members. An owner is a user that one of these admits:

- pairing
- `telegram.allowed_users`
- `telegram.group_allowed_users`, in a group
- `telegram.allow_all_users: true`

A `*` entry counts. A user that only `telegram.group_allowed_chats` admits is a member. A
message with no user ID is from a member. The CLI is always the owner.

A member can talk to the bot and run `/help`, `/new`, `/reset`, `/stop`, `/steer`, `/now`,
`/todo`, `/sessions`, and `/usage`. Another command gets `⛔ Only the owner can use /<word>.`
In a shared session, `/new`, `/reset`, `/stop`, and `/now` get
`⛔ Only the owner can use /<word> in a shared session.` A shared session is a forum topic with
`thread_sessions_per_user: false`, an observed chat, or a group with
`group_sessions_per_user: false`.

In a shared session, a busy reply to a member has no **⚡ Do this now** button, because `/now`
is owner-only there. `/help` for a member in a shared session adds the line
`In a shared session, only the owner can use /new, /stop, and /now.`

Only an owner can answer an approval and send `/sethome`, `/approve`, `/deny`, `/approvals`,
`/mode`, `/secrets`, `/jobs`, or `/brief`.
Add each trusted group member to `telegram.group_allowed_users`.

A member turn has less power than an owner turn:

- A member turn can use only the tools of `toolsets.member`, in a shared session and in a member
  session. The default is `[web, ask, todo]`. The tools must also be in the toolsets of the channel. A member never gets
  `cronjob` or `delegate_task`. A call of another tool gets the refusal
  `This tool is for the owner only. A member can use these tools: <list>.`
- The system prompt of a member session has no owner memory.
- A member turn starts no background review, so it cannot write the owner memory or the skills.
- In a shared session, a member text does not steer an owner turn. The text waits in the queue as
  its own turn. The texts of one member merge into one waiting turn.

When a turn fails, a group sees only a short cause, for example
`The model gave no answer (HTTP 400). The owner can find the details in the log.`

## Groups and topics

### Privacy mode

By default, BotFather turns on privacy mode for a bot. In privacy mode, the bot receives only
commands, mentions, and replies in a group. If you want the bot to see every group message, do
these steps:

1. Send `/setprivacy` to @BotFather.
2. Select your bot.
3. Select `Disable`.
4. Remove the bot from each group.
5. Add the bot to each group again.

`tether doctor` shows a warning when privacy mode blocks the group messages that your config
needs.

### When the bot answers in a group

These keys control the answers in groups. The bot applies them in this order:

| Key | Effect |
|---|---|
| `allowed_topics` | The bot answers only in these forum topics. |
| `ignored_threads` | The bot ignores these threads. |
| `exclusive_bot_mentions` | The bot ignores a message that mentions only another bot. |
| `allowed_chats`, `guest_mode` | The bot answers only in these groups. Guest mode also permits a direct mention in other groups. With `guest_mode: false`, a cron job of a group outside the list sends its output to your private chat, with a note. Refer to [Cron](Cron#delivery). |
| `free_response_chats` | The bot answers every message in these groups, with no mention. |
| `require_mention` | The bot answers only to a mention, a reply to the bot, or a `mention_patterns` match. |
| `observe_unmentioned_group_messages` | The bot saves the messages that it does not answer as context. |

All these keys are in the `telegram` section.

A mention or a command in a rich message counts like a mention in a plain text. A mention in
code or in a link does not count.

### Sessions in groups and topics

Each chat has its own session. The session key has this form:

- Direct message: `telegram:dm:<chat>[:<thread>]`
- Group: `telegram:group:<chat>[:<thread>][:<user>]`

Two keys add the user to the key:

- `telegram.group_sessions_per_user` (default `true`): each user in a group without topics has a
  separate session.
- `telegram.thread_sessions_per_user` (default `false`): each user in a forum topic has a
  separate session.

## The home channel

Cron jobs that you create from the CLI send their results to the home channel. The pause alert of
a `local` cron job also goes to the home channel. See [Cron](Cron#failures-in-a-row). To set it,
send `/sethome` in the chat or topic that you want. The command saves the chat in `state.db`.
Only an owner can send `/sethome`. A member gets `⛔ Only the owner can use /sethome.`

You can also set a first value in the config:

- `telegram.home_chat`: the home chat.
- `telegram.home_thread`: the home topic.
- `telegram.cron_thread`: the topic for cron results. It overrides `home_thread` for cron only.

When the gateway starts with a new version, the home chat gets a message such as "♻ Tether
updated from X to Y and restarted." This occurs after `/restart` and after `tether update`
with a restart. The chat that sent `/restart` gets "♻ The gateway restarted. Your session
continues." If you sent `/restart` from the home chat, that chat gets only this second
message.

When `approvals.chat_mode` is `auto`, the gateway sends one more message to your private chat,
one time for each install. It starts with "🧭 **Approval modes**". It tells you which chats run
in `/mode auto` and how to turn the approval prompts on. It is its own message, not a part of
the messages above. When the send fails, or before you pair, the next start tries again. An
install that got this message from an older version gets the message
"🧭 **Full mode is now auto mode**" one time. The line that the first `tether chat` prints does not
stop these messages.

When the service put the previous binary back after 3 failed starts of a new version, the
home chat gets this message. It comes also when the version did not change since the last
message:

```text
⚠️ Tether rolled back to <from>. Version <to> failed 3 starts. tether update skips <to> now. Run tether update --tag <to> to try it again.
```

See [The rollback guard](Running-as-a-Service#the-rollback-guard).

## Cron sends at night

`cron.quiet_hours` sets a window, for example `22:00-07:00`. In the window, Telegram shows the
cron results, the alerts, and the daily status with no sound. Nothing waits for the end of the
window. The held-send cards and the approval prompts keep the sound. See
[Cron](Cron#no-sound-hours).

`/jobs` shows the cron jobs with buttons: Pause or Resume, Run now, Runs, and Delete.
`/brief` shows what needs you. The daily status of `cron.brief_at` goes to your private chat,
not to the home channel. See [Cron](Cron#jobs-and-status-from-the-chat).

## The command menu

The gateway sets the bot command menu when it starts. The menu shows these commands, in this
order:

`/new`, `/sessions`, `/stop`, `/steer`, `/now`, `/wait`, `/goal`, `/todo`, `/rollback`, `/model`,
`/effort`, `/usage`, `/trace`, `/help`, `/rename`, `/fork`, `/compact`, `/prompt`, `/archive`,
`/delete`, `/approve`, `/deny`, `/approvals`, `/mode`, `/secrets`, `/jobs`, `/brief`, `/doctor`,
`/memory`, `/skills`, `/sethome`, `/reload_mcp`, and `/restart`.

Telegram does not permit `-` in a command name, so the menu shows `/reload-mcp` as
`/reload_mcp`. Both names work. `/start`, `/reset`, `/resume`, `/unarchive`, and `/subgoal` are not in the
menu, but they work. `/notice` is not in the menu, because the buttons of a change notice send it. See [Commands](Commands) for each command.

After the built-in commands, the menu shows the skill commands in name order, with `_` in place
of `-`. See [Skills](Skills#run-a-skill-with-a-slash-command). These rules apply:

- The menu has a maximum of 60 entries (`telegram.menu_max_commands`, with the 33 built-in commands). Send `/help skills` to see all skill commands.
- A skill command with a name of more than 32 characters is not in the menu.
- The gateway sets the menu when it starts. A new skill shows in the menu after the next
  start.
- After the skill curator archives a skill, the gateway sets the menu again. It does the same
  after `/skills restore` and after an undo that brings a skill back. The menu then shows only
  the skills that exist.
- A skill command that is not in the menu still works when you type it.
- When Telegram refuses the menu with the skills, the gateway sets the built-in commands only.

`/start` shows a welcome message with 📋 Sessions, 🧠 Model, and 📊 Usage buttons.

## What you see in the chat

### Typing and tool status lines

While the agent works, the chat shows "typing". This includes the time for media downloads and
transcription.

The bot also sends one status message and edits it as the tools run. Each line shows the tool and
a short preview of its main argument, for example the command or the search query:

```text
💻 terminal: "ls -la"
🔍 web_search: "go 1.26 release notes" (×2)
🔀 [1/3] web_fetch "https://example.com"
🤖 acp_delegate: "Fix the flaky cron test"
🔀 [claude-code] edit "internal/cron/scheduler.go"
```

The status lines have these rules:

- A preview has a maximum of 40 characters (`agent.tool_preview_chars`).
- In the default mode, each tool has one line. A new call of the same tool replaces the
  preview with its own preview and adds the count `(×N)`.
- A line that starts with `🔀 [i/n]` comes from a subagent. Each subagent has its own lines.
- A line that starts with `🔀 [<agent>]`, for example `🔀 [claude-code]`, comes from a coding
  agent of `acp_delegate`. The line shows the kind and the title of one tool call of the coding
  agent. See [Coding agents](Tools#coding-agents).
- The bot edits the status message a maximum of one time every 1.5 seconds (`telegram.status_interval_s`).
- After a streamed answer, the next tool line starts a new status message below the answer.
- A status message that gets too long continues in a new message.
- A tool call of the main agent that runs for 10 seconds or more shows its run time after its
  line. A `terminal` call also shows the last 2 lines of its output under the line. The bot
  updates them each 10 seconds in a private chat, and each 20 seconds in a group. When the call
  ends, the time and the output lines go away.
- `clarify` and `request_secret` show no run time, because they wait for your answer. When two
  calls of one tool run at the same time, their line shows the time of the oldest call.
- The output lines are redacted, and each line has a maximum of 80 characters. A line that
  can start in the middle of a secret, and a private key with no end line, do not show.
  The end of a private key whose start line is not in the shown output also does not show.
- A tool call of a subagent shows only its run time, on the line of the subagent. A `terminal`
  call with `background: true` and a call from an `execute_code` script show neither. The
  `execute_code` line shows the run time of the whole script.

```text
💻 terminal: "go test ./..." · 4m10s
  ok   internal/gateway  48.9s
  === RUN TestStartupUnder100ms
🐍 execute_code: "import json …" · 2m40s
```

A background `delegate_task` batch that runs for 3 minutes or more sends one status message
with no sound. The bot edits the message each minute with the run time and the count of
finished tasks. At the end, the message shows the end line:

```text
⏳ Background delegation still runs · 6 min · 3 of 4 tasks done
✅ Background delegation done · 10 min · 4 of 4 tasks · 1 failed
⏹ Background delegation stopped · 6 min · 2 of 4 tasks done
```

- Each batch has its own status message. The message shows no goal and no output.
- A task is done when it ends, except when `/stop`, `/new`, or `/reset` cancels it. A
  task that ends with an error or a timeout counts as failed.
- A batch that ends in less than 3 minutes sends no status message.
- When you delete the message, the bot does not update it again. The results still come as
  a new turn.
- When the gateway stops, the message shows
  `⏹ Background delegation stopped: the gateway stops · 6 min · 2 of 4 tasks done`. A crash
  of the gateway leaves the last text.
- In a busy group, the bot can skip the update of one minute, because all topics of the
  group share one budget of edits.

`telegram.tool_progress` sets the detail:

| Value | Effect |
|---|---|
| `off` | No status message. |
| `new` | A line when the tool changes. |
| `all` | One line per tool, with a count. This is the default. |
| `verbose` | Each call, with the argument names and the arguments as JSON on the next line. |

With `off`, the run times, the output lines, and the status message of a background delegation do not show either.

Set `telegram.cleanup_progress: true` to delete the status message after a successful run. The status message of a background delegation goes too, when the delegation ends done with no failed task. A stopped or failed delegation keeps its end line.

### Goal and plan messages

A goal turn and a task list send their own messages. These messages are silent, so they do not
ring the phone. They are never in a status message. See [Goals](Goals). The memory change line
after a review is also silent.

- At the start of each goal turn, the goal line goes out as its own message: "↻ Goal n/max:
  reason", "↻ Goal n/max: retry after a failed turn.", or "▶ Goal barrier lifted — resuming."
- After a wait for a usage limit, a goal or a chat gets the message
  "▶ The quota is available again. I continue the task." It goes out when the model starts to
  answer.
- When the agent uses `todo_list`, the plan goes out as plan messages. A plan message closes the
  open status message. The next tool line starts a new status message below the plan message.
- The status message shows no `todo_list` line. A line from a subagent, `🔀 [i/n] todo_list`,
  stays.

The bot sends three types of plan messages:

1. The start list goes out when a new plan starts. It shows all items in list order. A subtask
   has two spaces for each parent above it, as in `/todo`:

   ```text
   📋 Plan 0/3
   [>] Find the flaky test
   [ ] Replace the real clock with a fake clock
   [ ] Run the cron tests 20 times
   ```

2. The change message goes out for a `todo_list` call that completes, cancels, or adds items.
   It has one line for each change:

   ```text
   ✅ 1/3 Find the flaky test
   🚫 Run the cron tests 20 times
   ➕ Run the cron tests 50 times
   ```

   - `✅ n/m` shows a completed item. `n` is the number of completed items. `m` is the number
     of items that are not cancelled.
   - `🚫` shows a cancelled item.
   - `➕` shows a new item.

   Other changes send no message, for example an item that starts, or a text edit.
3. The done list goes out when a `todo_list` call closes the last open item. It replaces the
   change message of that call. A cancelled item does not count:

   ```text
   📋 Plan done 3/3
   [x] Find the flaky test
   [x] Replace the real clock with a fake clock
   [~] Run the cron tests 20 times
   [x] Run the cron tests 50 times
   ```

These rules apply to the goal message and the plan messages:

- A plan continues over many turns. A goal turn or a new message does not send the start list
  again.
- A turn that ends with open items sends no plan message. Send `/todo` to see the list.
- An answer message waits for the plan messages before it, for a maximum of 30 seconds. Thus
  the chat shows the messages in the order of the events. A `/stop` ends the wait.
- With `telegram.tool_progress: off`, no plan message goes out. The goal line still goes out
  as one silent message.
- With `telegram.cleanup_progress: true`, a successful turn deletes the goal message, the
  start list, and the change messages with the status message. The "📋 Plan done" message
  stays. In `off` mode, the goal message also stays.
- A failed turn deletes nothing.
- After a gateway restart, the goal turns show no plan messages until you send a message.
  Their goal line is a message that is not silent.

### Streamed answers

The answer appears while the model writes it:

- In a direct message, the answer streams into a Telegram draft.
- In a group, the bot edits one message, with a ` ▉` cursor at the end.

`telegram.streaming.transport` sets the method: `auto`, `edit`, or `draft`. `auto` and `draft`
use drafts in direct messages and edits in groups.

All sends and edits of the bot in one chat share one budget:

- In a group, the bot sends or edits at most 18 messages in each minute.
- In a private chat, the bot sends or edits at most one message each second.
- Command replies, button edits, and the final edit of an answer do not wait for the group
  budget.

In a busy group, the preview changes every few seconds. When Telegram tells the bot to wait,
the preview stops until the wait ends. Then the answer ends as one formatted message.

The final answer has these rules:

- The bot sends the final text as Telegram MarkdownV2.
- A text longer than 4096 characters goes out in parts, with `(1/3)`, `(2/3)`, and so on.
- If Telegram refuses the markup, the bot sends plain text.
- If the preview is older than 60 seconds, the final answer goes out as a new message.
- A tool round splits the answer into separate messages.
- When a turn uses all its tool rounds, a ⚠️ notice comes first. Then the summary of the work
  follows as the answer. See [One turn, step by step](How-It-Works#one-turn-step-by-step).
- After an automatic compaction, a 🗜 notice shows the number of replaced messages and the
  context size. It is a separate message. See [Compaction](How-It-Works#compaction).
- When a provider entry is busy and the next try is more than 10 seconds away, a ⏳ notice
  names the entry, the cause, and the wait. It is a separate message. The text is
  ``⏳ `<entry>` is busy (<cause>). The next try is in <N> s.``
- When the plan quota of an entry is used up, a ⚠️ notice names the entry, the reset time, and
  the entry that answers until then. It comes one time for each quota episode, as a separate
  message. The text is
  ``⚠️ The quota of `<entry>` is used up. It resets at <time>. Until then, the calls go to `<next entry>` (`<model>`).``
  When the reset time is not known, the text is
  ``⚠️ The quota of `<entry>` is used up. The reset time is not known. The calls go to `<next entry>` (`<model>`) until `<entry>` works again.``
  See [Fallback chain](How-It-Works#fallback-chain).
- A turn of yours can stop at a usage limit when no entry can answer. Then the bot sends one
  card with **❌ Cancel** and **▶ Try now**. The task then continues by itself. The two notices above
  stay for a chain with a working next entry. A turn of a group member gets
  `The model is not available now. Ask the owner.` See
  [The wait for a usage limit](Commands#the-wait-for-a-usage-limit).
- A cron job and a turn of a group member send neither of these two notices. A pending quota
  notice waits for the next turn of the owner.

### Approval buttons

In a `guarded` chat, the agent asks you before it runs a dangerous command. A private chat of
an owner starts in `auto` mode. The agent asks no question there for a normal command, and a
check model blocks a dangerous command that you did not ask for. A group or forum topic starts in
`guarded` mode. In each `auto` chat, also after `/mode auto`, a change of the config, the
database, the secrets, or a program start still asks, unless `approvals.mode` is `off`. A
command that the gate could not read also still asks. In a group with `/mode auto`, a request of
a member still asks you. The message shows a short summary when
the agent gives one, the reason for the flag, the command, and these buttons:

- First row: ❌ Deny
- Second row: ✅ Once, ✅ Session, ✅ Always

❌ Deny is alone on the first row. The allow buttons share the second row.

A card shows at most 3800 characters of the command. When the card cuts the text, the bot first
sends the full text as the file `script.txt` or `command.txt`, with the caption `The full script of
the next request.` or `The full command of the next request.` The card then has the line `The card
shows a part. The full text is in the file above.` The file stays in the chat. When the bot cannot
send the file, it sends no card, and the request is blocked.

In a group or a topic, the card, the file, and the result show the label of the outbound scan in
place of a secret value: `«NAME»` for a value of `.env`, and `[secret]` for another secret. The
scan also masks a card number, an IBAN, and a phone number. Your private chat and a chat of
`outbound.private_chats` show the exact text. With `outbound.scan: false`, no card is masked.

No answer in 10 minutes counts as a denial. `approvals.timeout_s` sets this time. After the answer
or the timeout, the message shows the result, the summary, and the command in a closed quote. A timeout shows ⌛ Approval denied · no answer in N min.
A stopped turn shows ⏹ No answer · the turn stopped.

A permission request of a coding agent (`acp_delegate`) has no **Always** button. It shows
these buttons:

- First row: ❌ Deny
- Second row: ✅ Once, ✅ Session

A request with no session answer shows only ❌ Deny and ✅ Once. An example is a compound
command. See [Security](Security#coding-agents) for the full rule.

You can also answer with a command:

- `/approve`, `/approve session`, or `/approve always`
- `/deny`
- Add `all` to answer all the waiting approvals.

On a coding agent request, `/approve always` gives `session`, or `once` when the request has no
session answer. A human-only command of a coding agent gets the card **🔒 Human-only action** each
time, with ❌ Deny and ✅ Once.

Some cards need a tap on the card, and `/approve` and `/approve all` do not answer them. These are
the pin card of a secret (`🔑 Give <NAME> to this program?`), the card of a command with a handle,
the script card of a cron job (✅ Allow this script), the card that removes the draft-only limit
of a job, and the target card of a cron job (✅ Allow). The reply to `/approve` then ends with
`1 request still waits for a tap on its card.` or `<n> requests still wait for a tap on their
cards.` `/deny` and `/deny all` still close such a card. A pin card shows the program and, after
the line `It runs with this interpreter:`, its interpreter when both have no pin. One tap pins
both paths.

These commands do not go through the gateway queue, so they work also while a task waits for
the approval. See [Security](Security) for the approval rules.

Only an owner can answer an approval, with a button or with a command. A member gets
`⛔ Only the owner can answer this prompt.` Any owner can answer each approval. `/approve` and
`/deny` answer only the approvals of the same topic.

When the check model of an `auto` chat blocks a command, you get one message with no sound
and no button. It goes to the chat or the topic where the approval card of that chat goes:

```text
🚫 **Auto mode blocked a command**
> Reason: <reason>
`<the command>`
_The agent goes on with the other steps. To permit this command, send a message that names it._
```

A block of a subagent adds its label to the first line, for example `(from subagent 2/3)`.
You get at most 3 such messages between two of your messages. The third message ends with
"More blocks can follow. Send /approvals log for the list." After 3 blocks in a row, or 10
blocks since your last message or your last new `/goal`, the next block is an approval card with ✅ Once and ❌ Deny.
See [Security](Security#the-check-model-of-auto-mode).

### Dashboard sign-in cards

When the dashboard is on, a new device can ask to sign in. Each owner gets this card in the
private chat with the bot:

```text
🔑 New dashboard sign-in · Chrome on Android · 10.8.0.5 · code 4821
```

The card is human-only. ❌ Deny is alone on row 1, and ✅ Allow for 24 h is on row 2. Compare the
code with the code on the device. The first answer wins, also against a signed-in dashboard page.
The request expires after 5 minutes. See [Dashboard](Dashboard).

### While the agent is busy

The gateway runs one turn at a time for each session. A message that you send during a turn
does not start a second turn:

- A plain text goes into the running task as a steer. The bot replies "↪️ Got it. I'll do this
  after the current step."
- A photo, a file, or a voice note waits in the queue. The bot replies "⏳ Queued. I'll answer
  after the current task."
- A command that can change the session gets the "⏳ Busy" reply with a **⏹ Stop the task**
  button.

The steer reply and the queue reply have a **⚡ Do this now** button. A tap stops the task and
runs your waiting message at once, the same as `/now`. A button from an older turn stops
nothing.

The bot edits the steer reply when the steer is over: "✅ The agent read your note.",
"↪️ The task ended first. Your note runs as a new message.", or "⏹ Not sent. The task stopped."
It edits the queue reply to "▶️ The agent works on your message now." when your message starts,
or to "⏹ Not sent. The task stopped." When the gateway restarts, the replies change to
"↪️ Your note runs after the restart." and "⏳ Your message runs after the restart." The restart
keeps only the text of a message, so the reply of a photo or a file changes to "⏳ After the
restart, the agent gets your message without its photo or file." The button goes away with each
edit.

The bot sends a maximum of one steer reply and one queue reply for each session every 30 seconds
in one turn. After the bot edits a reply, the next message gets a new reply at once.

For `/stop`, `/stop keep`, `/now`, and `/steer`, see
[Commands](Commands#while-the-agent-is-busy).

### Questions from the agent

The agent can ask you a question with the `clarify` tool. The bot shows the choices as buttons.
You can also type the answer as the next message.

Only the user whose turn asked the question can answer it. A tap of another user gets
`⛔ This question is for another user.` A text of another user goes on as a normal message. A
question from a turn with no user, for example a goal turn, goes to any owner.

In an observed chat, all users share the session. The question still binds to the sender of
the turn that asked it, so a member answers the question of their own turn. Merged texts or
left-over texts of more than one sender have no user. Only an owner answers the question of
such a turn.

### The model list

`/model <provider>` shows the models of the entry as buttons:

```text
🧠 primary (OpenRouter) · 15 models
Most used this week (1 to 10), then best for agents (11 to 15). Only models with tool support.
[deepseek-v4.1-flash-1017] [glm-5.3-flash]
[deepseek-v4.1-flash]      [gpt-6-luna]
[hy4-preview]              [claude-opus-5.5]
[step-5-preview]           [minimax-m3.1-flash]
[·] [1 / 2] [Next ▶]
[↩ Providers] [↻ Refresh]
```

- A page has 8 models (`gateway.model_page_size`), 2 in a row. The row with ◀ Prev, `n / N`, and Next ▶ is the same as in
  the `/sessions` list. A list with one page has no such row.
- A button shows the part of the model ID after the last `/`. A label longer than 32
  characters ends in `…`.
- The ✓ marks the model that this session uses with the entry.
- A tap on a page button, ↻ Refresh, or ↩ Providers replaces the message. A tap on a model
  replaces the list with the confirmation.
- A model button sends the position of the model and a stamp of the list, not the model ID.
  Telegram permits only 64 bytes of button data.
- If the list changed after the bot sent the button, the reply is the new page 1 with the line
  `The list changed. Select the model again.` The model does not change.
- An entry name longer than 20 bytes gets no model buttons. Its list is a numbered text list
  with the line `Send /model <provider>:<model> to use a model.`
- During a task, a tap gets the busy reply, and the model does not change. Tap the button
  again after the task.

For the forms of the command, see [Commands](Commands#model-and-effort).

### Buttons and other users

Only the user who sent a command can tap its buttons. Another user sees "⛔ This button is for
another user." The buttons continue to work after a restart. The **⚡ Do this now** buttons of
the busy replies are the exception. The bot removes them when the gateway stops, and the replies
say that the message runs after the restart.

A tap on a command button runs the action of the button as a typed command. Thus the busy rule
applies to a button too. The **Resume** button of a goal notice starts the next goal turn.

A member tap on a button of an owner-only command gets `⛔ Only the owner can use /<word>.`
The bot does not show such buttons to a member.

## Media that you send

| Type | What happens |
|---|---|
| Photo | The model gets the largest size as an image. |
| Voice note | The bot transcribes it when speech-to-text is set up. Else the agent gets a note that transcription is not set up. |
| Document | The bot saves documents of up to 20 MB of these types: pdf, md, txt, csv, log, json, xml, yaml, yml, toml, ini, cfg, zip, docx, xlsx, pptx, ts, py, sh. A `.md` or `.txt` file of 100 KB (`telegram.inline_text_max_bytes`) or less goes into the message as text. |
| Album | The bot waits 800 ms (`telegram.album_wait_s`) and joins the parts into one message. |
| Sticker | The vision model describes a static sticker. |
| Video, audio, location, venue | The bot handles these types too. |
| Rich message | The agent gets the text as Markdown, with its headings, lists, tables, and code blocks. The bot reads the first 10 media files of one message or one album. The media of one rich message has a time limit of 2 minutes. The agent gets a note for each media file that the bot did not read. |

To set up speech-to-text, see [Tools](Tools#media).

## Media that the agent sends

The agent can send local files after its text:

- An answer can contain a `MEDIA:<path>` tag or a bare file path.
- The flag `[[audio_as_voice]]` sends audio as a voice note.
- The flag `[[as_document]]` sends a file as a document.

Text-to-speech audio becomes a voice note when `ffmpeg` is installed. Without `ffmpeg`, the bot
sends the audio as a file.

The bot never sends a protected path. The four `gateway.media_*` keys control the
other files that it can send. A `TETHER_MEDIA_*` variable that is set wins over its key. See
[docs/SECURITY.md](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md) for the
full rule.

## See also

- [Commands](Commands): all slash commands and the busy behavior.
- [Cron](Cron): scheduled jobs that send results to Telegram.
- [Security](Security): the approval gate.
- [Dashboard](Dashboard): the web dashboard and its sign-in.
