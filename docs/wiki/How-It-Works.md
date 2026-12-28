# How It Works

This page explains the inside of Tether Agent: the architecture, one turn of the agent, the
provider layer, the system prompt, memory, sessions, compaction, the database, and cost
tracking. It is for developers and for readers who want to know how a small agent works.

To install and use the agent, start with [Getting Started](Getting-Started).

## Architecture

Tether Agent is one static Go binary, `tether`. It has no runtime that you must install, and it
uses no C code (`CGO_ENABLED=0`). The binary has two roles:

- **`tether chat`** is an interactive chat in the terminal.
- **`tether gateway`** is the long-running service. It polls Telegram, runs the cron scheduler,
  and serves the dashboard when `dashboard.enabled` is `true`. See [Dashboard](Dashboard).

`tether chat` builds no dashboard.

The two roles use the same data folder and the same database, `state.db`. A chat can run next to
the gateway. Only one gateway can run for each data folder, because the gateway holds a file
lock on `gateway.lock`.

### Packages

The code is in `internal/`. These are the main packages:

| Package | Job |
|---|---|
| `app` | Builds the program: config, database, providers, tools, MCP, and the agent. |
| `gateway` | Runs one turn for each session key, the queue, the steer, the slash commands, and the CLI channel. |
| `goals` | The goal state, the judge, the gates, and the after-turn step of `/goal`. |
| `agent` | The turn loop, the system prompt, child runs, and background reviews. |
| `tools` | The tool registry and the built-in tools. |
| `config` | The config file, the defaults, and the table of provider presets. |
| `provider` | The adapters for the `openai`, `anthropic`, and `responses` wire formats, streaming, the fallback chain, the reasoning effort, and the model lists of `/model` with their cache. |
| `telegram` | The Telegram channel over the Bot API with plain `net/http`. |
| `dashboard` | The web dashboard channel: the HTTP server, the device sign-in, the event stream (SSE), the cards, the JSON routes, and the embedded page from `web/`. |
| `cron` | The scheduler, the job runs, and the delivery of results. |
| `ctxmgr` | Compaction and the truncation of long tool output. |
| `memory` | The three memory files and the memory notes. |
| `skills` | The skill loader, the skill install, and the skill guard. |
| `security` | The approval gate, protected paths, and secret redaction. |
| `acp` | The client of the coding agents of `acp_delegate` over the Agent Client Protocol: the adapter processes, the ACP sessions, and the permission requests. |

The page sources are in `web/` (Vue, TypeScript, and Tailwind CSS, with shadcn-vue components).
`make web` builds them into `internal/dashboard/dist/`, and the binary embeds that folder. Git
keeps no built page, so a build from source needs Node.

Other packages are smaller: `browser`, `mcp`, `media`, `sessions`, `pricing`, `obs` (logs and
usage), `db`, `backup`, `setup`, `update`, `hostos`, `gatewaylock`, and `limitwait` (the
schedule and the texts of a wait for a usage limit).

## Message flow

```mermaid
flowchart LR
    TG[Telegram] --> GW[gateway.Gateway]
    CRON[cron scheduler] --> AG
    GW -->|one turn per session key| AG[agent.RunTurn]
    CLI[tether chat] --> AG
    DASH[dashboard page] -->|POST /api/messages, /api/command| GW
    GW -->|SSE /api/events| DASH
    AG -->|stream| PR[provider.Chain]
    PR -->|entry fails before first byte, after its retries| FB[next entry of the chain]
    AG -->|tool calls| TR[tools.Registry]
    TR -->|terminal, execute_code| SG[security gate]
    AG -->|save each message| DB[(state.db)]
```

1. A channel receives a message. Telegram and the dashboard go through `gateway.Gateway`. The
   dashboard has one session key, `dashboard:owner`. `tether chat` uses one simple loop and reads
   input only between turns.
