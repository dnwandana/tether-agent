# Cron

Tether Agent can run jobs on a schedule. A job can run the agent with a prompt, or it can run a
script with no model call. The gateway runs the jobs and sends the results to Telegram.

## Before you start

- Run the gateway. Only `tether gateway` runs the scheduler. See
  [Running as a Service](Running-as-a-Service).
- Set up Telegram, so that the results have a target. See [Telegram](Telegram).

## Create a job

There is no `tether cron` subcommand and no job list in the config. You ask the agent, and the
agent uses the `cronjob` tool.

Example requests:

- "Every day at 9am, summarize the top posts on Hacker News."
- "Every 2 hours, check the disk space on this server and tell me if it is above 80%."
- "Remind me in this topic at 2026-11-01T09:00 to renew the domain."
- "List my cron jobs."
- "Show the last runs of the disk job."
- "Every hour, watch the Go release page with release.sh. When it changes, tell me what is new."
- "Tell me when the status page answers 200 again. Wait one time only."
- "Pause the Hacker News job."
- "Remove the disk job."

The agent always lists the jobs before it changes one. It does not guess job ids.

A job runs in a fresh session with no context from the current chat. The agent writes a prompt
that contains all the information that the job needs.

## Actions

| Action | Effect |
|---|---|
| `create` | Makes a new job. It needs a `schedule` and a `prompt` (or a `script` with `no_agent`). |
| `list` | Shows the jobs. |
| `update` | Changes a job. |
| `pause` | Stops a job until you resume it. |
| `resume` | Starts a paused job again. |
| `remove` | Deletes a job. |
| `run` | Runs a job now. |
| `runs` | Shows the last runs of a job: the status, the delivery, the duration, the cost, and the output. Ask for older runs, and the agent pages back. |

## Job fields

