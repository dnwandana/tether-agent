# Security

This page tells how Tether Agent controls what the agent can do, and where the limits are. Read it
before you give the agent access to a machine with important data.

> [!WARNING]
> Tether Agent has no sandbox. Commands run on the host as the user that runs Tether Agent, with
> all the permissions of that user. Do not run Tether Agent as root. Use a user with only the
> permissions that the agent needs.

The [security model](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md) in the
repository gives the full rule lists. Its section
[Accepted limits](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#accepted-limits)
lists each behavior that is a decision, with the reason.

## The layers

| Layer | What it protects |
|---|---|
| [The approval gate](#the-approval-gate) | Asks you before a dangerous shell command runs in a guarded chat. |
| [Coding agents](#coding-agents) | Asks you before a coding agent of `acp_delegate` acts. |
| [Protected paths](#protected-paths) | Asks before the agent changes its own config, secrets, and database. |
| [Secrets](#secrets) | Keeps API keys out of child processes, logs, and the model input. |
| [Provider keys](#provider-keys) | Sends each API key only to its own host, and keeps it out of errors, exports, and backups. |
| [Toolsets](Tools#turn-toolsets-on-or-off) | Hides tools from a channel. |
| [Telegram access](#telegram-access) | Lets only approved users talk to the bot, and only owners answer approvals. |
| [Dashboard](#dashboard) | Lets only a signed-in device use the web dashboard. A human tap approves each new device. |
| [The skill guard](#the-skill-guard) | Scans skills for dangerous content. |

## The approval gate

The approval gate checks each `terminal` call. It also asks before each `execute_code` script, see
[Scripts of execute_code](#scripts-of-execute_code). The gate is a port of the Hermes Agent
approval flow.

### The order of the checks

1. **Normalize.** The gate applies Unicode NFKC, removes ANSI escape sequences and zero-width
   characters, and changes the command to lower case. Hidden characters then cannot get past the
   rules.
2. **Read the command.** The gate reads the command as bash does. It finds each simple command,
   also the commands inside wrappers such as `sudo` and `bash -c`.
3. **Hardline rules.** These commands are always blocked. No mode and no answer permits them:
   - a recursive delete of `/`, of a system folder, or of the home folder
   - `mkfs`
   - `dd` or a redirection to a raw block device
   - a fork bomb
   - `kill -1`
   - shutdown and reboot commands
   - `tether skills install`, `tether skills update`, and `tether skills uninstall`
   - `tether dashboard` and `tether chat`. Only you run them, in a terminal. The input of
     `tether chat` counts as your words, so with it the agent could permit its own actions.
     The gate also finds `tether chat` behind an escape such as `\x63` or `\t`, in inline code
     and in piped text.

   The rules also read a text that a shell of the same command runs. So
   `echo 'rm -rf /' > f; sh f` and `echo reboot | sh` are blocked. A `cat` or a `tee` between the
   text and the shell changes nothing.
4. **Sudo guard.** The gate blocks `sudo -S` when `SUDO_PASSWORD` is not set in `.env` or in
   the process environment. Without a password, the model guesses it.
5. **Gateway self-stop.** In the gateway only, the gate blocks a command that stops or restarts
   the gateway itself. Such a command can never finish, because the stop waits for the running
   turn. The agent tells you to send `/restart` instead. A run that cron started does not get
   this block.
6. **Human-only rules.** A command that matches a human-only rule needs you to tap ✅ Once each
   time. See [Human-only actions](#human-only-actions).
7. **Dangerous rules.** A command that matches one of the 60 dangerous rules needs an approval.
   Examples are `rm -r`, `chmod 777`, `curl … | sh`, `git push --force`, `git reset --hard`, and
   SQL `DROP`. A shell write to a protected path is also dangerous.
   A pipe of decoded data into a shell or an interpreter is also dangerous, for example
   `base64 -d | sh`.
   A download that the same command runs is also dangerous, for example `curl … | python3` or
   `curl -o i.sh … && bash i.sh`. So is a read of the environment of another process, for example
   of `/proc/<pid>/environ`.
   Each spelling of inline code has a rule, for example `python3 -u -c` or `python3 - <<EOF`.
   A shell read of the content of `~/.tether/.env` has a rule too.
   A command that names `state.db` is dangerous, also a read. The `state.db` rules come first,
   then the other protected path rules, then the other rules. The gate looks at all the rules
   that match. The command runs with no question only when each matched protected rule has a
   grant, and the first general rule has a `session` answer or one general rule has an `always`
   answer. After outside content, a `session` answer covers no script rule. Else the gate asks
   with the first rule that has no grant. The hardline and protected path rules read the raw text and each simple command.
   The other rules read the command view: the command with the comments and the plain text of
   `echo`, `printf`, `cat`, and `tee` removed. A text that goes to a file stays in the view when
   the same command runs that file.
8. **No match.** The command runs.
9. **Could not read.** A command that the gate cannot read asks each time, with no grant and no
   judge. See [Commands that the gate cannot read](#commands-that-the-gate-cannot-read).
10. **Live mode.** The mode of the topic (`/mode`) applies. A chat with no stored mode uses the
    default of its scope. In an `auto` chat, a command that the gate could not read and a hit
    on the core ask. A check case goes to the check model. Each other match runs. A request of
    a group member does not read the topic mode. It follows `approvals.mode`. See
    [The check model of auto mode](#the-check-model-of-auto-mode).
11. **Grants.** An earlier answer can cover the command.
12. **Cron, smart judge, and the question.** Then come the cron setting, the smart judge, and the
    question to you.
13. **Check again.** After your tap, the gate reads the topic mode again. If the mode is now
    `read-only`, the command does not run. The model gets "The mode of this topic changed to
    read-only while the approval waited."

### Human-only actions

A human-only action needs you to tap ✅ Once each time. There is no ✅ Session, no ✅ Always, no
grant, and no smart judge. `approvals.mode: off`, `/mode auto`, and `approvals.cron_mode: approve`
do not lower this level. The gate blocks the action in a cron run and in a member turn. `/approve
all` leaves the prompt open. A subagent in an `auto` chat does not send the prompt. It gets a
block, and the parent agent can run the step.

The built-in shell rules are a password change, an account creation, a new credential access
(for example `gh auth login` or a write to `authorized_keys`), and a permanent deletion (for
example `shred`). An MCP tool is human-only when its name has a payment, account, credential,
password, purge, or bulk delete word. `approvals.human_only` raises more rules. An entry is the ID
of a dangerous rule, for example `git_force_push`, or `mcp:<server>.<tool>`. See the
[full rule list](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#human-only-actions).

The rule `human_only_stage_credential` covers the staging of a credential file, for example
`git add .env` or `git add -A` when the work tree has a credential file. For a broad form, the
gate lists the files with `git rev-parse` and `git ls-files`. It runs the system git with safe
`-c` options and a limit of 5 s. It compares the stat data of each tracked credential file with
the index. The gate never runs `git add`, so git starts no filter driver.

The check is "unchecked" when it cannot tell the files, for example:

- The command sets a `GIT_*` variable, `HOME`, or `XDG_CONFIG_HOME`.
- The folder is unknown, for example after `cd "$DIR"`.
- A broad add comes after a part that can write a file.
- git fails with an error other than "not a git repository", or the limit of 5 s ends.

An unchecked command is human-only, and the prompt shows
`Tether Agent could not check which files this command stages.` `git commit -a` stages only
tracked files, so a credential file that git already tracks is out of scope. See the
[details](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#human-only-actions).

### Commands that the gate cannot read

The gate cannot read a command that is longer than 32 KB, has a syntax error, nests too deep,
starts more than 4 new parses, has more than 16 wrappers, or builds a program name at run time.
It also cannot read a command with a glob in a program name, a wrapper option that it does not
know, or more than 256 words from brace expansion.
Such a command gets the rule `could_not_read`. It asks each time, with no grant and no judge. A
cron run blocks it, also with `approvals.cron_mode: approve`. Only `approvals.mode: off` runs it.
`/mode auto` does not run it. A subagent in an `auto` chat gets a block in place of the card.
The text for the model adds "Use write_file for large content." See the
[details](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#commands-that-the-gate-cannot-read).

### Wrappers

A wrapper is a program that runs another command, for example `sudo`, `env`, `bash -c`, `ssh`, or
`docker exec`. The gate reads through the wrapper and checks the inner command. A privilege or host
wrapper (`sudo`, `ssh <host>`, `docker exec`) has its own grant key, so an answer for `rm -r x`
does not cover `sudo rm -r x`. The question shows the wrapper, for example
`recursive delete (inside sudo)`. See the [wrapper table](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#wrappers).

### Approval modes

`approvals.mode` sets the result for a dangerous command:

| Mode | Result |
|---|---|
| `manual` | The gate asks you. |
| `smart` (default) | The default fallback chain, which starts at the primary provider, judges the command first. It has 30 seconds (`approvals.smart_timeout_s`). On `APPROVE`, this one command runs. The next command of the same rule goes to the judge again. On `ESCALATE` or on an error, the gate asks you. A command that names `state.db` never goes to the judge. The judge gets a label in place of each known secret value. |
| `off` | The command runs with no question. The hardline rules, the sudo guard, and the human-only rules still apply. In the gateway, the block on a stop or a restart of the gateway also still applies. |

`approvals.mode` is the default for the whole process. It applies only in a `guarded` chat or topic.
`approvals.chat_mode` sets the mode of a single-owner chat that has no stored mode. The `/mode` of
a chat or a topic wins over it in that topic. The smart judge runs only in a `guarded` chat. An
`auto` chat uses the check model.

### Modes for a chat or a topic

The owner sends `/mode` to set the approval mode of the chat or the topic where the owner writes.

| Mode | Result |
|---|---|
| `read-only` | The agent reads, searches, and answers. It cannot write files, run commands, or change memory, skills, or cron jobs. |
| `guarded` | The gate follows `approvals.mode`. |
| `auto` | A command runs with no question. A check model reads a command that is hard to undo and a protected path outside the core, and blocks it when you did not ask for it. After outside content in the turn, it also reads each inline script, and a shell write to a skill or to the memory asks you. A change of the config, the database, the secrets, or a program start still asks. A command that the gate cannot read and a request of a group member also still ask. The hardline rules, the sudo guard, and the human-only rules still apply. |

A chat with no stored mode gets the default of its scope. The CLI, the dashboard, and a Telegram
private chat of an owner start at `auto`. The key `approvals.chat_mode` sets this default. A group
or forum topic starts at `guarded`. The `/mode` menu shows "(default)" after a mode that no command
set. `/mode guarded` stores a row, so the mode stays `guarded` after a restart. `/mode auto` asks
for a confirm. `/mode full` is the old form and sets `auto`. The mode survives `/new` and a restart.
All users of a topic share one mode. A cron run has no mode. A child agent copies the mode of its
parent. In an `auto` chat, a child agent uses the check model and never sends a card. A read-only
topic starts no background review. See the
[full rules](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#modes-for-a-chat-or-a-topic).
The key accepts `guarded` and `auto`. An older version reads only the old spelling `full`. So
write `full` in `config.yaml` while a downgrade is possible, or remove the key.

In a group with `/mode auto`, a request of a member still gets your card, as in a `guarded`
group. With `telegram.allow_all_users: true`, or with a `*` entry in an allowlist, each sender
is an owner, so no sender is a member. The text of a member can still steer your next turn in a
group with `/mode auto`. A message of a member is not your words for the check model. Send
`/mode guarded` in a group where members talk.

When `approvals.chat_mode` is `auto`, Tether Agent tells you about the approval modes one time:

- At the end of a first `tether setup`, the wizard prints a paragraph about the modes.
- At a start, the gateway sends the message "🧭 Approval modes" to your private chat. When the
  send fails, or before you pair, the next start tries again.
- The first `tether chat` prints
  `Mode: auto. A command runs with no question, and a check model blocks a dangerous command that you did not ask for. Send /mode guarded to turn the approval prompts on.`
  With `approvals.mode: off`, the line says that no check runs.

An install that got these texts from an older version gets one more message, one time. It starts
with "🧭 **Full mode is now auto mode**". It tells you that a protected path no longer gives a card
each time.

After the gateway sends its message, neither the gateway nor the CLI shows a text again. After the
CLI prints its line, the gateway still sends its message to your private chat. When you have no
private chat on Telegram, the line is the only notice. The dashboard shows no notice.

### The check model of auto mode

In an `auto` chat, a check model takes your place for a command that can do harm. It makes
one call on the default fallback chain, with the time limit `approvals.smart_timeout_s`.

The gate sorts each matched command of an `auto` chat into one of three groups:

| Group | Commands | Result |
|---|---|---|
| The core | A write to `config.yaml`, `.env`, `state.db`, `snapshots/`, `scripts/`, `backups/`, `checkpoints/`, `update/`, or `cache/mcp-tools/` of the data folder. A write to `~/.ssh/`, a shell start file, a start folder, or a credential folder. Each use of `state.db` or `snapshots/` that is not a plain print. A shell read of `.env` that is not a plain print, for example `cat ~/.tether/.env > x`. A script that names one of these paths. Inline code such as `python3 -c` that names a protected path. A command that the gate cannot read. After outside content in the turn, a shell write to `skills/` or to a memory file, and a print of `state.db`, `snapshots/`, or `.env`. | The gate asks you. |
| A check case | A write to `skills/` or to a memory file with a shell command. An `execute_code` script that names only `skills/` or a memory file, with no parent folder such as `..` in its text. A plain print of `state.db`, `snapshots/`, or `.env`. A dangerous command that is hard to undo, for example `rm -rf build` or `find . -delete`. A program that reads content with the data folder as a word, for example `grep -ra x ~/.tether`. A pipe of decoded data into a shell. After outside content in the turn, each script start. | The check model decides. |
| A script start | A command that matches only a rule for inline code, such as `python3 -u -c`, `bash -c`, or a heredoc script, or for `execute_code`. | The command runs when the turn read no outside content. |

A plain print shows its output only in the chat. It uses only programs that print or filter a
text, it writes no file, and it has no substitution. Each program comes from `/bin`, `/usr/bin`, or
your `PATH`. So `cat ~/.tether/state.db > x` asks you, and
so does `cat ~/.tether/state.db | curl -T - …`. A command that gives only a fact about `state.db`,
for example `ls -l` or `grep -c`, always goes to the check model.

Outside content is the result of `web_fetch`, `web_search`, a browser tool, an MCP tool, a
subagent that read outside content, or another outside tool. It is also the output of `curl`,
`wget`, `lynx`, `w3m`, `links`, `aria2c`, `http`, `https`, `xh`, `nc`, `ncat`, `socat`, or
`gh api` in `terminal`. A `terminal` command that names a spill file with outside content counts
too. A path after `$HOME` or `$TETHER_HOME`, a glob such as `cache/spill/*`, and a path after `=`,
for example `if=<path>`, also count. An `execute_code` script that names a network module
or an outside tool counts for its own check. After outside content in the turn, a shell write
to a skill or to a memory file is a core hit, also in a `guarded` chat. An `execute_code`
script that names `skills/` or a memory file is also a core hit, also for a read. The card has
only ✅ Once and ❌ Deny. Outside content of an earlier chat turn does not count. A continuation
after a usage limit keeps the outside content of the run. A turn that continues after a restart
keeps the outside content of the turn that the restart cut. A continuation turn of a goal counts
the outside content of each turn since you set the goal.

In a `guarded` chat, an earlier ✅ Session answer covers no inline script of a shell command after
outside content. The card then has only ✅ Once and ❌ Deny.

The check model gets your last 10 messages of the chat (each cut to 2000 characters), the
earlier blocked commands, the work folder, the tool, the matched rules, and the command. It
gets no text of the agent and no tool result. A message that you send while a turn runs, the
instruction of a skill command, and a goal count as your words. These texts do not count:

- a message of a group member
- the text of a skill or of an attached document
- the copied messages when you copy a cron run, a subagent run, or a chat of a user who is not
  an owner

The earlier blocked commands stay in the input until your next message, so "yes, run both" can
permit more than one of them.

- `ALLOW`: the command runs. You get no message.
- `BLOCK`: the command does not run. The agent gets the reason and goes on with the other
  steps. You get one silent message:

  ```text
  🚫 **Auto mode blocked a command**
  > Reason: <reason>
  `<the command>`
  _The agent goes on with the other steps. To permit this command, send a message that names it._
  ```

- No answer (a timeout, a provider error, or a bad answer such as `ALLOW or BLOCK`): this counts
  as a block. A command
  or a script with more than `approvals.smart_script_max_chars` characters is also a block,
  with no call.
- A second try of a blocked command gets the same block with no new call, until you send a
  new message. A new `/goal` counts as a new message.
- After 3 blocks in a row, or 10 blocks since your last message, the next block is a card
  with ✅ Once and ❌ Deny. After ❌ Deny or no answer, each later check case is a block until
  you send a new message.
- You get at most 3 block messages between two of your messages. `/approvals log` shows each
  decision with its reason.
- A subagent uses the same check with your words. It never sends a card. For a step that
  needs a card, it gets a block and reports the step to the parent agent.
- A cron run and a request of a group member do not use the check model. With
  `approvals.mode: off`, there is no check and no core card.

Known limits:

- The check is one layer. It is not a boundary. A model can allow a command that you did not
  ask for. Anthropic publishes a miss rate of 17% for the classifier of the auto mode of
  Claude Code. For this reason, the core does not depend on a model.
- A forwarded message, a pasted web text, or a voice transcript in your message counts as
  your words.
- Each check call sends your last messages of the chat to the default provider.
- When the check provider is down, the check blocks each check case, also each inline script
  after outside content. Send a new message, tap ✅ Once on the card, or send
  `/mode guarded`.

See the
[full rules](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#the-check-model-of-auto-mode).

### Cron runs

No user is present in a cron run. `approvals.cron_mode` sets the result for a dangerous command in
a cron run:

- `deny` (default): the gate refuses the command.
- `approve`: the command runs.

Two cases come first. When `approvals.mode` is `off`, the command runs. When each matched rule
has a grant, the command runs. A child agent of a cron job follows the same rules.
A cron run always blocks a human-only command and a command that the gate cannot read, also with
`approve`. It also blocks an MCP `write` or `send` call under `deny`.
A cron run never takes the mode that `/mode` stored for its chat.

With `deny`, a cron run blocks each spelling of inline code, for example `python3 - <<EOF`, and a
shell read of `~/.tether/.env`. The agent can put the code in a file in one call and run the file
in the next call. It can read `.env` with `read_file`.

A cron run also blocks these sends, also with `approve`:

- An MCP `send` call with a scan finding. See [Outbound scan](#outbound-scan).
- A send that `model_guard` holds. See [model_guard and draft-only jobs](#model_guard-and-draft-only-jobs).
- Each MCP write and send of a job with `draft_only`. A draft tool runs only after you gave
  ✅ Always for it.

### Scripts of execute_code

Each `execute_code` script needs an approval for the rule `execute_code`, with the description
`run a Python script on the host`.

- In an `auto` chat, stored or default, a script runs with no question, with two exceptions. A
  script that names a core path asks. A script that names only `skills/` or a memory file, or
  that has a literal match of a check rule, goes to the check model. After outside content in
  the turn, each script goes to the check model, and a script that names `skills/` or a memory
  file asks. In a `guarded` chat with `smart`, the judge reviews a new script first. In
  manual mode, each new script asks. A `session` answer covers only the same script bytes.
- In each other chat, a script with a literal dangerous command or a protected path asks each
  time. The question names the rule, for example `run a Python script on the host (recursive delete)`.
- A script that names a protected path in plain text, also in a comment, asks each time. In an
  `auto` chat, this is true only for a core path. The script has no `session` answer, and it
  never goes to the judge. The question says
  `run a Python script on the host (the script names the protected path <path>)`.
- The rules on the text of a script are advice, because a script can build a path while it runs.
- A script has no `always` answer.
- In smart mode, the judge reads the full script when it has at most
  `approvals.smart_script_max_chars` characters (default 8000). A longer script goes to you
  with no judge.
- In a cron run, each script follows `approvals.cron_mode`, with or without a literal match. With
  `deny`, the gate refuses the script. The refusal says to move the code to a cron script, or to
  set `approvals.cron_mode: approve`. With `approve`, the script runs.
- A script with a literal match of a protected path never goes to the judge. In a `guarded` chat,
  the gate asks you.
- A script can call only the tools of `code_execution.callable`: `core` (the default) or
  `all`. `all` adds `view_image` and the MCP tools of the session. See
  [Tools](Tools#code-execution).
- Each tool call of a script goes through the same checks as a call from the model. Only
  one call that can ask you runs at a time, so you get at most one question at a time.
- After you deny a question of a script, or after the question times out, each later call
  of that script that would ask fails with no question.
- After a tool call of a script reads outside content, or when the text of the script names a
  network module such as `requests`, the model gets the output of the script as untrusted
  content. The memory writes of the turn then wait for you. See
  [Untrusted content](#untrusted-content).

### Protected paths and the judge

A protected-path rule never goes to the smart judge. In a `guarded` chat, the gate asks you. In
an `auto` chat, a hit on the core asks you, and each other protected-path hit goes to the check
model. Only `approvals.mode: off` skips the question and the check. A protected-path rule has no
`always` answer.

### Member turns

An approval request from a member turn reads no stored `always` or `session` answer. It saves
none. Only an owner can answer it. Refer to [Owners and members](#owners-and-members). A
human-only request of a member turn is blocked. The smart judge skips a member request unless
`approvals.smart_members` lists the Telegram user id of the member.

### The /approvals command

`/approvals` is an owner-only command. It lists the `always` answers that the gate stores. Each row
shows the rule, the date, and a short code. A row of a command also shows a short preview of the
command and its workdir. A group chat shows no preview and no workdir. The list shows the newest 20
rows. On Telegram, each of these rows has a **Remove N** button. After a remove, the message shows
the rows that are left. With 2 or more rows, a **🗑 Remove all** button removes all answers in
the list. The bot asks first. In the CLI, send `/approvals remove <number> <code>` or
`/approvals remove all <list code>`. The gate asks again for each rule after you remove its
answer. A remove in the CLI does not clear a `session` answer in the gateway. That answer ends
with its session. If the list changed, the command removes nothing and shows the current list. It
tells you when the answer is already removed, for example after a double tap.

### Approval log

The gate writes a row to the `approval_log` table for each decision on a request that matched a
rule, and for each MCP call that is not a read. A row shows the time, the decision, the source, the
answer, the rule, a redacted preview of at most 300 characters, and a reason. The reason is the
line of the check model. In `/approvals log`, a row with a reason shows it on the same line, cut
to 120 characters. The sources of an `auto` chat are `mode-auto`, `mode-default`, `auto-check`,
`auto-block`, `auto-noanswer`, and `child`. A row of an older version has `mode-full`. A command
with no match writes no row. A failed write never changes a decision.

- `/approvals log` shows the last 15 decisions of this chat or topic.
- `/approvals log all` shows the last 15 decisions of all chats. It works only in the CLI and in a
  private chat.
- In a group, `/approvals log` shows no command and no reason, because each member can read it.
- `approvals.log_retention_days` (default `180`) sets the age at which the gateway deletes a row.
  `0` keeps all rows.

See the [full rules](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#approval-log).

### Your answer

The gate waits `approvals.timeout_s` seconds for your answer. The default is 600 seconds. No answer
is a denial.

| Answer | Effect |
|---|---|
| `once` | Permits this command only. |
| `session` | Permits the same rule for the rest of the session. After outside content in the turn, it covers no inline script of a shell command. |
| `always` | Permits the same rule for the same command from now on. The row binds the command, the workdir, and the programs. The program saves it in `state.db`. |
| `deny` | Refuses the command. The model gets `BLOCKED by user: <pattern name>` and an instruction to stop and wait for you. |

Some commands do not have all answers:

- A protected path rule and an `execute_code` script have no `always` answer. A protected path
  rule reads only the `session` answers. An `Always` row that an older version saved does not
  permit it.
- A command has no `always` answer when the gate could not read it, when a program did not
  resolve, when the command has run-time text such as `$VAR`, or when the command changes `PATH`.
  A command with a credential in it has only `once` and `deny`.
- A human-only request has only `once` and `deny`.
- A grant covers one rule. A grant for a protected path does not cover another dangerous rule
  in the same command.
- A command that names `state.db` has only `once` and `deny`. It asks each time. In an `auto`
  chat, a plain print of `state.db` or `snapshots/` goes to the check model, but not after outside
  content in the turn.
  A program that reads content with the data folder as a word also counts as a use of
  `state.db`.
- A shell read of `~/.tether/.env` has no `always` answer. A read that is not a plain print, for
  example `base64 ~/.tether/.env`, and each read after outside content have only `once` and `deny`.
- Only an owner can answer. See [Owners and members](#owners-and-members).

### What you see in the CLI

```
⚠ Approval needed
  <summary>
  Flagged: <pattern name>
  <the command>
[o]nce / [s]ession / [a]lways / [d]eny:
```

The summary is the `description` that the agent gives with the command. With no `description`,
the CLI shows the pattern name and one line of the command. A human-only request has the first
line `🔒 Human-only action` and the choices `[o]nce / [d]eny`. An MCP `send` call has the first
line `📤 Send on your behalf?`.

When a child agent asks, the question also shows `(from subagent N)`. Ctrl-D is a denial.

A permission request of a coding agent has no `always` answer. The prompt is
`[o]nce / [s]ession / [d]eny:`. A request with no session answer shows `[o]nce / [d]eny:`.
See [Coding agents](#coding-agents).

Some prompts have their own choices:

- A pin prompt shows `[p] allow this program  [d] deny: `.
- The script card of a cron job shows `[a] allow this script  [d] deny: `.
- The card that removes the draft-only limit of a job shows `[a] allow  [d] deny: `.
- The target card of a cron job shows the same choices.

When a pin prompt has two paths, the second path comes after the line
`It runs with this interpreter:`. Its sha256 follows on the next line.

The command shows each control or format character as a mark, for example `<U+202E>`. A line
break and a tab stay. Such a character can hide a part of the command or change its order on the
screen.

### What you see in Telegram

The bot sends a message with the title **Approval needed**, a short summary when the agent gives
one, the reason for the flag, and the command. The message has four buttons:

- First row: ❌ Deny
- Second row: ✅ Once, ✅ Session, ✅ Always

❌ Deny is alone on the first row. The allow buttons share the second row.

The first line of the message shows the kind of request:

- **🛡 Approval needed** for a dangerous command, a script, or an MCP `write` call.
- **🔒 Human-only action** for a human-only request. The flagged line adds "No mode, grant, or
  judge can approve this. Tap each time." The keyboard has two buttons: ❌ Deny and ✅ Once.
- **📤 Send on your behalf?** for an MCP `send` call. The keyboard has ❌ Deny and ✅ Once.

When the match is inside a wrapper, the flagged line names it, for example
`recursive delete (inside sudo)`. A prompt for an MCP call shows one `key: value` line for each
argument.

A permission request of a coding agent has three buttons: ❌ Deny, ✅ Once, and ✅ Session. A
request with no session answer has two buttons: ❌ Deny and ✅ Once. A command with no `always`
answer has no ✅ Always button.

After your answer or after the timeout, the bot edits the message. It shows the result, for
example "✅ **Approval allowed** · this session", the summary, and the command in a closed quote.
Tap the quote to see the full command. Like the CLI, the message shows each control or format
character of the command as a mark. A link in the message gets no preview.

When Telegram cuts the text, the bot first sends the full text as the file `script.txt` or
`command.txt`. The card then has the line `The card shows a part. The full text is in the file above.`
In a group or a topic, the card, the file, and the result show `«NAME»` or `[secret]` in place
of a secret value. The scan also masks a card number, an IBAN, and a phone number. A private
chat, a chat of `outbound.private_chats`, and `outbound.scan: false` show the exact text. The
file stays in the chat. When the bot cannot send the file, the gate blocks the request.

You can also answer with a typed command:

- `/approve` permits the oldest pending command once.
- `/approve session` or `/approve always` gives a wider scope.
- `/deny` refuses the oldest pending command.
- Add `all` to answer all pending commands, for example `/approve all` or `/deny all`.
- A pin prompt, a prompt of a command with a handle, a script card of a cron job, the card
  that removes the draft-only limit of a job, and the target card of a cron job need a tap on
  the card. `/approve` and
  `/approve all` leave them open, and the reply ends with
  `1 request still waits for a tap on its card.` `/deny` still closes them.
- `/approve` and `/deny` answer only the approvals of the same topic.

These commands also work while a turn waits for the answer.

On a coding agent request, `/approve always` gives `session`. When the request has no session
answer, it gives `once`.

### MCP tool classes

Each MCP tool has a class. The gate reads the class from the tool name and the hints of the
server.

| Class | Check |
|---|---|
| `read` | The call runs. The gate writes no log row. A draft-only job blocks a tool that takes a URL and a tool that is `read` only from the hint of its server. |
| `write` | The gate asks. ✅ Once, ✅ Session, and ✅ Always are possible. |
| `send` | The gate asks each time, with ❌ Deny and ✅ Once. The header is "📤 Send on your behalf?". |
| `human-only` | You tap ✅ Once each time. See [Human-only actions](#human-only-actions). |

- `mcp.servers.<name>.tools.include` and `tools.exclude` hide tools from the model. An exclude
  wins over an include.
- `tools.class` sets the class of one tool to `read`, `write`, or `send`. It cannot change a
  human-only tool.
- `approvals.human_only` can raise a tool with the entry `mcp:<server>.<tool>`.
- `/reload-mcp`, `tether doctor`, and the System page of the dashboard list each tool that has
  the class `read` only from the hint of its server. Set `write` or `send` for a tool in
  `tools.class` to change it.
- In a draft-only job, a `read` tool that takes a URL is blocked. A tool that is `read` only from
  the hint of its server is blocked too. `approvals.mode: off` does not lift the block. To allow
  the tool, give it the value `read` in `tools.class`, then send `/reload-mcp`.
- The gate has no smart judge for MCP calls. A call that is not `read` fails when no gate is
  present.
- A `write`, `send`, or `human-only` call is never sent again after a broken connection. The model
  gets "The mcp_<server>_<tool> call may have run. Do not send it again."

See the [classifier rules and the grant key](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#mcp-tool-classes).

## Coding agents

The `acp_delegate` tool gives a coding task to an external coding agent, for example Claude
Code or Codex. The coding agent runs as an adapter process on the host, as the same user as
Tether Agent. Only a chat session can call the tool. A cron job and a child agent cannot call
it. Refer to [Tools](Tools#coding-agents).

### Approvals of a coding agent

Each permission request of the coding agent comes to you as an approval message.
`approvals.mode`, smart mode, and `approvals.cron_mode` do not apply. Also with
`approvals.mode: off`, Tether Agent asks you. Three rules of the approval gate apply to a
request of any kind that has a command:

- A command of the hardline list is refused with no question. The progress line shows
  `hardline: <description>`. An earlier `session` answer cannot permit it.
- A human-only command, for example `gh auth login` or `passwd`, gets the card
  **🔒 Human-only action**. It asks each time, has no session answer, and is blocked in a cron
  run and in a member turn.
- A command that matches a dangerous rule asks each time and has no session answer. The
  message names the rule,
  for example `claude wants to run a command (dangerous: recursive delete)`.

A coding agent can send its command as a list of words. The card shows the words joined with
spaces. The checks read each word as one shell word, because that is the form that runs. The
dangerous rules and the hardline list also read the joined text. For example, the list
`["bash","-lc","git add -A"]` in a repository with an untracked `.env` gets the human-only card
for a staged credential file.

| Answer | Effect |
|---|---|
| `once` | Permits this request only. |
| `session` | Permits the same kind of action in the same ACP session. For a command, the rule also holds the program name. The card says what `Session` permits, for example `Session permits each later file edit of <agent> in <folder>.` |
| `deny` | Refuses the action. |

There is no `always` answer. Tether Agent never selects an "always" option of the coding agent,
so the agent does not write a durable rule into its own settings.

These rules apply to `session`:

- For a request that is not a command, `session` permits each later request of that kind in the same
  ACP session. Examples are an edit, a read, a search, and a fetch. A path outside the work folder
  still asks.
- For a command, `session` on `go test ./...` also permits `go build`, but not `rm`.
- `session` on `rm notes.txt` also permits `rm old.txt`, but `rm -r build` asks.
- `/new`, `/reset`, and `/delete` remove the `session` answers.

These requests have no session answer. They ask each time:

- a human-only command
- a compound command: a command with `&`, `|`, `;`, `$(`, a backtick, `<`, `>`, or a new line
- a wrapper program, for example `sudo`, `env`, `bash`, `xargs`, `nohup`, or `timeout`
- a program name with shell syntax, for example a quoted name or `$SHELL`
- a program word with a `/`, for example `./ls` or `/usr/bin/go`
- a command that starts with a `NAME=value` word, for example `LD_PRELOAD=...` or `PATH=...`
- a command request with no command text
- a request with the note `(the command could not be read)`
- a request to leave plan mode
- a command that matches a dangerous rule, for example `rm -r build`

No answer in `approvals.timeout_s` refuses the action. `/stop` cancels the open requests. A canceled request shows "No answer · the turn stopped". The
[security model](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#coding-agents-acp)
gives the full list of wrapper programs.

### The limits of a coding agent

- **The preset sets what the agent asks.** `acp.agents.<name>.permission_preset` sets the mode
  of the coding agent. From strict to loose, the presets are `all`, `risky`, `auto`, and
  `folder`. With `folder`, the agent asks for nothing. The model can choose a stricter preset,
  but not a looser one. When the agent reports another mode after the change, and that mode is
  not stricter, the task does not start.
- **The work folder is not a sandbox.** The task must use a folder inside
  `acp.workdir_allowlist`. An empty allowlist refuses each call. The coding agent itself can
  still write outside the folder.
- **The adapter gets no secrets.** The adapter process gets the child environment, so the
  coding agent uses the login of the host user. Tether Agent never reads, stores, or sends a
  login token of the coding agent.
- **A process can stay alive.** A stop ends the process group of the adapter. A program that
  the coding agent starts with `setsid` leaves the group. Under `tether chat` with no systemd,
  such a program can stay alive after Tether Agent stops.

## Protected paths

The file tools (`write_file`, `patch`, and `skill_manage`) refuse to write to these paths. The
approval gate treats a shell write to them as dangerous.

- `~/.ssh/`
- `~/.tether/.env`
- `~/.tether/config.yaml`
- `~/.tether/state.db`, with its `-wal` and `-shm` files, and `state.db.lock`
- `~/.tether/memory/rules.md`, `~/.tether/memory/memory.md`, and `~/.tether/memory/user_profile.md`
  (only the `memory` tool writes them)
- `~/.tether/skills/` (only `skill_manage` can write there)
- `~/.tether/scripts/` (the file tools cannot write there; a shell write asks you)
- `~/.tether/backups/`
- `~/.tether/snapshots/`, `~/.tether/checkpoints/`, `~/.tether/update/`, and
  `~/.tether/cache/mcp-tools/`
- the shell start files, the tool credential files, and the credential folders in the home
  folder, for example `~/.bashrc`, `~/.bash_aliases`, `~/.gitconfig`, `~/.aws/`, and `~/.gnupg/`

The [security model](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#protected-paths)
gives the full list.

The file tools resolve `..` and symbolic links before the check. A link that points to a protected
path is refused. The check ignores case. For example, `~/.SSH/authorized_keys` is refused.

Each command that names `~/.tether/snapshots/` asks, also a read. In an `auto` chat, a plain
print of it goes to the check model.
This also applies when a variable or a `cd` hides the folder.

The gate resolves each path word of a command that it can read, also a relative path after a
`cd` and a symbolic link. In the data folder, each program asks unless it only reads, for
example `cat`, `grep`, or `ls`. A run of a script file of `skills/` or `scripts/` does not ask.
An extract in the data folder also asks, for example `cd ~/.tether && tar xf x.tar`.
A shell read of the content of `~/.tether/.env` is different. In an `auto` chat, a plain print goes
to the check model, and each other read asks. After outside content in the turn, a plain print asks
too. In a guarded chat, it asks. `read_file` of the file
needs no answer, and it shows the names with masked values.
For a home path, a writer program asks, for example `cp`, `rm`, `sed -i`, `vim`, `patch`,
`touch`, or `sort -o`. A file that a command writes asks for each protected path, for example
the output file of `strace -o` or a file that a `sed` or `awk` script writes. A relative word
with an unknown folder asks when it has the name of a protected file of the data folder. The
folder is not known, for example, behind `env -C`, `sudo -D`, `su -`, `chroot`, or
`docker exec -w`. In a cron run, a hit blocks the command unless
`approvals.cron_mode` is `approve`. See the
[lists](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#shell-commands).

A command can hide a folder of `~/.tether` behind a variable or behind a `cd` that the gate
cannot resolve. An example is `cd "$DIR" && python3 scripts/gen.py`. A variable with a literal
value at the start of the command, such as `S=~/.tether/scripts; bash $S/job.sh`, hides nothing. This applies to a path
below `scripts`, `skills`, `backups`, `update`, `checkpoints`, or `cache/mcp-tools`, and to
`snapshots`. Such a path gets the same result as a path that the gate can resolve. So a
program that only reads asks for `snapshots`, but not for the other folders. **A cron job with
such a command is blocked** with the default `approvals.cron_mode: deny`. Write the folder as a
literal path in the `cd`, or set `cron_mode: approve`. The rule also reads the files that `curl`
or `wget` writes or sends, for example `curl -T`.

A `cp` or an `install` that copies a file out of the data folder is a read, so it does not ask.
A copy of `state.db`, of `snapshots/`, of `.env`, of `config.yaml`, of `backups/`, of
`checkpoints/`, or of the data folder still asks. A glob word such as
`*/node_modules/*` is a hit only when each of its elements can match the path of a protected
file. A folder part with `$`, a backtick, or `..` fits each folder.

Each command that names `state.db` is dangerous, also a read. Its description is
`use of the Tether Agent database`. Such a command asks each time. In an `auto` chat, a plain
print such as `grep x ~/.tether/state.db` goes to the check model. It asks when the output goes to
a file or to a program that does more than print or filter, and after outside content in the turn.
A recursive read of `~/.tether`,
for example `grep -ra token ~/.tether`, is also a use of the database. It goes to the check
model in an `auto` chat, and it asks in a guarded chat. For the full result of a background
delegation, the agent reads the result file in `cache/spill/`, not `state.db`.

`view_image` and `transcribe_audio` send the bytes of a file to a backend of the config: the
vision provider, or the speech-to-text backend. So they also refuse to read a protected path.
The error is
`<path> is a protected path. The tool does not send it to the provider.`

Tether Agent scans each entry of `rules.md`, `memory.md`, and `user_profile.md` when it builds the prompt.
A blocked entry becomes a `[BLOCKED m-<id>: …]` line. Run `tether doctor` to see the blocked
entries. The `memory` tool shows the same line in its `read` and `search` results, also for an
entry of a note. The agent can remove such an entry by its ID. `read_file` of a note file shows
the raw text.

A memory write in a turn that read outside content waits for you: a web page, a browser page,
an MCP tool, or the result of a background subagent. A network program in `terminal` does not
hold a write. You get a card with ❌ Drop and ✅ Save. After 24 hours with no answer, the text
goes to the note `held-memory`, which the agent never reads. Send `/memory held` to see the
held writes. A review write to the user profile needs the exact words of the owner, and only
your own words in a chat turn can add an owner rule.
A move of a memory tidy from a note into a memory file always waits for you. The card shows
the full entry. After 24 hours with no answer, such a move is dropped, and the entry stays in
the note. The same is true when a tidy adds an entry to `memory.md`, or puts a word there that no
entry of the file has. A cron job that read outside content cannot write memory or change a skill. For this
rule, a network program in `terminal` also counts.

## Secrets

### The .env file

- Keep your secrets in `~/.tether/.env`. The config refers to them with `${NAME}`.
- Set the file mode to 0600. The program does not start when the group or other users have any
  permission on the file.
- A variable in the process environment overrides the same name in `.env`.
- A bound secret takes its value from `.env` only. `.env.lock` in the data folder is a protected
  path.

### Child processes get no secrets

These child processes get an environment with no secrets:

- `terminal`
- `execute_code`
- cron scripts
- MCP stdio servers
- media commands
- goal gates
- ACP adapter processes (`acp_delegate`)

A name is a secret when one of these is true:

- `.env` has the name.
- The name ends in `_KEY`, `_TOKEN`, or `_SECRET`.
- The name contains `PASSWORD`.

These names pass through to the child:

- the names in `terminal.env_passthrough`
- the `env` block of an MCP server, for that server only
- the `env` block of an ACP agent entry (`acp.agents.<name>.env`), for that adapter only. A
  secret name in this block is a config error.

A skill cannot pass a name. The `required_environment_variables` of a skill only give a
status: `passed`, `not passed: add it to terminal.env_passthrough in config.yaml`, or
`not set`. To give a secret to a skill, bind it in `exec_secrets`.

### Bound secrets

A bound secret goes only to the commands that you name:

```yaml
exec_secrets:
  PYPI_TOKEN:
    commands: ["twine upload", "uv publish"]
```

A name in both `exec_secrets` and `terminal.env_passthrough` is a config error. Use
`terminal.env_passthrough` only for a name that each command needs.

The redactor masks the raw value in the tool output, but not an encoded form of it. A process of
the same user can read the environment of a running command. The gate has a rule for the common
forms of this read.

A bound secret goes only to a command text that is one simple command. The secret goes to the
whole shell, so a second part of the text could read it. Only fixed wrappers can come before the
bound command: `timeout`, `nice`, `nohup`, `stdbuf`, `setsid`, `ionice`, `taskset`, `chrt`,
`flock` with a program, `time`, and `env` with a program and no option. The command words can
name the variable, for example `twine upload -p "$PYPI_TOKEN" dist/*`.

These commands get no secret:

- two or more commands, for example `cd dist && twine upload *` or
  `twine upload dist/* | tail -n 20`
- a subshell, a group, a loop, a function, or a command substitution
- an assignment before the command
- another wrapper, for example `bash -c`, `sh`, `eval`, or `xargs`
- a redirect to `/dev/tcp/` or `/dev/udp/`, because that output goes to the network
- a redirect target that the shell builds at run time, for example `> "$LOG"`
- a here-document or a here-string with an expansion

A command that does not match still runs, but it gets no secret. The result ends with a line
such as `[PYPI_TOKEN was not given: "curl" is not a bound command]`. To run more than one
command with a secret, put the commands in a script. Bind the absolute path of the script, and
run the script by that path. The script needs a `#!` line and the exec bit (`chmod +x`).
`bash <script>` gets no secret. See the
[reasons](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#the-match-rule).

The first use of a secret with a program asks `🔑 Give PYPI_TOKEN to this program?` The prompt
shows the real path and the hash of the program, and of its `#!` interpreter when the interpreter
has no pin. One answer pins each path that the prompt shows. The prompt needs a tap: `/approve`
does not answer it. Tap ✅ Allow this program to save the pin. A new path or a new hash asks
again. A cron run with no pin gets no secret. In a group, the prompt goes to your private chat.

A credential that a command prints becomes a session handle, for example `$TMP_SECRET_1`. A later
command can use the handle. A handle lives in memory only, and it ends with the session or a
restart. After outside content in the turn, a command with a handle asks first.

When a bound secret has no value, the agent calls `request_secret`. You get the card
`🔑 Secret needed: PYPI_TOKEN` in a private chat. Reply with the value. The bot deletes your reply
and saves the value to `.env`. The model never sees your reply.

- While a card waits, a value that starts with `/` goes to the card, unless it is a known command.
- The bot deletes an edit of your reply. The edit never reaches the agent.
- The CLI reads the value with no echo. When the read stops, it prints
  `The secret read stopped. Press Enter to continue.`

These commands work in a private chat:

- `/secrets` lists each bound name, its state, and its pins.
- `/secrets set NAME` saves a new value.
- `/secrets unpin NAME` deletes the pins of a name.
- `/secrets unpin NAME PATH` deletes one pin. PATH is the rest of the line.

After a failed command that got a secret, a clear auth failure (a 401, or a 403 with an auth
word) marks the secret. The mark shows in `/secrets` and in `tether doctor`.

### Redaction

The redactor masks API keys, tokens, and credentials in the logs, in tool output, in error text,
and in the text that goes to the model.

- A token of fewer than 18 characters becomes `***`.
- A longer token keeps its first 6 and its last 4 characters.
- The redactor masks the password in an `http` or `https` URL, the value of `Authorization: Basic`,
  and the values of `--password` and `--token`. These values become `***`.
- The redactor also masks the exact values from `.env` and the values of the secret names in the
  process environment. It ignores values of fewer than 8 characters. This rule also covers each
  provider key.
- An exact value becomes its label, for example `«PYPI_TOKEN»`. A `read_file` of `.env` shows
  `PYPI_TOKEN=«PYPI_TOKEN»`.
- The redactor masks OpenCode Console keys (`oc_sk_…`), also a key that is not in `.env`.

### Backups

`tether backup` writes one archive with the mode 0600. These rules keep the secrets out of it:

- The archive never contains `.env` or `.history`.
- A literal key in `providers.<name>.api_key`, `telegram.bot_token`, an MCP `env` or
  `headers` block, or an `acp.agents.<name>.env` block becomes a `${NAME}` reference.
- The backup masks each known secret value of 8 or more characters in the messages, the stored
  reasoning, the memory files and the memory notes, the skills, and the scripts.
- `tether backup` names each secret that is too short for the mask, with the line
  `Warning: 1 secret is shorter than 8 characters and is not masked: <name>.` It does not mask
  an encoded form of a secret, for example base64.
- `tether restore` lists the variables that `.env` must contain. The list has each `${NAME}` of
  `config.yaml`, and the key env of each preset entry with no `api_key`.
- The automatic snapshots in `~/.tether/snapshots/` are copies of `state.db` with no masks.
  They have the mode 0600. `tether backup` does not include them.

Refer to [Running as a Service](Running-as-a-Service#back-up).

## Outbound scan

The scan masks secrets, card numbers, IBANs, and phone numbers in a send to a target that is not
private. A private target is the CLI, `local`, the private chat of an owner, and each chat id in
`outbound.private_chats`. The scan covers chat answers, the files of an answer, cron deliveries,
and MCP `send` calls.

The detectors give these labels:

- a secret: `[secret]`, or `«NAME»`
- a card number: `[card ••••1111]`
- an IBAN: `[IBAN GB82••••5432]`
- a phone number: `[phone +94•••••4567]`

On a match, the send is masked. You get a note in your private chat, for example
`🛡️ I masked 2 items in my answer in "Home ops":`. The button `✅ Post the full answer there`
posts the original. When the scan held only a file, the button sends only the files. An MCP send
with a finding asks with the button `✅ Send redacted`. In a cron run, the gate blocks the send.
`outbound.scan: false` turns the scan off.

The scan reads the content of a text-like file (a text extension, or a text head), also above
1 MB. It reads at most 50 MB, because Telegram refuses a larger upload. A secret after the
first 50 MB is not found. A file that is not text-like gets the scan of its name only.

## model_guard and draft-only jobs

`model_guard` checks a cron send after the run read outside content. The send is a delivery to a
target that is not private, or an MCP send that `approvals.cron_mode: approve` allows.
`outbound.guard: false` turns it off. `outbound.guard_provider` names the provider entry. The
guard gets only facts: the job name and purpose, the sources, the tool counts, and the kinds of
findings. It never gets the answer text. An answer that is not `allow`, an error, or a timeout is
a hold.

A held delivery waits in `held_sends` for 24 h. You get the card `⏸️ Held: job "<name>"` with the
buttons ❌ Drop and ✅ Send.

A job with `draft_only` can read and write drafts, but it cannot send and cannot fetch a URL. The
run has no `terminal`, `execute_code`, `web_fetch`, browser tools, `delegate_task`, or
`acp_delegate`, and `view_image` reads only a local file. MCP read tools run, except a tool that
takes a URL and a tool that is `read` only from the hint of its server. A draft tool runs only
after you gave ✅ Always for it in a chat. A draft tool has a
draft verb and the noun `draft`. Each other MCP write and send call is blocked. When the agent
removes the draft-only limit of a job, you get a card. When the agent sets a delivery target in
another chat, you also get a card. A draft-only job delivers only to a private chat or
`local`. See the
[limits](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md#draft-only-jobs).

## Untrusted content

The results of `web_fetch`, `web_search`, the browser tools, and the MCP tools go into an
`untrusted_tool_result` block. The block tells the model to treat the content as data, not as
instructions. A result under 32 characters is not wrapped, except the output of a failed goal
gate and the parts of a cron prompt that come from a run. A forged tag in the content is
changed. An `execute_code` script gets the raw data. When a tool call of the script reads
outside content, the model gets the output of the script in the block. A script whose text
names a network module, for example `urllib` or `requests`, is also marked, and its output goes
into the block. A script that hides the import is not found. The output of a failed goal gate
goes to the model redacted and in the block. The stdout of a cron data script uses the source
`cron data script`. A `read_file` of its spill file `cache/spill/cron_data_script-<id>.txt`
is wrapped too. A second spill file of such a text keeps its source, so it is wrapped too. A
`terminal` command that names such a file marks the turn as a turn that read outside content. The
turn that reports a background delegation has the outside content of its subagents.

## Provider keys

The setup wizard writes each API key to `.env`. The config refers to the key with `${NAME}`, or
it uses the key env of the preset. When a second entry of the same preset gets a different key,
the wizard writes that key as `<NAME>_2`. Refer to [Providers](Providers#api-keys).

These rules protect the keys of the provider entries:

- **A key goes only to its own host.** A preset entry reads the key env of its preset only when
  its `base_url` is the URL of the preset. An entry that moves a preset to another host needs its
  own `api_key`. The quirks of a preset, for example extra headers, also stay on the URL of the
  preset. The routes of the `opencode-zen` and `opencode-go` presets
  add only fixed paths on the same host.
- **No redirect to another host.** The provider clients refuse a redirect to another host, and
  a redirect from `https` to `http`. Set `base_url` to the final URL.
- **Errors carry no key.** The adapter removes the API key from the error text and from the
  error body. It keeps only the first 512 bytes of the body. When a chat shows the error,
  Tether Agent redacts it and shows it as plain text. A group gets only a short cause of a failed
  turn, a goal error, or a cron job that failed with an error. The log has the details. The alerts
  of a failed script job, a time-out, an empty answer, and a usage limit keep their full text.
- **Chat replies carry no detail.** The fallback state in `/new` and `/model` shows only a short
  cause: `HTTP <code>`, `no connection`, or `error`. It never shows the response body or the URL.
- **An entry that is not complete makes no call.** A preset entry with no API key and an entry
  with no `model` are not complete. When `primary` is not complete, the load stops. Another
  entry loads, but its calls fail at once, with no network request. The log names the entry
  and the cause.
- **A custom entry can have no key.** An entry with no preset and no API key is complete. Its
  calls go with no auth header, for example to a local server.
- **The Responses API keeps no copy.** The `responses` adapter sends `store: false`. The
  provider keeps no copy of the conversation.
- **Exports leave out the reasoning.** `tether sessions export` writes no stored reasoning, also
  no encrypted reasoning.

The `openrouter` preset sends the headers `HTTP-Referer` and `X-Title` with the name of Tether
Agent. OpenRouter shows this name on its activity page. The headers hold no data about you.

Each provider call sends `User-Agent: tether-agent/<version>`. Each call to `opencode.ai`
sends the session id in the `x-opencode-session` header, or a new random id for a call with
no session. The compaction call and the goal judge call send the session id of the chat. The
session id holds a time stamp and random hex, with no chat id and no user name.

Some presets also send the session id as a cache key. `openai` and `xai` send it as
`prompt_cache_key`, and `xai` also sends it in the `x-grok-conv-id` header. `openrouter`
sends it as `session_id`, so OpenRouter sends the calls of one session to the same upstream
provider. `moonshot` sends it as `prompt_cache_key`. The compaction call and the goal judge
call send no cache key. With `provider.cache_ttl: off`, no call sends a cache key. The
`x-opencode-session` header stays.

A provider keeps a cache of the start of the prompt, for example the system prompt with the
memory, for its cache time. When Tether Agent sends cache markers, the cache time is 5
minutes. It is 1 hour with `provider.cache_ttl: 1h`, or with `auto` after a gap of 300
seconds or more in a chat. Only `api.anthropic.com` and Claude models on `openrouter` get the
1-hour time. OpenAI, DeepSeek, and Z.AI cache the prompt by themselves, for the time in their
docs. `provider.cache_ttl: off` does not stop this automatic cache. The cache docs of the
providers:

- [Anthropic](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)
- [OpenAI](https://developers.openai.com/api/docs/guides/prompt-caching)
- [xAI](https://docs.grok.com/developers/advanced-api-usage/prompt-caching)
- [OpenRouter](https://openrouter.ai/docs/features/prompt-caching)
- [DeepSeek](https://api-docs.deepseek.com/guides/kv_cache)
- [Moonshot](https://platform.kimi.ai/docs/guide/context-caching)
- [Alibaba](https://www.alibabacloud.com/help/en/model-studio/context-cache)
- [Z.AI](https://docs.z.ai/guides/capabilities/cache)
- [OpenCode](https://opencode.ai/docs/go)

## Telegram access

The bot answers only approved users. You approve a user with a pairing code or with an allow list
in `config.yaml`. Pairing codes are short-lived, and `state.db` keeps only a salted hash of each
code. Refer to [Telegram](Telegram#pairing) for the steps.

### Owners and members

An owner is a user that pairing, `telegram.allowed_users`, `telegram.group_allowed_users`, or
`telegram.allow_all_users` admits. A user that only `telegram.group_allowed_chats` admits is a
member. A member can talk to the bot and run `/help`, `/new`, `/reset`, `/stop`, `/steer`,
`/now`, `/todo`, `/sessions`, and `/usage`. Only an owner can answer an approval. A member
gets `⛔ Only the owner can answer this prompt.` Refer to
[Telegram](Telegram#owners-and-members) for the full rules.

Add each trusted group member to `telegram.group_allowed_users`.

A member turn has less power than an owner turn:

- A member turn can use only the tools of `toolsets.member`, in a shared session and in a member
  session. The default is `[web, ask, todo]`. A member never gets `cronjob` or `delegate_task`. A call of another tool
  gets the refusal `This tool is for the owner only. A member can use these tools: <list>.`
- The system prompt of a member session has no owner memory.
- A member turn starts no background review, so it cannot write the owner memory or the skills.
- In a shared session, a member text does not steer an owner turn. It waits in the queue as its
  own turn. The texts of one member merge into one waiting turn.
- `/approvals` is an owner-only command.

When other people can talk to the bot, set `gateway.media_delivery_strict: true` in `config.yaml`.
A `TETHER_MEDIA_DELIVERY_STRICT` line in `.env` wins over the key, so remove an old line. In the
default mode, the bot can send any local file that is not protected and not in a denied folder.
A prompt injection can make the model name any file.
A protected path is never sent, also from a folder of `gateway.media_allow_dirs`. This rule
covers the credential folders, for example `~/.aws/` and `~/.gnupg/`.

In the gateway, Tether Agent deletes the files in `~/.tether/cache/media/` and
`~/.tether/cache/screenshots/` after `media.cache_retention_days`. The default is 7 days.

## Dashboard

The web dashboard is off by default. When it is on, each request needs a session, also on
loopback. A new device gets a session in one of two ways. You tap Allow in Telegram or on a
signed-in page, or you run `tether dashboard link` in a terminal on the host.

A session is a cookie plus a header. You can end it with Revoke on the Approvals and security
page of the dashboard. You limit the network: use loopback or a VPN address. Set
`dashboard.tls_cert` and `dashboard.tls_key` for HTTPS. See [Dashboard](Dashboard) and the full rules in
[docs/SECURITY.md](https://github.com/dnwandana/tether-agent/blob/main/docs/SECURITY.md).

"Approve all once…" in the tray skips each human-only card, each send card with findings, and
each card that needs a tap, for example a pin card or a script card of a cron job. Answer such
a card on the card. The confirm lists each command as literal text, and the focus starts on
Cancel. An answered card leaves a one-line record in the chat until the gateway restarts. A
stopped turn shows "No answer · the turn stopped".

## The skill guard

The skill guard scans a skill at the install and at each write of `skill_manage`, and it scans
external skills at each load. The loader does not scan a local skill again. When `skills.guard`
is `true`, the gateway scans each local skill in the background, at most one time in 5 minutes.
You then get one message "⚠️ Skill guard" in your private chat. It lists each skill with new
dangerous content and no owner override, and each skill that the guard cannot scan, at most 20.
The skill still loads. `tether restore` prints the
same list. `tether doctor` has a check that scans each local skill. It has 121 threat rules in 12 groups. A
`tether skills install` always scans the skill in strict mode. The agent can never install a skill
itself. Refer to [Skills](Skills#the-skill-guard).

## The low disk notice

When less than 2 GB is free (`doctor.min_free_bytes`), the gateway sends one message to your
private chat. The message has the names and the sizes of the largest folders and files in your
home folder, at most 5 entries over 100 MB. The data folder can also be in the list when it is
not in your home folder. Thus Telegram gets these names.

The gateway masks the secrets in a name, and it never sends the message to a group. On macOS,
the message has no list. While the disk stays low, the message comes again after 7 days. Refer to
[Troubleshooting](Troubleshooting#the-disk-is-almost-full).

## Known limits

- **No sandbox.** Commands run on the host, as the Tether Agent user.
- **The gate cannot see what an MCP server does.** It cannot see the effect of an MCP call. It
  uses the class of the tool name: `read`, `write`, `send`, or `human-only`. A wrong name gives a
  wrong class. A server can also select the class `read` with its hint, and `/reload-mcp` lists
  such tools. Enable only the servers that you trust, and hide tools with `tools.exclude`. See
  [MCP tool classes](#mcp-tool-classes).
- **The browser has no check for private addresses.** `web.block_private_networks` applies to the
  web tools only. A browser page can open a local address, for example the page of a router.
- **One browser profile.** All sessions share the cookies and the logins. `browser_cookies` does
  not return the cookie values.
- **Memory and skills are shared.** All users of the bot use one memory and one skill set. A
  Telegram chat sees only its own sessions and cron jobs in `session_search` and `cronjob`.
- **Scripts can build commands.** Each new `execute_code` script asks in manual mode, but the
  gate cannot see a command that the script builds while it runs. A Python file that `terminal`
  runs gets only the shell rules. The gate does not read a script file that an earlier call wrote.
  When one command writes and runs the file, the gate reads the text. The gate also cannot see a
  path or an import that a script builds while it runs. Only a sandbox closes these limits, and
  Tether Agent has no sandbox.
- **The fallback chain sends the conversation to other providers.** When an entry fails before
  the first byte, the next entry gets the full request. Put only the providers that you trust in
  `agent.fallback`.
- **Cron scripts run with no approval.** A run of a cron script has no approval. You get a card
  with the script text when the agent makes the job, and a job whose script changed pauses. The
  hash covers the script file only, not its interpreter or its modules.
- **Goal gates run with no approval prompt.** You write each gate with `/goal gate add`.
  Tether Agent checks the gate again before each run. A gate that matches a dangerous rule still
  runs. A gate runs the present content of the files that its command names.
  The reply of `/goal gate add` says so, and the agent can change these files.
- **A pin covers only the entry file and its interpreter.** A process can change the file between
  the hash and the run.
- **The raw background log holds a printed value.** The file `cache/spill/bg-<pid>.log` has the
  mode 0600.
- **A bound secret goes only to a command that runs alone.** A pipe to `tail` or a `cd` before
  the command gets no secret. Put the commands in a script, and bind the path of the script.
- **A bound script can pass the value on.** Each command that the script runs gets the value.
- **`git commit -a` can stage a tracked credential file.** The rule `human_only_stage_credential`
  does not cover it.
- **The scan does not cover each send.** It does not cover `curl -d` and other network commands,
  `execute_code` network calls, browser form posts, `web_fetch` URLs, `web_search` queries, an MCP
  `write` call, the content of a file that is not text-like, and the content of a text-like
  file after the first 50 MB. With `code_execution.callable: all`, a script also sees the raw
  MCP results.
- **A network program that is not on the list does not mark a run.** For example, `python
  fetch.py` does not mark the run as a run with outside content, so `model_guard` does not
  check the later send.
- **A draft-only job can still send data to a backend of the config.** `web_search` and the
  media tools send text to that backend. `view_image` and `transcribe_audio` send the bytes of a
  local file that the model selects to the vision provider or to the speech-to-text backend (a
  local program or a remote endpoint). Only a protected path, and a text file for audio, are
  refused. The URL rule for MCP read tools reads only the names of the parameters.
- **A script can add a dashboard session in Auto mode.** A script that writes to state.db in a
  way that the gate cannot see runs with no question. An `auto` mode, stored or default, still
  asks for a write to state.db that the gate can see and for a command that the gate could not
  read. To ask for each dangerous command, set `approvals.chat_mode: guarded`, or send
  `/mode guarded` in the dashboard.
- **The check model of auto mode can be wrong.** It is one layer and not a boundary. A forwarded
  message or a pasted text in your message counts as your words. See
  [The check model of auto mode](#the-check-model-of-auto-mode).
- **A coding agent can write outside its work folder.** Its permission preset sets which actions
  it asks for. See [Coding agents](#coding-agents).

## Recommended settings for a VPS

1. Create a separate user for Tether Agent. Do not use root.
2. Set the mode of `~/.tether/.env` to 0600.
3. Keep `approvals.mode` at `manual` or `smart`.
4. Set `approvals.chat_mode: guarded`.
5. Keep `approvals.cron_mode` at `deny`.
6. Keep `web.block_private_networks` at `true`.
7. Hide the `browser` and `code_execution` toolsets from a channel that you do not fully trust.
8. Set `telegram.allowed_users` to your own user id only.
9. Add each trusted group member to `telegram.group_allowed_users`, not only to
   `telegram.group_allowed_chats`.
10. Set `gateway.media_delivery_strict: true` in `config.yaml` when other users can talk to the bot.
   Make sure that `.env` has no `TETHER_MEDIA_DELIVERY_STRICT=0` line.
11. Enable only the MCP servers that you trust. Hide the tools that the agent does not need with
    `tools.exclude`.
12. Send `/mode read-only` in a group topic that members use. The agent then only reads and
    answers there.
13. Keep `dashboard.enabled: false` when you do not use the dashboard. When it is on, set
    `dashboard.listen` to a loopback or VPN address, and set `dashboard.tls_cert` and
    `dashboard.tls_key` for a VPN address.

```yaml
approvals:
  mode: smart
  chat_mode: guarded
  cron_mode: deny
  timeout_s: 600
  human_only: [git_force_push]
web:
  block_private_networks: true
toolsets:
  telegram: [terminal, file, web, memory, skills, ask, cron]
```