2. The gateway runs one turn at a time for each session key. When a turn runs for that key, a
   plain text goes into the running turn as a **steer**. Other messages, for example photos, wait
   in a queue. See [Commands](Commands#while-the-agent-is-busy).
3. `agent.RunTurn` runs the loop. It saves each message as soon as the message exists.
4. The tool registry runs the tool calls. The `terminal` tool, the script text of
   `execute_code`, and the MCP tool calls that are not reads go through the approval gate. In a
   read-only chat or topic, the registry refuses the tools that change things.
   See [Security](Security).
5. The provider streams the answer back to the channel. The fallback chain goes to the next
   entry only when an entry fails before the first byte, after its retries. See
   [The provider layer](#the-provider-layer).

The dashboard gets the same turn as an event stream: text deltas, tool lines, cards, and the
cost footer. A page that connects during a turn gets a snapshot first.

Each tool call that runs for 10 seconds or more shows its run time. `tools.Registry.Dispatch`
starts a time-only entry for each tool whose `Timer` rule is `TimerShow`. `terminal` starts
its own entry with its output lines, and `clarify` and `request_secret` show no time.

A background `delegate_task` batch that runs for 3 minutes or more shows one status message in
the chat of its session key. The batch calls `Batches.ShowStatus`, which the app sets to
`Gateway.ShowStatus` in the gateway role. The gateway finds the channel and the target of the
key with the rule of a result turn, and runs the redactor on the text. Then it calls the optional
`gateway.StatusChannel` interface of the channel. Telegram and the dashboard implement it. A
channel without it gets the first text one time with `Channel.Send`, and no more.

`/now` or the **⚡ Do this now** button stops the running turn. It also stops a goal judge
call that runs. The waiting steer then runs first, and then the queue. `/stop` drops the
waiting steer and clears the queue. See [Commands](Commands#stop-or-take-over).

When the session has an active goal, the goal step runs after each turn. It checks the wait,
runs the gates, and calls the judge. On `continue`, a continuation turn goes to the end of
the queue, so your waiting messages run first. See [Goals](Goals).

After the goal step, the limit step runs. It stores a wait for a chat turn that stopped at a
usage limit. See [The provider layer](#the-provider-layer).

## One turn, step by step

1. **Choose the chain.** A `/model` pin of the session puts its entry first. Then come
   `primary` and the entries of `agent.fallback`. See [Fallback chain](#fallback-chain).
2. **Get the system prompt.** The prompt cache gives the frozen prompt of the session. See
   [System prompt](#system-prompt).
3. **Save the user message at once.** When the message comes on a later day than the time in
   CONTEXT (the session start or the last compaction), the message gets a `[now: …]` prefix
   with the current time.
4. **Run the rounds.** Each round does these steps:
   1. Add any steer text that waits.
   2. Compact the context if it is too large. See [Compaction](#compaction).
   3. Build the request from the stored messages and stream the model call. The first
      round reads all stored messages. Each later round reads only the new rows. The request
      carries the reasoning effort of the session and the entry that served the last call.
      When the stream sends no event for 300 seconds, the agent stops the call.
   4. Save the assistant message with its reasoning, its token counts, and its cost.
   5. When the answer has no tool calls, the text is the final answer and the turn ends.
   6. Else, run the tool calls. They run in parallel, up to `agent.tool_concurrency`, but only
      when each tool in the round is safe to run in parallel.
      An `execute_code` script uses the same safety rule for its inner tool calls: a read call
      runs in parallel with other read calls, and any other call runs alone.
   7. Redact secrets in each tool result, then cut a result that is too long.
5. **Add a steer.** Steer text that arrives during a round goes to the end of the last tool
   result as `User guidance: …`. The model reads it in the next round. A steer that arrives in
   the last round does not go into the summary call. It runs as the next turn.
6. **Stop at the round limit.** Each model call before the summary counts as one round, also a
   call that runs only `execute_code`. After the last round of `agent.max_turns`, the agent
   makes one more model call. In that call, the model writes a summary of the work. A tool call
   in that answer does not run. Telegram and the CLI first show the notice "⚠️ This turn used
   all 90 tool rounds. The model now writes a summary." (with the default limit). If the summary
   is empty two times, the answer is "I used all 90 tool rounds of this turn, and I could not
   write a summary." The text also tells you how to continue. If the summary call fails, the
   answer shows the error, as for each other failed call.
7. **Stop on repeated failures.** Three failures of the same kind in a row
   (`agent.max_same_tool_failures`) end the turn, for example a call to an unknown tool or arguments
   that are not valid JSON.
8. **Start reviews.** After the turn, a background memory or skill review can start. See
   [Background reviews](#background-reviews).
9. **Check the goal.** When the session has an active goal, the judge checks the answer.
   See [Goals](Goals).

When a restart cuts a turn, the gateway can continue the turn at the next start. See
[Running as a Service](Running-as-a-Service).

## The provider layer

The `provider` package sends each model call. It has no vendor SDK. It uses plain HTTP and
server-sent events (SSE). This section tells how the package works. To set up a provider, read
[Providers](Providers).

### Provider entries and adapters

Each entry under `providers:` is a **provider entry**. `config.Load` resolves the preset of each
entry first:

1. A **preset** fills an empty `format`, an empty `base_url`, and an empty `api_key`.
2. The key env of the preset applies only when the `base_url` is the URL of the preset. A preset
   key never goes to another host.
3. The quirks and the effort style of the preset also apply only on the URL of the preset.

`provider.New` then gives each entry an adapter for its **wire format**:

| Wire format | Adapter | Request | Reasoning that the adapter keeps |
|---|---|---|---|
| `openai` | `openai.go` | `POST {base_url}/chat/completions` | The `reasoning_content` text. Only an entry with the quirk `reasoning_content` keeps it. |
| `anthropic` | `anthropic.go` | `POST {base_url}/v1/messages` | The `thinking` and `redacted_thinking` blocks. |
| `responses` | `responses.go` | `POST {base_url}/responses` | All output items of the response, with the encrypted reasoning. |

An entry with the `opencode-zen` or `opencode-go` preset on the URL of the preset
gets a routed adapter (`route.go`). The routed adapter holds one adapter of the table above
for each route of the preset. Its base URL is the base URL of the entry plus the path of the
route, for example `/anthropic/v1`. Each call goes to the adapter of the route of its model.

The **primary provider** is the entry `primary`. An entry is not complete in two cases:

- It has no `model`.
- It has a preset, but the entry gets no API key.

An entry with no preset and no API key is complete. Its calls go with no auth header, for
example to a local server.

When `primary` is not complete, the load stops. Another entry that is not complete loads as an
unusable entry:

- Its adapter fails each call before the first byte. It makes no network call.
- The fallback chain skips the entry, so the adapter gets no call from a chain.
- `app.New` logs `provider entry is not usable` with the cause.

The `responses` adapter sends `store: false` and the full history on each call. The provider
keeps no copy of the conversation, so `state.db` stays the only record.

### Streaming

Each call is one POST request that streams its answer. The adapter reads the SSE stream in a
goroutine and sends events on a channel:

- A text delta goes to the channel at once. The agent streams it to Telegram or to the
  terminal.
- A tool call goes to the channel when its arguments are complete.
- The last event is a done event, with the finish reason, the token counts, and the reasoning.
  An error event replaces it when the stream fails.

Each event carries a stamp: the name of the provider entry and the model that served the call.
The agent saves the stamp with the message. A stream that stops early still names its entry,
because each event has the stamp.

These rules apply to each stream:

- A stream that ends before its finish event is an error.
- The agent stops a call when the stream sends no event for 300 seconds
  (`agent.stream_idle_timeout_s`).
- After an error, the agent saves the partial text. It does not save the tool calls of a failed
  stream, because they have no result.
- An HTTP error keeps the first 512 bytes of the body, on one line. The adapter removes the API
  key from the error text. When a chat shows the error, Tether Agent redacts the text and
  escapes it, so it shows as plain text. A Telegram group gets only a short cause, for example
  `The model gave no answer (HTTP 400). The owner can find the details in the log.`
- After a cancel, the adapter waits a maximum of 2 seconds to send its last event. Then the
  goroutine stops.

### Fallback chain

Each model call goes through a **fallback chain** of provider entries. The order of the chain is:

1. The entry of the `/model` pin, if the session has a pin.
2. `primary`.
3. The entries of `agent.fallback`, in their order.

A name occurs only one time in the chain. When `agent.fallback` is absent, an entry with the name
`fallback` is the only fallback entry. `agent.fallback: []` turns off the fallback. A pin
`<name>:<model>` changes the model of the first entry only. The other entries use their own
models.

The chain goes to the next entry only when a call fails before the first byte of the answer,
after the retries of the entry. These failures count:

- a connection error
- HTTP 5xx, 429, 401, 402, 403, or 408
- an HTTP 400 whose body tells of a billing or quota failure
- no response headers in 300 seconds
- an unusable entry

Another error goes to you, because a bad request fails on each provider. A cancel also returns
at once. After the first byte, no other entry gets the call. An error event of a stream that
comes before each part of the answer is an exception. The call then goes one time to a free
entry. The log shows each change of entry as `provider fallback`. When all entries fail, the
error holds the error of each entry.

**Retries.** Before the chain goes to the next entry, it tries the same entry again on a short
error. A retry runs only before the first byte. The model never sees a retry, and no retry goes
into the history.

- A connection error, an HTTP 408, 429, or 5xx, and the Z.AI codes for a rate limit or an
  overload get at most 3 tries on one entry. The waits are 2 to 3 seconds and 4 to 6 seconds.
- A `Retry-After` of 10 seconds or less replaces the wait. A `Retry-After` from 10 to 60
  seconds sends the call to the next entry at once, and the chain skips the entry for that
  time. When no next entry exists, the `Retry-After` replaces the wait.
- A server that sends no response headers in 300 seconds gets at most 2 tries. When a next
  entry exists, it gets no retry.
- An HTTP 401, 402, or 403, and a 400 or 429 with a billing text, go to the next entry at once.
  An HTTP 402 with `openrouter_in_flight_budget` is an exception, because it gets the retries.
- When a wait ends after the deadline of the caller, the chain makes no retry. Thus the outbound
  guard and the judges still reach the next entry in time.
- Calls at the same time share the wait of an entry, so the retries do not make a rate limit
  worse.

A wait of more than 10 seconds shows one notice in a chat turn of the owner:
``⏳ `<entry>` is busy (<cause>). The next try is in <N> s.`` A shorter wait shows nothing. The
log shows each retry as `provider retry`. See [Retries of one entry](Providers#retries-of-one-entry)
for the error classes, the Z.AI codes, and the longer schedule of a Z.AI Coding Plan entry.

**Used-up quota.** When the plan quota of an entry is used up, the chain goes to the next entry
at once, with no retry. [Usage limits and the wait](Providers#usage-limits-and-the-wait) lists
the signals of a used-up quota. The chain then skips the entry until the reset time. When the
reset time is not known, the skip is 60 seconds, and it doubles for each quota error in a row, up to 4
hours. You see one notice for each quota episode, in the first chat turn of the owner that the
next entry answers:

- ``⚠️ The quota of `<entry>` is used up. It resets at <time>. Until then, the calls go to `<next entry>` (`<model>`).``
- ``⚠️ The quota of `<entry>` is used up. The reset time is not known. The calls go to `<next entry>` (`<model>`) until `<entry>` works again.``

`<time>` is the reset time in the local time zone, for example `18:40 WIB`. A reset on another
day adds the date, for example `Wed 26 Nov 18:40 WIB`. A quota episode ends when the entry
answers again. A restart starts a new episode.

**The wait.** With no working entry, a used-up quota or a busy limit makes the work wait. A
busy limit is an HTTP 429 with no quota signal that stays after the retries. An account with
no credit and a turn of a group member do not wait.

1. The gateway stores one row for the session key in the table `limit_waits`.
2. The chat gets a card, for example ``⏸ **Paused: the quota of `<entry>` is used up**``, with
   the time of the next start.
3. A task of the gateway tick starts the continuation when the row is due.
4. After 3 continuations with no message of the owner, the gateway asks the owner before the
   next one.

A goal keeps its wait in its own row, a cron job keeps it in its row of `cron_jobs`, and
`tether chat` keeps it in memory. `agent.limit_wait_max_s: 0` turns the wait off. The reply of
a turn with a used-up quota is then one of these texts:

- ``⚠️ The quota of `<entry>` is used up. It resets at <time>. Add a fallback entry to keep working until then.``
- ``⚠️ The quota of `<entry>` is used up. The reset time is not known. Add a fallback entry to keep working until then.``

For a quota with no known reset time, the log has one warning with the HTTP status, the
provider code, and the error type. The warning has no body.

**Wait time.** An entry that fails gets a wait time of 60 seconds (`provider.failure_skip_s`) for
its model. A timeout gets a wait time of 60 seconds that doubles for each timeout in a row, up to
4 hours. In the wait time, the chain skips the entry. When all entries wait, the chain tries all
of them, except an entry in a quota skip. The first call of a continuation after a wait also
tries an entry in a quota skip. The state is in `provider.Health`:

- The key of the state is the entry and the model. A failure of a pinned model does not mark the
  other models of the entry. A quota skip marks all models of the entry. A limit for one model,
  for example of a free model, marks only that model.
- All sessions share one `Health`, because the state describes a provider, not a session.
- The state is in memory, so a restart clears it.
- A call that works clears the failure of its entry.

`/new` and `/model` read this state. In the 60 seconds (`provider.failure_skip_s`) after the first
entry of the chain failed, or until the reset time of a used-up quota, they show the entry that
serves the calls now. They also show a ⚠️ line with the cause.
After the wait time, they show the first entry again. See [Commands](Commands#model-and-effort).

**One turn stays on one entry.** The next call of the turn starts at the entry that served the
last call. The chain then tries the entries after it, and then the entries before it. A new
turn starts at the first entry again. The reasoning replay needs this rule. See
[Reasoning content](#reasoning-content).

**Who uses which chain.**

| Caller | Provider |
|---|---|
| A turn and its compaction | The chain of the session. |
| A `delegate_task` child run | The chain that starts at `agent.delegation_provider`. When the key is `""`, the chain of the parent session. |
| A background review | The chain of the parent session. The review session copies the `/model` pin of the parent. |
| A cron run | The chain that starts at the model pin of the job. A job with no pin uses the default chain. |
| The judge of the `smart` approval mode | The default chain, which starts at `primary`. |
| The goal judge and `/goal draft` | The chain that starts at `goals.judge_provider`. When the key is `""`, the chain of the session. |
| `view_image` with no `agent.vision_provider` | The default chain, only when `primary` has `vision: true`. Only the entries with `vision: true` get the call. When `primary` has no vision, the agent does not register `view_image`. |
| `view_image` with `agent.vision_provider` | That entry only, with no fallback chain. |
| A media tool with the `endpoint` backend | That entry only, with no fallback chain. |

### Reasoning effort

The **reasoning effort** of a turn call comes from the first source that has a value:

1. The `/effort` level of the session, in the `sessions.effort` column.
2. The `effort` of the provider entry that gets the call.
3. No value. The adapter sends no effort field, and the provider default applies.

For this reason, a fallback entry uses its own `effort`, unless the session has an `/effort`
level. A child run and a forked session copy the level of the parent.

Other calls do not use the `/effort` level. These calls use the `effort` key of the entry that
gets the call, else no value:

- the judge of the `smart` approval mode
- `view_image`

The compaction summary also uses the `effort` key of the entry, but at most `low`. A lower level
stays as it is. With no value, the call sends `low`. A model with the MiniMax or the Qwen effort
style is an exception: with no value, it gets no effort field, because `low` turns the
thinking on there.

The goal judge and `/goal draft` always send the effort `low`.

The levels are `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, and `max`. The effort style
of the preset tells the adapter how to send a level. The adapter changes the level to the
nearest level that the provider accepts. An entry with no preset uses the standard field of its
wire format:

| Wire format | Standard field |
|---|---|
| `openai` | `reasoning_effort` |
| `responses` | `reasoning.effort` |
| `anthropic` | `output_config.effort` |

The `anthropic` adapter never asks for thinking itself. [Providers](Providers#reasoning-effort)
gives the map for each preset.

**A model that rejects the level.** Some models reject an effort field with an HTTP 400. When the
body of the 400 contains `effort`, `reasoning`, or `thinking`, the chain sends the call one more
time with no effort field. When that call works, these things occur:

- The log shows a warning.
- `Health` records that the entry and the model reject the effort.
- Later calls to that entry and model send no effort, until a restart.

The retry marks no failure, so the entry gets no wait time. When the retry also fails, the
chain records no rejection, because the 400 can have another cause. The error of the retry then
follows the normal rules of the fallback chain.

The effort is not part of the system prompt. A change of `/effort` does not build the prompt
again.

### Reasoning content

Some models return their reasoning with the answer. Each adapter collects it in a
`provider.Reasoning` value:

- **`issuer`** is `<wire format> <base_url> <model>` of the call.
- **`text`** is the `reasoning_content` text of the `openai` wire format.
- **`output`** holds the thinking blocks of the `anthropic` wire format, or all output items of
  the `responses` wire format. The adapter keeps them as compact JSON, in stream order.

The reasoning never goes to you as answer text. The agent saves it with the assistant message,
in the `messages.reasoning` column as JSON. A cell with bad JSON loads as no reasoning, so one bad
cell does not block a session.

**Replay.** On the next call, an adapter sends the stored reasoning back only to its issuer: the
same wire format, base URL, and model. Another entry does not get it. Each adapter has one more
rule:

- `openai` with the quirk `reasoning_content` sends the stored text. A message with no stored
  text from this issuer gets one space, because DeepSeek and Kimi need the field on each
  assistant message.
- `anthropic` puts the stored thinking blocks before the text and the tool calls. It drops a
  block with bad JSON.
- `responses` sends the stored output items unchanged and in order. It drops a last reasoning
  item that has no item after it, because the API rejects it.

These parts of the program also handle the reasoning:

- The token estimate of compaction counts the reasoning, because the next call can send it
  again.
- `/fork` copies the reasoning with the messages.
- `tether sessions export` leaves the reasoning out.
- A backup masks known secret values in the reasoning column. See [Security](Security#backups).

### Images

An entry with `vision: false` gets the messages with no images. The `[image: <path>]` text stays,
so the model can call `view_image`. A call that has no use without its images, for example
`view_image`, skips each entry with no vision. When no entry of the chain has vision, the call
fails.

## System prompt

The agent builds the system prompt from these parts, in this order. A part with no content has
no header.

1. **Base prompt.** It is embedded in the binary. It tells the model who it is and how to work.
   `/prompt set <text>` replaces it for one session, and `/prompt clear` restores it.
2. **`## OWNER RULES`**: the content of `memory/rules.md`. It comes first after the base
   prompt, so a standing rule of the owner is never far down.
3. **`## MEMORY`**: the content of `memory/memory.md`.
4. **`## USER PROFILE`**: the content of `memory/user_profile.md`.
5. **`## MEMORY TOPICS`**: the topics of the memory notes in `memory/notes/`, newest
   first, at most 40. It has no note text. It shows only when the `memory` tool is
   visible.
6. **`## SKILLS`**: one line for each skill, with its name and description.
7. **`## TOOL NOTES`**: short fixed notes for some tools, when those tools are visible.
8. **Context**: the time when the session started, or the time of the latest compaction,
   the time zone, the working directory, the channel, and the chat.

An entry whose `until` date is before today does not load. The check runs only when the prompt is
built, so the prompt of a session does not change at midnight.

There is no persona file. To change the behavior, edit the memory files, write a skill, or use
`/prompt set`.

### Why the prompt stays the same

The providers have a **prompt cache**. A request that starts with the same bytes as an earlier
request costs less and starts faster. For this reason, the system prompt of a session stays
byte-stable, and each new request starts with the bytes of the request before it.

The prompt cache of Tether Agent keys a prompt by these values:

- the session
- the model pin
- the prompt override
- the compaction count and the time of the latest compaction
- the MCP generation
- the mode of the chat or topic (`/mode`)

Nothing else builds the prompt again. The reasoning effort and the fallback state are not part
of the key. An edit to memory or skills does not change a prompt that already exists. The edit
shows in these cases:

- a new session (`/new`)
- after a `/model`, `/prompt`, or `/mode` change, because each one is part of the key
- after a restart of the process, because the cache is only in memory
- after a compaction
- after `/reload-mcp`

When the agent builds the prompt of a session again because a value of the key changed, the
log shows the debug line `prompt rebuild` with the session id and the reason: `compaction`,
`mcp`, `mode`, `model`, `prompt`, or `member`. The line has no prompt text.

**The stored time.** The `## CONTEXT` section is the last part of the system prompt. It holds
only stored values, not the current time. It shows `- Session start:` with the time when the
session started, or after a compaction, `- Last compaction:` with the time of the latest
compaction. The time is in the local time zone. So a restart gives the same prompt bytes when
memory and skills did not change.

**The observed group messages.** In a group with `observe_unmentioned_group_messages`, the
agent puts the observed messages in front of the user message that comes after them. Each
addressed user message gets the observed messages since the addressed message before it, in a
context-only block. The block ends with the header `[Addressed message]`, and the text of the
user message comes after it. A block stays on its message in each later request, so the next
request starts with the same bytes. The block is only in the request. The stored messages do
not change. The system prompt tells the model to treat only the last user message as a
request.

The adapters also help the provider prompt cache:

- The agent splits the system prompt at the `## CONTEXT` header. The part before it is the
  stable part. When an adapter marks the system prompt, it marks only the stable part. So a
  request that changes only CONTEXT, for example the first request after a compaction, still
  reuses the cache of the stable part.
- The `anthropic` adapter puts at most 4 `cache_control` markers:

  | Host | Model | Markers |
  |---|---|---|
  | `api.anthropic.com` | Claude | The last tool, the stable part, and the last 2 messages |
  | Another host, for example an OpenCode `claude-` route | Claude | The stable part and the last 3 messages |
  | Any host | Another model, for example MiniMax | The last 3 messages |

- On the `openrouter` preset with a Claude, Qwen, or Kimi model, and on the `alibaba` preset
  with a Qwen model, the `openai` adapter sends content parts with a `cache_control` marker:
  on the stable part and on the last 3 messages with text. Another model gets the plain
  request.
- The `responses` adapter sends the session id as `prompt_cache_key` on the `openai` and `xai`
  presets. The `xai` preset also sends it in the `x-grok-conv-id` header.
- The `openai` adapter sends the session id as `session_id` on the `openrouter` preset, so
  OpenRouter sends the calls of one session to the same upstream provider. It sends the
  session id as `prompt_cache_key` on the `moonshot` preset.
- On the `opencode-zen` and `opencode-go` presets, each adapter sends the session id in the
  `x-opencode-session` header. OpenCode Go uses it to route a conversation and to reuse its
  prompt cache. The compaction call and the goal judge call send the session id of the chat
  in this header. They send no cache key, because their prompt does not start with the bytes
  of the chat prompt.
- The request body of each adapter has a fixed field order, so the same history gives the same
  bytes.

**The cache time.** `provider.cache_ttl` sets the cache time of the markers. The default is
`auto`.

| Value | Effect |
|---|---|
| `auto` | A chat session starts with the 5-minute cache time. When a new user turn starts 300 seconds or more after the last model call of the session, the session uses the 1-hour cache time until the process stops. |
| `5m` | Always the 5-minute cache time. |
| `1h` | The 1-hour cache time for each chat session. |
| `off` | No cache marker, no content part, no `prompt_cache_key`, no `session_id`, and no `x-grok-conv-id`, for each call. The `x-opencode-session` header stays, because OpenCode Go refuses a call without it. The automatic cache of a provider stays. |

A cron run, a `delegate_task` child, and each call outside a turn, for example the compaction
summary, the goal judge, the smart approval judge, and the check model of auto mode, always use the 5-minute cache time. A
background review and a `/memory tidy` run use the cache time of their parent session. A
restart clears the cache time of each session, so each session starts with 5 minutes again.
Only the `anthropic` adapter on `api.anthropic.com` and a Claude model on the `openrouter`
preset send the 1-hour cache time (`ttl: "1h"`). Tether Agent prices a 1-hour cache write at 2
times the input price.

## Memory

Memory has two tiers in the data folder.

The first tier is three plain text files. All three load into the system prompt of each
session:

| File | Content | Limit |
|---|---|---|
| `memory/rules.md` | Your standing rules, for example "do not send a file unless I ask". | 1000 characters (`memory.rules_char_limit`) |
| `memory/memory.md` | Facts of the agent: facts about the environment, projects, and lessons. | 2200 characters |
| `memory/user_profile.md` | Facts about you: name, preferences, and habits. | 1375 characters |

A full `rules.md` refuses a new rule. It never spills to a note, because a note does not load.
Only your own words in a chat turn, `/memory`, a card, and the dashboard write a rule.

The second tier is the memory notes. A note is one Markdown file for each topic, for
example `memory/notes/rpc.md` for the topic `rpc`. A note does not load into the system
prompt. A topic has only `a-z`, `0-9`, and `-`, and at most 48 characters. The tool
refuses a longer topic.

A note has a limit of 1 MiB. When an entry does not fit in a note, the entry goes to the
next note of the topic: `rpc-2`, then `rpc-3`, and so on. The tool result names the note
that got the entry. A next note has the line `continues: rpc` in its frontmatter. `read`
and `search` skip a note that is larger than 1 MiB. `remove` and `replace` can change a
note of up to 8 MiB, so that the agent can make a larger note from an older version
smaller.

A note starts with YAML frontmatter. `type` is the target of the first `add`, `memory` or
`user`. `modified` is the time of the last write by the tool.

```
---
type: memory
modified: 2026-11-04T09:12:44Z
---
QuickNode free plan: 10M credits/month, 15 req/s
§
Helius RPC: 1M credits/day; mainnet URL in .env
```

A line that holds only `§` separates two entries, in a memory file and in a note. One entry has at
most 4000 characters (`memory.entry_max_chars`). You can read and edit the files with any text
editor.

The agent changes memory with the `memory` tool. The tool has six actions:

- `add` adds an entry. With a `topic`, the entry goes to the note of that topic. With no
  topic, the entry goes to the memory file of the target. When the entry does not fit in
  the file, it goes to the inbox note of the target, `inbox-memory` or `inbox-user`. An
  `add` never fails because of the limit. A full `rules.md` refuses the add.
- `replace` finds an entry by a unique part of its text and replaces it. When the new
  text does not fit in the memory file, the new text goes to the inbox note, and the old
  entry leaves the file. A `replace` that makes a note larger than 1 MiB fails.
- `remove` finds an entry by a unique part of its text and removes it. When a note has no
  more entries, the tool deletes the note. With `old_text: m-<id>`, it removes the blocked entry
  with that ID. For an entry of a note, the call also needs the `topic`.
- `move` moves one entry, found by `old_text`, between a memory file and a note. `to: "note"`
  moves it out of the file of `target` into the note of `topic`. `to: "file"` moves it from the
  note of `topic` into the file of `target`. The cap of the destination applies.
- `search` finds entries by words in the three memory files and in all notes. It shows at
  most 8 matches.
- `read` shows the numbered entries of one note. The `from` parameter sets the first
  entry to show.

An entry that matches the memory threat scan shows as a `[BLOCKED m-<id>: …]` line in `search` and
`read`, and in the error text of a change. The line gives the ID, and for a note also the topic.
The file keeps the entry, and the dashboard shows it to you.

`replace` and `remove` look in the memory file of the target first. When the file has no
match, they look in all notes. With a `topic`, they look only in that note.

After a spill, and after an `add` with a topic, the result tells the model to search the
notes before it saves another fact on the same subject. Thus a note does not get the
same fact two times.

The tool has two more fields:

- `quote`: the exact words of the owner. A rule write from a chat turn needs it. A review write
  to the user profile needs it too. The quote must have 3 or more words and be a part of one
  owner message. It goes into the history, not into the file. `/memory log` shows the change.
  The change line shows the quote too: for a rule write of a chat turn with `on` or `verbose`,
  and for each write with `verbose`.
- `until`: a date `YYYY-MM-DD`, after today and at most 366 days ahead. The store adds the line
  `until YYYY-MM-DD` to the entry. The entry loads through that date. At the next write to that
  file, the store moves an expired entry to the note `archive-<target>`, for example
  `archive-memory`.

After an `add` to a memory file, the result lists up to 2 similar entries of the same file, with
their IDs. The model then checks that they are still true, and replaces or removes an old one.

The writes are atomic and use a file lock. A change to a memory file shows in the system
prompt from the next session. A `search` and a `read` show a change at once. A new note
shows in the `## MEMORY TOPICS` section from the next session. See
[Why the prompt stays the same](#why-the-prompt-stays-the-same).

### History and Undo

Each memory change writes a row to the table `memory_edits` in `state.db`: the time, the source
(`chat`, `review`, `tidy`, `owner`, `cron`, or `expiry`), the action, the old text, and the new
text. Undo of a row puts the old text back in its place. Undo applies only when the entry still
has the text of the row, so a late tap does not restore old text over a newer edit. Redo undoes
the Undo.

A background review sends one silent line after the answer, with the kind of each change. The
line has no buttons. Identical changes merge with a count, for example:

    💾 Memory note updated (add): inbox-memory (2)
    🧩 Skill created: repo-onboarding

With `memory.notifications: verbose`, the line shows the full form:

    💾 User profile updated (replace)
    Was: `<old text>`
    Now: `<new text>`
    You said: "<quote>"

A rule shows as `📌 Rule saved`, `📌 Rule changed`, or `📌 Rule removed`. With `verbose`, a chat
turn sends a line for each change. With `on`, a chat turn sends a line only for a change of
`rules.md`: an add, a replace, a remove, or a move into or out of the file. That line has the
full form. `off` sends no line. `/memory log` and `/skills log` show the changes, with an Undo
for each.

`/memory delete`, `/memory tidy`, and a saved held write send a card in the full form, with
↩ Undo (↩ Undo all for two or more items) and Undo one ›, each on its own row. After an Undo,
the card shows ↪ Redo. A card stays answerable for 30 days. A cron run sends no line and no
card. A tidy also sends one held card for each write that waits, with ❌ Drop and ✅ Save.

When you delete an entry with `/memory delete`, its text goes on a block list. A review that
tries to save the same text again is refused. When you say the fact again in a chat turn, the
block ends.

### Held writes

A memory write in a turn that read outside content waits for you: a web page, a browser page,
an MCP tool, or the result of a background subagent. A network program in `terminal` does not
hold a write. The card shows the text and the source, with ❌ Drop on top and ✅ Save below.
After 24 hours with no answer, the text goes to the note `held-memory`. The agent never reads
that note. Send `/memory held` to see the held writes. A move of a memory tidy from a note into
a memory file always waits for you, also with no outside content. With no answer after 24 hours,
such a move is dropped, and the entry stays in the note. An `add` of a tidy to `memory.md`, and a
`replace` there with a new word, wait and expire in the same way.
A cron job that read outside content cannot write memory.

### /memory tidy

`/memory tidy` starts one model run in the background. It merges entries that say the same
thing, and it moves old facts and snapshots to notes. It asks you with a card before it moves an
entry of a note into a memory file, for example a standing rule into `rules.md`. The card shows
the full entry, with ❌ Drop and ✅ Save. For a move into `rules.md` or `user_profile.md`, it also
shows your quote. With no answer after 24 hours, the entry stays in the note. When a tidy has
only such moves, its card says `Memory tidy: 1 move waits for you.` or
`Memory tidy: N moves wait for you.` The card also comes before it adds an entry to `memory.md`,
or puts a word there that no entry of the file has. The text then says "change" in place of
"move". When a move waits already from an earlier tidy, the card names `/memory held`. It adds no new facts and never drops text: a remove moves
the entry to `archive-<target>`. One card lists each change and the fill of each file, for
example "User profile 1363 → 712 of 1375".

Each move of an entry from a note into `rules.md`, `memory.md`, or `user_profile.md` runs the
memory threat scan and the block list on the entry, in a tidy run and in a chat turn. A refused
entry stays in the note.

The `session_search` tool searches the past sessions with SQLite full text search. The agent uses
it to find an old conversation. It skips the goal judge sessions and the review sessions,
because their messages repeat the chat. It finds the cron and subagent sessions. The CLI
searches all sessions. A Telegram chat searches only its own sessions, their forks, and the
runs of its own cron jobs.

SQLite refuses the syntax of some queries, for example `editor-write` or `2026-12-15`. Tether
Agent then searches one more time with the words of the query as plain text. The operators `AND`,
`OR`, and `NOT` and a `*` at the end of a word still work. The error stays for a query
with no word. It also stays for these queries, because the changed query could give a wrong
result:

- a query with `NEAR(` or `NEAR (`
- a query with the column filter `content:`
- a query with a `-` before a word
- a query with operators and parentheses
- a query that starts with `NOT`, or that has two different operators in a row, for example
  `OR NOT`. `AND NOT` works.

## Background reviews

After some turns, a background review looks at the conversation and saves what is useful:

- A **memory review** starts after each `memory.review_interval_turns` user turns (default 10).
- A **skill review** starts after each `skills.review_interval_tool_rounds` tool rounds
  (default 10). It can write a new skill or fix a skill.
- When both are due, they run as one review.
- A review also runs after a compaction and on `/new`, when the session has 6 or more user turns
  (`review.min_user_turns`). The review of a compaction looks at the messages that the saved summary
  replaces. A failed summary starts no review.

A review is a copy of the conversation in a separate `review` session. It sends the same tool
schemas as its parent and the session id of its parent as the cache key, so the prompt cache
hits. It can use only the `memory`, `skill_view`, and `skill_manage` tools. A review sends one silent line after the answer, with
all its memory and skill changes (`memory.notifications`). A review write to the user profile needs a quote of the
owner's words, and a review cannot write an owner rule. A review makes at most 3 skill
changes (`skills.review_max_changes`). A review, a cron run, and a `delegate_task` child of a
cron run cannot change a bundled skill or a skill from the hub. Before each skill change, the program copies the
skill folder to
`skills/.history/`, so `/skills undo` can restore it.

Cron runs, child runs, and reviews do not start reviews.

## Child runs

`delegate_task` starts child runs. `agent.RunChild` runs each child as one turn in a new
`subagent` session:

- The child session copies the channel data and the reasoning effort of the parent. It has no
  session key, so no channel makes it active.
- The model pin of the child is `agent.delegation_provider`. When the key is `""`, the child
  gets the pin of the parent. The child chain then follows the normal
  [fallback chain](#fallback-chain) rules.
- The child gets a short, focused system prompt, not the prompt of the parent.
- The child cannot call the tools in `agent.ChildBlockedTools`: `delegate_task`, `clarify`,
  `memory`, `execute_code`, `cronjob`, and `acp_delegate`. An orchestrator child can call `delegate_task` when the
  depth limit permits it.
- The toolsets of the child can only be smaller than the toolsets of the parent.
- `delegation.max_iterations` limits the rounds, and `delegation.child_timeout_s` limits the
  time.
- A child of a cron run follows `approvals.cron_mode`, because no user is present.
- A child of an `auto` chat uses the check model with the words that the owner typed in the
  chat session. It never sends an approval card. For a step that needs a card, the child gets
  a block and puts the step in its final report, and the parent can run the step. A child of
  a `guarded` chat sends its card. See [Security](Security#the-check-model-of-auto-mode).

The parent gets the summary of each child, with its status and its number of tool calls. After
a timeout or a cancel, the summary holds the partial text. When a child uses all rounds of
`delegation.max_iterations`, it writes a summary. That summary ends with
`[stopped: max tool rounds reached]`. If the child cannot write a summary, the parent gets the
partial text with the same marker. See [Tools](Tools#delegation).

A child does not wait for a usage limit. When a child stops at a limit, the parent gets the
entry and the reset time. The text tells the parent to delegate the task again.

## Sessions

A session is one conversation. Each session has a kind:

| Kind | Source |
|---|---|
| `chat` | `tether chat` or a Telegram chat. |
| `cron` | One cron run. |
| `subagent` | One `delegate_task` child run. |
| `review` | One background review. |
| `goal_judge` | The judge calls and the draft calls of one goal. |
| `aux` | The usage of the side calls of one session. See [Cost tracking](#cost-tracking). |

A **session key** names the place where a conversation occurs. Each key points to its current
session. Examples of keys:

- `cli:<os user>` for `tether chat`.
- `telegram:dm:<chat>` for a Telegram direct message.
- `telegram:group:<chat>[:<thread>][:<user>]` for a Telegram group.

`/new` starts a new session on the same key. `/sessions`, `/resume`, and `/fork` move between
sessions. See [Commands](Commands).

The gateway deletes `cron`, `subagent`, `review`, `goal_judge`, and `aux` sessions after
`sessions.retention_days` (default 90). Chat sessions always stay.

## Compaction

A long session can become larger than the context window of the model. Compaction makes it
smaller.

- **When:** before each model call, the agent estimates the size of the request. The estimate
  counts the text, the tool call arguments, and the stored reasoning. When the size is more
  than `context.compact_threshold` (default 0.5) of the context window, or more than
  `context.compact_at_tokens` (default 200000), compaction starts. The lower of the two sizes
  is the compaction trigger. `/compact` starts it at once.
- **What stays:** the first 3 and the last 20 messages stay as they are. Compaction never splits
  a tool call from its result.
- **What changes:** the chain of the session writes a structured summary of the messages in
  the middle. The summary has parts such as the active task, the goal, and the constraints. An
  earlier summary goes into the new summary, so early facts are not lost. An open task list of
  `todo_list` goes at the end of the summary.
- **Time:** the summary call runs inside the turn, before the next model call. Each compaction
  makes the turn wait about 2 to 3 minutes for the summary.
- **Check:** a summary replaces messages only when it has 3 or more heading lines. A heading line
  starts with 1 to 6 `#` characters and a space, or the full line is bold. The agent refuses a
  summary that reached the output limit, that the provider blocked, or that is empty. After a
  refusal, the chat keeps all its messages.
- **Storage:** the stored messages never change. A row in the `compactions` table replaces a
  range of messages with the summary in the view that goes to the model.
- **Notice:** after each automatic compaction, you see
  `🗜 Context compacted. <N> messages → 1 summary. Context: ~<before> → ~<after> tokens.`
  `context.compact_notice: false` stops this notice. The warnings below still go out. A cron
  job sends no compaction notice.
- **Failures:** a refused summary, an error or a timeout of the summary call, and an error of the
  save count as a failure. The chat keeps all its messages. The next automatic try comes 1 minute
  after the first failure, 5 minutes after the second failure, and 15 minutes after each later
  failure. When the context is over 85% of the context window, the wait is at most 1 minute.
  `/compact` runs also in a wait. After 3 failures in a row (`context.compact_max_failures`), and
  again after 6, 9, and so on, you see a warning with the cause. A good summary or a restart
  clears the count and the wait. See [Troubleshooting](Troubleshooting#context-compaction-failed).
- **Last good summary:** an older release could save a bad summary. The agent then uses the last
  good summary of the chat and the messages after it. With no good summary, it uses all messages.
  The log has one warning for such a chat. When these messages do not fit in the context window,
  the newest summary stays in use, and the log has no warning. A fallback model with a smaller
  context window can cause this. A compaction at that time builds on the bad summary, and the model
  then does not see the older messages again. The stored messages do not change.
- **No loop:** compaction cannot make the system prompt and the tool schemas smaller. When two
  compactions in a row (`context.compact_max_ineffective`) leave the request over the compaction
  trigger, automatic compaction stops, and you see a warning. It starts again when the request is
  under the trigger. `/compact` still runs. When `context.compact_at_tokens` was the lower
  trigger, the session goes back to `context.compact_threshold` of the context window. Automatic
  compaction then runs again at that size, with its own count. The warning tells you this. A
  larger `context.compact_at_tokens` stops this warning.

### Long tool output

A tool output longer than `context.tool_output_max_chars` (default 50000) keeps its head and its
tail. The full text goes to a spill file in `cache/spill/`. The program deletes spill files after
`context.spill_retention_days` (default 7).

## Database

`state.db` is a SQLite database. The driver is pure Go (`modernc.org/sqlite`), so the binary
needs no C library. The database uses WAL mode and one connection.

Migrations are SQL files in `internal/db/migrations/`. They are embedded in the binary and apply
in name order when the program opens the database:

- `001_init.sql` makes the main tables.
- `002_turn_markers.sql` adds the `turn_markers` table.
- `003_reasoning_effort.sql` adds `messages.reasoning` and `sessions.effort`.
- `004_goals.sql` adds the `goals` table and `turn_markers.in_step`.
- `005_acp_sessions.sql` adds the `acp_sessions` table.
- `006_batch_owner.sql` adds `delegation_batches.owner`.
- `007_cron_runs.sql` adds the `cron_runs` table and `cron_jobs.fail_streak`.
- `008_chat_modes_log.sql` adds the `chat_modes` and `approval_log` tables.
- `009_approval_grants.sql` adds the `approval_grants` table. It removes the old Always table.
- `010_secret_pins.sql` adds the `secret_pins` table.
- `011_held_sends.sql` adds the `held_sends` table.
- `012_cron_draft_only.sql` adds `cron_jobs.draft_only`.
- `013_cron_attention.sql` adds the error, pause, watch, and cost columns of `cron_jobs` and
  `cron_runs`.
- `014_dashboard.sql` adds the `dashboard_sessions` and `dashboard_codes` tables.
- `015_memory_learning.sql` adds the memory and skill learning tables, and
  `messages.outside` and `messages.member`.
- `016_tool_results.sql` adds `messages.is_error`, `messages.duration_ms`, and
  `approval_log.tool_call_id`.
- `017_read_indexes.sql` adds an index on the time of the assistant rows and an index on
  `sessions.parent_id`.
- `018_cache_write_tokens.sql` adds `messages.cache_write_tokens`.
- `019_code_calls.sql` adds the `code_calls` table: one row for each inner tool call of an
  `execute_code` script.
- `020_cron_binding.sql` adds `cron_jobs.script_sha256` (the hash of the script that the owner
  approved), `cron_jobs.origin_user_id`, and `cron_jobs.origin_kept`.
- `021_approval_reason.sql` adds `approval_log.reason`: the reason of a decision of the check
  model of auto mode.
- `022_limit_waits.sql` adds the `limit_waits` table and the `limit_since`, `limit_tries`,
  `limit_used_tools`, and `limit_reset` columns of `cron_jobs`.

Before it applies a migration to a database that has a schema, Tether Agent copies the file
to `snapshots/pre-<NNN>-<time>.db` in the data dir.

Do not run a second query while the rows of a query are open. The database has one connection,
so the second query waits for ever.

| Table | Content |
|---|---|
| `sessions` | One row for each session: kind, key, title, model pin, prompt override, and reasoning effort. |
| `messages` | Each message, with tool calls, reasoning, token counts, cache write tokens, latency, cost, model, and provider entry. A tool row also has the error flag `is_error` and the run time `duration_ms`. Older rows have NULL there. |
| `messages_fts` | The full text index for `session_search`. |
| `compactions` | The summaries that replace ranges of messages. |
| `cron_jobs` | The scheduled jobs. |
| `cron_runs` | The last runs of each cron job. |
| `approval_grants` | The Always answers of the approval gate: one rule, one command text, one workdir, and the same programs. |
| `chat_modes` | The `/mode` value of each chat or topic: `read-only`, `guarded`, or `auto`. A row from an older version can hold `full`, which reads as `auto`. No row means the default of the scope (`approvals.chat_mode`). |
| `approval_log` | One row for each decision of the approval gate on a request that matched a rule, with the `tool_call_id` of the tool call. A row of the check model of auto mode also holds the reason. The gateway deletes old rows. |
| `pairing` | Telegram pairing codes and approved users. |
| `active_session` | The current session of each session key. |
| `delegation_batches` | Background `delegate_task` batches. |
| `turn_markers` | The running turns, so that a restart can continue them. |
| `goals` | The goal of each session: the text, the status, the turns, the contract, the gates, and the wait, also a wait for a usage limit. |
| `acp_sessions` | The ACP session id of each session and coding agent, so that a later `acp_delegate` call can continue it. |
| `limit_waits` | One row for each chat whose work waits for the reset of a usage limit. The row ends with the wait. A stopped row ends after 30 days. |
| `kv` | Small values, for example the Telegram update offset, the home chat, the names of the Telegram chats and topics, the clean stop mark of the gateway, and the note after a `/rollback` restore. |

## Cost tracking

The agent saves usage data with each assistant message:

- input tokens, output tokens, cache read tokens, and cache write tokens
- latency to the first token and total latency
- the model and the provider entry that answered
- the cost in USD

The input tokens are the input that the provider did not read from its cache and did not write
to its cache. The cache write tokens are the input that the provider wrote to its cache in this
call. The "In" column of `/usage` shows all the prompt tokens: the input tokens, the cache read
tokens, and the cache write tokens. The cache hit rate is
`cache_read ÷ (input + cache_read + cache_write)`, as a whole percent, rounded down. In a row
from an earlier version, the cache writes of an Anthropic call are part of the input tokens, so
the sums stay correct for old rows too.

A cache write costs the cache write price of the model, else the input price. A cache write
with the 1-hour cache time costs 2 times the input price. `tether sessions export` writes
`cache_read_tokens` and `cache_write_tokens` on each line, so the export keeps the full prompt
size.

The agent calculates the cost when it saves the message. It does not calculate it again later.
The cost is empty only when the price is not known. A plan entry, for example the Z.AI Coding
Plan, also gets the API price.

The agent looks for a price in this order:

1. `pricing.overrides` in the config.
2. The OpenRouter price data, only for a `base_url` on `openrouter.ai`.
3. The LiteLLM price data. The agent tries `price_key`, then the model name with a host prefix,
   then the model name alone.

The program keeps the price data in `cache/prices.json` and downloads it again each 24 hours. The
download does not block a turn.

To see the usage, use one of these commands:

- `tether usage [today|7d|30d|all]` in a terminal.
- `/usage [today|7d|30d|all|session]` in a chat.
- `/trace [N]` in a chat shows the time and the cost of one finished turn of the session.

A range counts all chats and all groups. `all` counts all stored usage. `session` counts
the current session and its hidden child sessions at each depth: the `delegate_task`
children, the reviews, the goal judge, and the side calls.

Each goal judge call and each `/goal draft` call is saved in a hidden `goal_judge` session.

Some model calls run outside a turn. These are the side calls:

| Side call | Task name |
|---|---|
| The compaction summary | `compaction` |
| The `view_image` tool | `vision` |
| The description of a Telegram sticker | `sticker` |
| The smart approval judge and the check model of auto mode | `approval` |

Each side call writes one assistant row into a hidden `aux` session. The `aux` session is a
child of the session of the call. The row keeps the token counts, the model, the provider
entry, and the cost. Its text is the task name. It keeps no prompt and no answer. A call
with an empty answer also counts, because the provider billed it. A sticker description
has no session, so it goes to one `aux` session with no parent. The ranges count it, but
`/usage session` does not.

`/fork` copies the messages of a session with their token counts and their old times.
The usage report skips a copy: a row in a session of a visible kind that is older than its
session. So each model call counts one time. `/usage session` on a fork counts only the
calls after the fork.

## Heavy parts start late

Some parts use much memory or start a process. Tether Agent starts them only on the first call,
and it stops them when they are idle:

| Part | Starts | Stops |
|---|---|---|
| Browser (Chrome) | At the first browser tool call. | After `browser.idle_close_minutes` (default 10). |
| MCP server | At the first call to one of its tools. | After `idle_stop_minutes` (default 10). |
| Media programs | At each call. | When the call ends. |
| ACP adapter (`claude-agent-acp`, `codex-acp`) | At the first `acp_delegate` call. | After `acp.idle_timeout_s` (default 300 s). |

The dashboard starts no process. With no open page, it costs one listening socket. With an open
page and no turn, it sends a heartbeat every 15 s.

At startup, the MCP tools come from a cache on disk, so most MCP servers do not start. Only a
server with no cache file (once, to list its tools) and an `always_on` server start at
startup.

This design has two reasons:

- **Idle cost.** A feature that you configure but do not use costs almost nothing. The gateway
  can run all day on a small server.
- **Startup time.** The program must start fast. A test, `TestStartupUnder100ms`, builds the
  binary and checks that it starts in less than 100 ms. For this reason, startup does no network
  work.