| Field | Effect |
|---|---|
| `prompt` | The full task for the agent. |
| `schedule` | When the job runs. See [Schedule syntax](#schedule-syntax). |
| `name` | A name that you can read. |
| `repeat` | The number of runs. The default is one run for a one-shot job and no limit for a recurring job. In a watch job, only the runs that woke the model count. |
| `deliver` | The target of the result. The agent asks you with a card before it sets a target in another chat. See [Delivery](#delivery). |
| `skills` | Skills that the job loads in order before the prompt. |
| `model` | A `provider` and a `model` for this job. See [Provider and reasoning effort](#provider-and-reasoning-effort). |
| `script` | A script in the `scripts/` folder. See [Script jobs](#script-jobs). When the agent sets it, you get a card with the script text. |
| `no_agent` | `true` runs only the script, with no model call. |
| `draft_only` | `true` makes the job draft-only: it can read and write drafts, but it cannot send or fetch a URL. A web search and a media tool send their input to an outside service. See [Draft-only jobs](#draft-only-jobs). |
| `toolsets` | A smaller list of toolsets for this job. |
| `workdir` | An absolute path of a folder to run the job from. |
| `watch` | `true` makes a watch job. The model runs only when the output of the script changes. See [Watch jobs](#watch-jobs). |
| `continuity` | `true` puts the output of the last delivered run into the prompt. See [Continuity](#continuity). |
| `effort` | The reasoning effort of the job: `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, or `max`. See [Provider and reasoning effort](#provider-and-reasoning-effort). |

## Schedule syntax

All times use the time zone of the host. The systemd unit that `tether setup` writes sets `TZ`
from the host.

| Form | Example | Meaning |
|---|---|---|
| Interval | `30m`, `2h`, `1d`, `every 2h` | Runs again after each interval. The range is 1 minute to 366 days. |
| Cron expression | `0 9 * * *` | A standard 5-field expression. This example runs every day at 09:00. |
| ISO time | `2026-11-01T09:00` | Runs one time. A time in the past is refused. |

## Delivery

The final answer of a run goes to the `deliver` target. A `[SILENT]` answer sends nothing. See
[What a run does](#what-a-run-does).

| Value | Target |
|---|---|
| empty or `origin` | The chat and topic where you made the job. |
| `local` | No message. The result stays in the database. A pause alert and the "works again" line go to the home channel. See [Failures in a row](#failures-in-a-row). |
| `telegram:<chat>` | That chat. |
| `telegram:<chat>:<thread>` | That topic in that chat. |

A job that you make in `tether chat` has no Telegram origin. It goes to the home channel. Send
`/sethome` in a Telegram chat to set it, or set `telegram.home_chat` in the config.
`telegram.cron_thread` sets the topic for cron results in the home chat.

When the agent sets a target in another chat, you get a card first. The card has the flag
`deliver the output of a job to another chat`. It shows the job name, the schedule, and the lines
`Now: <stored value>` and `After: <target> (<title>, <kind>)`. With no chat title, the second line
is `After: <target> (unknown chat)`. The buttons are ❌ Deny and ✅ Allow, and the card needs a
tap: `/approve` does not answer it. After a deny or with no answer, the agent does not make or
change the job. The agent does not ask for `origin`, for `local`, or for the chat where you made
the job. It also does not ask for a new topic in the same chat. A job from `tether chat` or from
a dashboard chat has no origin chat, so each new Telegram target chat asks. The job form of the
dashboard does not ask, because you send it. The card covers the target, not the prompt: a later
change of the prompt gives no target card.

A job that read outside content cannot write memory or change a skill. Outside content is, for
example, a web page, an MCP result, or the output of `curl`. The agent puts the fact in the
output of the job, and you can save it.

If a job has no target, the job still runs, and an agent job still uses tokens. Only the
delivery fails. The job gets the status `delivery_failed`, and the error tells you to run
`/sethome` or to set `deliver`. A delivery failure alone does not count as a failed run. See
[Failures in a row](#failures-in-a-row).

> **Note:** `telegram:<chat>` without `:<thread>` does not go to a topic. Add the thread id for a
> forum topic.

A delivery to a group, a topic, or a private chat of a member is scanned. The scan masks a secret,
a card number, an IBAN, and a phone number. The owner gets a note with the button
`✅ Post the full text there` for 24 h. See [Security](Security#outbound-scan) for the scan.

A job stores the Telegram user who made it. When that user is no longer an owner, the job pauses
before its next run. You get `⏸ The job <name> (<id>) is paused: the user who made it is no longer
an owner. Delete the job, or resume it to keep it.` in your private chat, with the buttons
▶ Resume and 🗑 Delete…. Only `/jobs resume` or the dashboard resumes such a job. The agent cannot
resume it. A resume keeps the job and its target. A job that a user made in a group before this
rule has no stored user and no check.

A job that you made in a group sends its output to that group only while
`telegram.allowed_chats` is empty or lists the group. When you remove the group from a list that
is not empty, the output of the job comes to your private chat. The first line of the output is
this note:

`⚠️ The job **<name>** sends to the group <title>, which is not in telegram.allowed_chats, so this output comes to you. Add the group to telegram.allowed_chats and restart, or change the target of the job on the dashboard. To stop the job, delete it with /jobs.`

- The "works again" line comes to your private chat too.
- The job does not pause.
- With `telegram.guest_mode: true`, the output still goes to the group.
- A target that you set to another chat, an `@name`, a channel, and the home channel do not
  change. The agent asks you with a card before it sets such a target. See [Delivery](#delivery).
- A change of `telegram.allowed_chats` applies after a restart.

## Held deliveries

When a run read outside content (web, browser, MCP, or a network command) and delivers to a target
that is not private, `model_guard` checks the purpose of the job and the action. A hold puts the
delivery in a card in your private chat. The card has the buttons ❌ Drop and ✅ Send, and it waits
for 24 h. A local-only job makes no extra model call. `outbound.guard` and
`outbound.guard_provider` set the check. See [Security](Security#model_guard-and-draft-only-jobs).

A held send to a group that is no longer in a non-empty `telegram.allowed_chats` cannot go out.
The card shows `Not sent: the group <title> is not in telegram.allowed_chats. Drop it.` and has
only ❌ Drop.

## Draft-only jobs

A draft-only job can read and write drafts, but it cannot send, and it cannot fetch a URL. These
rules apply to the run:

- The run has no `terminal`, `execute_code`, `web_fetch`, browser tools, `delegate_task`, or
  `acp_delegate`. `web_search` and the media tools stay. They send their input to an outside
  service, so the prompt tells the agent to put no private data of the job into them.
- `view_image` reads only a local file. `view_image` and `transcribe_audio` send the bytes of a
  local file to the vision provider or to the speech-to-text backend of the config.
- The run can call MCP read tools, except a tool that takes a URL (a parameter `url`, `urls`,
  `uri`, `link`, or `href`), and a tool that is `read` only from the hint of its server. Such a
  call reports BLOCKED, also with `approvals.mode: off`. To allow such a tool, set the class
  `read` for the tool in `mcp.servers.<name>.tools.class` of `config.yaml`, then send
  `/reload-mcp`.
- The run calls an MCP draft tool only after you gave ✅ Always for that tool. Send
  `/mode guarded` in a chat, let the agent call the tool one time, and tap ✅ Always. Until then,
  the job reports a block.
- The job delivers only to a private chat or to `local`.
- An alert of the job goes to your private chat.
- The job cannot use `no_agent`.

A job that must read a web page must be a normal job with `deliver: local`. When the agent
removes the draft-only limit of a job, you get a card with ❌ Deny and ✅ Allow, and the card needs a
tap. A new target in another chat in the same change is on the same card. See
[Security](Security#model_guard-and-draft-only-jobs) for the limits.

Example prompt: "Every morning at 8, read new mail and write draft replies. Make it draft-only."

## What a run does

An agent run has these rules:

- Each run is a fresh session with the key `cron:<job id>`.
- The stdout of the data script goes into the prompt as untrusted data, in an
  `untrusted_tool_result` block.
- A long stdout of the data script goes to the spill file
  `cache/spill/cron_data_script-<id>.txt`. A `read_file` of that file wraps the text in the same
  block, with the source `cron data script`.
- The `runs` action shows the delivery value of each run: `held`, `sent`, `dropped`, or `expired`.
- The run cannot use the `cronjob` tool or the `clarify` tool. No user is present to answer.
- The final answer goes to the target. When the run finds nothing new, the agent answers
  `[SILENT]`, and no message goes out. The run is still recorded.
- A failure sends "⚠ Cron job X failed: …". A time-out sends "⚠ Cron job X failed (timed out
  after Ns)". When the model wrote a part of its answer before the time-out, the part follows
  the alert.
- When a run fails with an error, a target that is not private gets only a short cause, for example
  `⚠ Cron job X failed (HTTP 400). The owner can find the details in the log.`
  Each target gets the full text of these alerts: a script job whose script failed, a time-out, an
  empty answer, and a usage limit.
- A failed run sends its alert to the target, also when the answer has `[SILENT]`. A
  `local` job has no target. When the next runs fail with the same error, they send no new
  alert. See [Repeat errors](#repeat-errors).
- A run that fails on a network error starts again one time. See
  [Retry after a network failure](#retry-after-a-network-failure).
- When a run costs much more than usual, the result gets a 💸 line. See
  [Cost of each run](#cost-of-each-run).
- When the data script fails, the run always delivers. The model reports the failure.
- An empty answer is a failure. It sends "⚠ Cron job X finished, but the model gave no text."
- An agent run has no time limit by default. Set `cron.agent_timeout_s` to stop a run that takes
  too long. The data script does not count.
- The toolsets come from `toolsets.cron`. The `toolsets` field of a job can only make that list
  smaller.

Nobody can answer an approval during a cron run. `approvals.cron_mode` sets the result for a
dangerous command:

- `deny` (the default): the command does not run.
- `approve`: the command runs. A hardline command, a human-only action, and a command that the gate
  cannot read stay blocked.

This also applies to the subagents of a cron job. See [Security](Security).

Each spelling of inline code counts as a dangerous command, for example `python3 -c`,
`node --eval`, and `python3 - <<EOF`. A shell read of the content of `~/.tether/.env` counts too.
With `deny`, tell the agent to put the code in a file and then run the file, or to use
`read_file` for `.env`. A command that already has your ✅ Always answer still runs.

### Continuity

`continuity: true` puts the output of the last delivered run into the prompt, before the task.
The block has the header "Your previous run's output (<time>)", and the prompt marks it as
untrusted data. The job can then tell what is new since the last report.

- The source is the newest good run with the delivery `sent` or `local`. A silent run, a
  failed run, and a held run are skipped.
- The text is the stored output: masked and cut at 4000 characters.
- The "works again" line and the 💸 line are not in the stored output.
- With `cron.run_history: 0`, no run is kept, so the prompt gets no block. The agent tells
  you this when it makes the job.
- Continuity is off by default, as in Hermes. A job without it keeps the same prompt.

### Provider and reasoning effort

A job with no `model` field uses the primary provider. The `model` field pins a provider entry
and a model for the runs of one job:

- `model` with a `provider` pins that provider entry.
- `model` with no `provider` pins the provider entry of the session that made the job. That is
  the `/model` value of the session, else `primary`.
- The `model` value replaces the model of the pinned provider entry only.
- An unknown provider entry uses `primary`. The gateway log shows a warning.
- An `update` with an empty `model` object removes the pin.

Each run uses the fallback chain. The chain starts with the pinned provider entry, then
`primary`, then the fallback list in `agent.fallback`. See
[Providers](Providers#the-fallback-chain).

A cron run has no `/effort` value. The `effort` field of a job sets the reasoning effort of its
runs, for example `effort: low` for a short check. With no `effort` field, each call uses the
`effort` key of the provider entry that answers. With no `effort` key, the provider default
applies. An edit of `effort` sets the count of failures in a row to 0, as an edit of `model`
does. See [Providers](Providers#reasoning-effort).

## Script jobs

A script job runs a script and sends its output word for word. It makes no model call, so it uses
zero tokens. Use it for checks that run often.

The script has these rules:

- The script must be in the `scripts/` folder of the data dir. A relative path starts in that
  folder. A path outside that folder is refused, because a run of a script job has no
  approval. Tether Agent resolves each symlink first. A script path that is a symlink, or under
  one, is refused when its real target is outside the folder. It is allowed when the target is
  inside the folder.
- `.sh` and `.bash` files run with `bash`. Other files run with `python3`.
- The timeout is 120 seconds. `cron.script_timeout_s` changes it.
- The bot sends stdout word for word, up to 50,000 characters (`cron.script_output_max_chars`). A longer output is cut, and
  the full text goes to a spill file.
- Empty stdout sends nothing. Make the script quiet when there is nothing to report.
- A failure sends an alert. A failure is a non-zero exit code or a timeout. The next runs that fail
  with the same error send no new alert.

The file tools of the agent cannot write to `scripts/`, because it is a protected path. You put
the script there, or the agent writes it with a shell command that you approve.

When the agent makes a job for a script, these rules apply:

- You get a card with the job name, the schedule, the script path, the sha256, and the full text
  of the script. The buttons are ❌ Deny and ✅ Allow this script. The card needs a tap: `/approve`
  does not answer it. An update of the script, of `no_agent`, or of `workdir` gives the card
  again. A change of the schedule or of the prompt gives no card.
- When the same change also sets a target in another chat, the script card also shows the
  lines of the target. You get one card.
- The agent checks the job before it shows the card. A job with a bad schedule or a bad field
  gets the error and no card.
- When the agent resumes a job that paused for its script, you get the card again. The resume
  fails with `changed while it resumed. Try again` when the pause reason changed while the card
  waited. The job then stays paused.
- Tether Agent stores the sha256 of the script. Before each run, it computes the value again.
  When the script changed, the script does not run, and the job pauses.
- You then get this alert in your private chat:
  `⏸ The job <name> (<id>) is paused: its script changed after you approved it. Read the script <path> in the file below. Then resume the job, or delete it.`
  The alert has the buttons ▶ Resume and 🗑 Delete…. It has the script as a file when the file
  has at most 1 MB. Read the script. Then resume the job, or delete it.
- When you edit a script by hand, the next run pauses the job. Resume it with `/jobs resume <id>`.
- An update that removes the script of a job does not end a pause for its script. Resume the
  job with `/jobs resume <id>` or on the dashboard. The agent cannot resume such a job. A job of
  a user who is no longer an owner also keeps its pause reason after each update.
- A job from an earlier release stores its hash at the first run after the update.
- The job form of the dashboard asks nothing, because you send it. A new script is approved as it is
  now. An edit that keeps the script also keeps the stored sha256. So the edit does not approve a
  changed script again, and the next run pauses the job.

### Example

1. Write the script to `~/.tether/scripts/disk.sh`:

   ```sh
   #!/bin/sh
   use=$(df --output=pcent / | tail -1 | tr -dc '0-9')
   if [ "$use" -gt 80 ]; then
     echo "Disk / is at ${use}%."
   fi
   ```

2. Ask the agent: "Make a script job that runs disk.sh every 30 minutes, with no agent."

The agent makes a job with `script: disk.sh`, `no_agent: true`, and `schedule: 30m`. You get a
message only when the disk is more than 80% full.

In an agent job, a `script` runs first, and its stdout goes into the prompt as data.

## Watch jobs

A watch job runs its script on each tick. The model runs only when the script output changes.
Thus a check that finds nothing new costs zero tokens.

Use cases:

- A release page: the script prints the newest version. The model writes a summary of the
  release when a new version comes out.
- Server health: the script prints the status of each service. The model reports which
  service changed.
- A price: the script prints the price, rounded. The model tells you when the price moves.
- An inbox count: the script prints the number of unread mails. The model gives a summary of
  the new mails.

The rules:

- A watch job needs a `script` and a recurring schedule. It cannot use `no_agent`. It can be
  draft-only.
- The first good output is the baseline. The first run saves it and sends nothing.
- The same output skips the model. A new output wakes the model. The prompt gets a diff of
  the old and the new output, and the new output, as untrusted data. A very large output
  gets no diff, only the new text.
- A run that skips the model sends nothing and makes no session. It writes no row in the run
  history, and it does not change the count of failures in a row.
- The new output becomes the baseline only after a good model run that was delivered. When
  the model run fails, or its delivery fails or is held, the next run sees the change again.
- A failed script is a failed run. It sends the script alert with no model call. It never
  counts as "no change".
- A watch job runs the model at most 24 times in 24 h. After that, the runs skip the model.
  `/jobs` shows "watch limit reached". A try during a
  [wait for a usage limit](#wait-for-a-usage-limit) does not count when the model gives no
  answer.
- An edit of `script`, `workdir`, `watch`, or `no_agent` removes the baseline.
- Run now (`/jobs run` or the `run` action) is a test. It always runs the model and delivers.
  It does not change the baseline or the repeat count.

Keep the output stable. Print only the facts that you want to compare. A time stamp in the
output makes each run a change.

### The wakeAgent line

The script of a watch job can decide for itself. When the last line of stdout is the JSON
object `{"wakeAgent": false}`, the run skips the model. `{"wakeAgent": true}` runs the model,
also with no change and on the first run. Another last line has no effect. The line counts
only when the script exits with 0 and does not time out.

Only a watch job reads this line. An agent job without `watch` ignores it, so a feed or an API
body cannot silence a job. Hermes reads the line in each agent job with a script.

### Wait until a change

A watch job with `repeat: 1` is a one-time wait. It checks at zero tokens, runs the prompt one
time when the output changes, and ends. In a watch job, `repeat` counts only the good model
runs that were delivered. A failed provider call does not end the wait. A broken script
pauses the job after `cron.fail_streak_limit` failures, and you get the pause alert.

To fire at once when the condition is already true, print `{"wakeAgent": true}` as the last
line.

## The scheduler

- The scheduler checks for due jobs every 30 seconds (`cron.tick_s`).
- `cron.max_parallel_jobs` (default `2`) limits the jobs that run at the same time. Other due jobs
  wait for the next check.
- Only one job with a `workdir` runs at a time.
- The jobs are in the `cron_jobs` table of `state.db`, so they stay after a restart.
- When the gateway stops during a run, the run ends and its result is not sent. The job list shows
  the status `stopped`. The stopped run does not count as one of the `repeat` runs. A one-shot
  job, or a job on its last run, stays due and runs again one time after the restart. When a
  second stop in a row stops that run too, the run counts, and the job does not run again. The
  job list shows the cause. An edit or a resume of the job gives it one rerun again. Other jobs
  wait for their next time.
- The gateway can stop during a try of a job that waits for a usage limit. Then a one-shot job,
  or a job on its last run, keeps the wait. Another job loses the wait and runs at its next
  time.
- When the gateway cannot record a run in `state.db`, the job waits before it runs again. The
  wait starts at 1 minute and doubles each time, up to 1 hour. The log shows the error and the
  job id.
- When the stored schedule of a job is not valid, the gateway pauses the job after its run. The
  job list shows the cause. Update the schedule, then resume the job.
- The `cron_runs` table of `state.db` keeps the last 50 runs of each job (`cron.run_history`):
  the status, the delivery, the duration, the output (up to 4000 characters), and the session.
  The redactor masks the secrets in the output before the table keeps it.
  Ask the agent for the runs of a job. The `runs` action shows them.

### Retry after a network failure

An agent run that fails before the model answers starts again one time, after 60 seconds.
A connection error and the HTTP codes 408, 429, and 500 to 599 start the retry. The fallback
chain tried each provider entry first, with the retries of each entry.

- There is no retry after a 401, 402, or 403, a billing error, a stop of the gateway,
  `cron.agent_timeout_s`, a failed data script, an empty answer, or a script job.
- A used-up plan quota gets no retry after 60 seconds, because the quota does not clear in that
  time. The job waits for the reset. See [Wait for a usage limit](#wait-for-a-usage-limit) and
  [Providers](Providers#usage-limits-and-the-wait).
  When another entry of the chain failed with an error that starts the retry, for example an
  HTTP 503, the run still starts again. The second start goes to the next entry.
- The retry uses the same prompt. It does not run the data script again.
- When the first start used tools, the prompt of the retry gets the line "An earlier start of
  this run failed after it used tools. Check what it did before you act again."
- When you pause or remove the job during the wait, there is no retry.
- `cron.agent_timeout_s` covers the two starts and the wait. With less than 2 minutes left,
  there is no retry.
- The two starts make one row in the run history. A second failure is a normal failed run.

### Wait for a usage limit

An agent job that stops at a usage limit of the model provider gets the status `waiting`. It
runs one time, 60 seconds after the reset. You get one message:

> ⏸ Cron job **<name>** waits: the quota of `<entry>` is used up. It runs at <time>.

For a busy provider, the message says "refuses more calls now" in place of the quota.

- With no known reset time, the job tries after 15 minutes, 30 minutes, and then each hour,
  for at most 24 hours. A busy provider gets the first try after 2 minutes. When a known reset
  passed and the next error names no reset time, the 24 hours start at that reset.
- A try that gets the limit again sends nothing and writes no row in the run history.
- The slots that the job misses during the wait do not run. After the run, the job goes back to
  its schedule.
- A wait does not change the count of failures in a row, and it uses no `repeat` run. A
  one-shot job also waits.
- Each try runs the data script again and makes a new session. With no known reset time, that
  is at most about 25 tries in 24 hours. A script with a side effect must permit this.
- When an earlier start used tools, the prompt starts with "An earlier start of this run failed
  after it used tools. Check what it did before you act again."
- Run now starts the job at once, also during the wait.
- A pause ends the wait. After a resume, a recurring job runs at its next time in the schedule.
- A new schedule or a new model also ends the wait. The job then gets its next time from the
  schedule. A one-shot job whose time passed runs at the next tick.
- A restart of the gateway keeps the wait. See [Missed runs](#missed-runs).
- A script job never waits, because it uses no model.
- When the reset is too far away, or the account has no credit, the run is a failed run with a
  clear text. The longest wait is `agent.limit_wait_max_s` (default 8 days).
- With `agent.limit_wait_max_s: 0`, no job waits. At the next start of the gateway, each wait
  ends.

### Failures in a row

A job that fails 10 runs in a row (`cron.fail_streak_limit`) pauses itself. The alert of the 10th
failure ends with "⏸ The job X (id) is paused: it failed 10 runs in a row. Fix the cause. Then ask
me to resume the job."

A good run that woke the model sets the count to 0. A watch run that skipped the model does not
change the count. A resume or an edit of the task (the prompt, the script, the
skills, the model, the effort, the toolsets, the workdir, or the schedule) also sets it to 0. When the alert
cannot be sent, the job does not pause. The next failure tries the alert again. A delivery failure
alone does not count. A stopped run does not change the count.

A one-shot job and a job on its last repeat do not pause, because they stop after the run. A one-time
watch job pauses, so a broken wait gets its pause alert. The job
list shows the count, for example "paused (10 failures in a row)".

### Repeat errors

A failed run sends its alert only when its error differs from the error of the last alert
that went out. The first alert of a new error ends with "I send no new alert while the job
fails with the same error." The next runs with the same error send nothing. The `runs` action
shows them with the delivery `repeat`.

- The compare uses the cause, not the full text. Examples: `http 503`, `connection`,
  `timeout`, and `script exit 2`.
- When an alert cannot be sent, the next failure sends again.
- A good run, a resume, and an edit of the task start a new compare.
- The pause alert always goes out.

### Works again

When a job had failed runs, and the next run that woke the model is good, the result ends
with "✅ Cron job <name> works again after <N> failed runs." A `[SILENT]` run sends only this
line. A `local` job sends the line to the home channel. A draft-only job sends it to your
private chat.

### No-sound hours

`cron.quiet_hours` sets a window in the host time zone, for example `22:00-07:00`. The window
can cross midnight. In the window, these cron sends go out with no sound:

- the results, the failure alerts, and the pause alerts;
- the "works again" line and the 💸 line;
- the daily status of `cron.brief_at`;
- the notes to the owner about a masked delivery.

Nothing waits for the end of the window. A held-send card keeps the sound, because it asks you
to act. The approval prompts keep the sound. The default `""` turns the window off.

### Cost of each run

The run history keeps the cost of each run of an agent job, with its subagents. A run with no
priced call has no cost. A script job has no cost.

When a run costs more than 3 times the median of the last 10 priced runs of the job, the
result ends with "💸 This run cost $<x>, <k>× the usual $<median> of this job." The check
starts after 3 priced runs. A send to a target that is not private does not get the line. No
run stops for its cost. `/brief` shows the costly runs of the last 24 h.

### Missed runs

`cron.missed_runs` sets what happens to a run that the gateway missed while it was stopped:

- `skip` (the default): a job that is late by less than its grace window runs one time. The grace
  window is half the period, from 2 minutes to 2 hours (`cron.grace_min_s` and `cron.grace_max_s`). A later job moves to its next time.
- `catchup`: each due job runs one time, also when it missed more than one run.

A one-shot job that is late always runs one time.

A job that waits for a usage limit and is at most 24 hours late still runs. A later job follows
`cron.missed_runs`. With `skip`, a recurring job that is more than 24 hours late loses its wait
and runs at its next time.

## Jobs and status from the chat

`/jobs` and `/brief` make no model call. Only the owner can use them, also while a task runs.

### /jobs

| Form | Effect |
|---|---|
| `/jobs` | Lists the jobs, at most 30: a state icon, the name, the schedule, the next run, "<k>/7 ok", and the cost of the last run. The line of a job that paused for its script or for its user ends with ` · ` and the pause text. Each job has a button. |
| `/jobs <id or name>` | Shows one job: the schedule, the delivery, the model, the effort, `watch`, `continuity`, the last check, the last 7 results as ✓ and ✗, "<k> of <n> runs OK this week", the cost of the week, and the last error. A paused job shows its reason: `Paused: its script changed after you approved it.` or `Paused: the user who made it is no longer an owner.` The buttons are Pause or Resume, Run now, Runs, « Back, and 🗑 Delete…. |
| `/jobs pause <id>`, `/jobs resume <id>` | Pauses or resumes the job. A resume of a job that paused for a changed script stores the hash of the present script. A resume of a job of a removed user keeps the job. |
| `/jobs run <id>` | Runs the job now. In `tether chat`, the job becomes due, and the gateway runs it at its next tick. |
| `/jobs runs <id>` | Shows the last 7 runs: the time, the status, the delivery, the duration, and the cost. |
| `/jobs delete <id>` | Asks "Delete <name>? This removes the job and its run history." Then it deletes the job. |

The state icons are: ✅ the last run is ok, ⚠ the job fails, ⏸ the job is paused, 👁 a watch
job that is enabled, ⏳ the job waits for a usage limit or did not run yet, and ✔ the job has
no runs left. A waiting job shows "waits for a usage limit until <time>". The counts
"<k>/7 ok" and "<k> of <n> runs OK" leave out the `waiting` runs. In the CLI, each view ends
with the commands to send. In a group, the views do not show the last error and the cost.

### /brief

`/brief` shows what needs you. For example:

```
2 things need you
⚠ backup failed 3 runs (disk full)
⏸ goal "Ship the release" paused 2d (stopped by /stop)
Jobs: 41 of 44 runs OK in 24 h
Spend in 24 h: $1.84 (all chats)
```

The lines are failing jobs, jobs paused after failures, jobs paused for a changed script or for
a user who is no longer an owner, jobs with a bad schedule, held sends of the last 24 h, paused
goals, and costly runs of the last 24 h. A job that paused for its script or for its user shows
`⏸ <name> · Paused: …` with the pause text. A job that waits for a usage limit shows
`⏳ <name> waits for a usage limit until <time>`. These lines come last, and "N things need
you" does not count them. At most 6 lines show, then
"and N more". With no line, the reply is "Nothing needs you." In a group, `/brief` replies
"Send /brief in a private chat."

### The daily status

`cron.brief_at` sets a time in the host time zone, for example `08:30`. Each day from that
time, for 2 hours, the gateway tries to send the status of `/brief` to your private chat, one
time. It sends nothing when nothing needs you. A waiting job alone sends nothing. When the send fails, the next tick in the 2
hours tries again. The no-sound hours apply. The default `""` turns the daily status off.

## Jobs from the CLI

`tether chat` also has the `cronjob` tool. The gateway sees a new job at its next check. In
`tether chat`, the `run` action and `/jobs run` do not run the job. Each marks the job as due, and the gateway
runs it at its next check.

## See also

- [Telegram](Telegram#the-home-channel): the home channel.
- [Tools](Tools): the toolsets that a job can use.
- [docs/TOOLS.md](https://github.com/dnwandana/tether-agent/blob/main/docs/TOOLS.md#cronjob): the
  full `cronjob` tool reference.
- [docs/CONFIG.md](https://github.com/dnwandana/tether-agent/blob/main/docs/CONFIG.md#cron): the
  `cron` keys.
