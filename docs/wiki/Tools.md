# Tools

The agent does its work through tools. Each tool belongs to one toolset. This page tells what each
toolset does, what it needs on the host, and how to configure it.

The [tool reference](https://github.com/dnwandana/tether-agent/blob/main/docs/TOOLS.md) gives the
full parameters of each tool. The
[configuration reference](https://github.com/dnwandana/tether-agent/blob/main/docs/CONFIG.md)
gives the default of each key on this page.

## The toolsets

| Toolset | Purpose | Tools | Requirement |
|---|---|---|---|
| `terminal` | Run shell commands on the host, in the foreground or in the background. | `terminal`, `request_secret` | None. Each command goes through the [approval gate](Security#the-approval-gate). |
| `file` | Read, write, and edit files. | `read_file`, `write_file`, `patch` | None. The tools refuse [protected paths](Security#protected-paths). |
| `web` | Search the web and read pages as Markdown. | `web_search`, `web_fetch` | None. |
| `browser` | Control a headless Chrome. | `browser_navigate`, `browser_click`, `browser_fill`, `browser_read`, `browser_run_js`, `browser_take_screenshot`, `browser_cookies` | Chrome or Chromium on the host. |
| `vision` | Look at an image. | `view_image` | `agent.vision_provider`, or `vision: true` on the primary provider. |
| `ask` | Ask the user a question. | `clarify` | None. |
| `memory` | Keep facts and memory notes, and search past sessions. | `memory`, `session_search` | None. |
| `skills` | Use and write skills. | `skills_list`, `skill_view`, `skill_manage` | None. |
| `cron` | Create and manage scheduled jobs. | `cronjob` | The gateway runs the jobs. |
| `delegation` | Start child agents, and give coding tasks to a coding agent. | `delegate_task`, `acp_delegate` | The gateway, for background batches. `acp_delegate` needs `acp.enabled`, an agent, and `acp.workdir_allowlist`. |
| `code_execution` | Run a Python script that calls tools. | `execute_code` | `python3` in `PATH`. |
| `media` | Make images, speech, and transcripts. | `generate_image`, `text_to_speech`, `transcribe_audio` | A backend in `media.*`. |
| `todo` | Keep a task list for work with many steps. | `todo_list` | None. |
| `mcp` | The tools of all MCP servers. | `mcp_<server>_<tool>` | The servers in `mcp.servers`. |

Each MCP server also has its own toolset, `mcp_<server>`.

Some tools are not registered when their requirement is missing:

- `view_image` needs `agent.vision_provider`, or `vision: true` on the primary provider.
- `execute_code` needs `python3` in `PATH`.
- `acp_delegate` needs `acp.enabled: true` and at least one enabled agent in `acp.agents`.
- A media tool needs a backend. `generate_image` has no default backend.

A browser tool stays registered without Chrome. A call then returns an error.

### Secrets for commands

A secret reaches a command only when you bind it. These parts work together:

- `exec_secrets` in `config.yaml` binds a secret name to the commands that may get it. Only a
  `terminal` command that runs alone gets the secret, for example
  `twine upload -p "$PYPI_TOKEN" dist/*`. `cd dist && twine upload *` gets no secret.
- `request_secret` asks you in a private chat for the value of a bound secret that is missing or
  bad. The agent never sees your reply. The redactor masks the raw value in the tool output.
- `/secrets` shows the bound names, the pins, and the marks. `/secrets set <name>` saves a value.
  `/secrets unpin <name>` removes the pins. `/secrets unpin <name> <path>` removes the pin of one program.

See [Security](Security#bound-secrets).

## Turn toolsets on or off

`toolsets.<channel>` sets the toolsets of each channel. The channels are `cli`, `telegram`,
`dashboard`, and `cron`. The default of each channel is `[all]`.
`toolsets.dashboard` is for the web dashboard.

```yaml
toolsets:
  cli: [all]
  telegram: [web, file, memory, skills, ask]
  cron: [web, file, memory]
```

- The agent does not see a hidden tool. The program removes the tool before it sends the request.
- A call to a hidden tool returns an error.
- A cron job or a `delegate_task` call can give its own `toolsets` list. That list can only make the
  set of the channel smaller. It cannot add a toolset.
- `/mode read-only` hides the tools that change things in a chat or a topic. It also refuses them at
  each call. See [Security](Security#modes-for-a-chat-or-a-topic).
- To change the toolsets themselves, edit `config.yaml`, then restart.

## Web

`web_search` searches with DuckDuckGo. It returns a numbered list of titles, URLs, and snippets.
The default is 5 results, and the maximum is 10 (`web.search_default_results` and `web.search_max_results`).

`web_fetch` downloads pages with a plain HTTP GET. It returns the main text of each page as
Markdown.

- One call takes a maximum of 5 URLs (`web.fetch_max_urls`).
- No JavaScript runs. Use the browser tools for a page that needs JavaScript.
- PDF files are not supported. The agent can download a PDF with `curl` and convert it with
  `pdftotext`.

When `web.block_private_networks` is `true` (the default), the web tools refuse loopback, private,
link-local, and CGNAT addresses. The check runs on the IP address after DNS resolution.

The result goes to the model inside an `untrusted_tool_result` block, so the model treats it as
data. See [Security](Security#untrusted-content).

## Vision

`view_image` sends one image and a question to a vision model. It returns the answer text.

- The image is a local file or an `http` or `https` URL. The maximum size is 10 MB (`media.vision_max_bytes`).
- A URL download follows `web.block_private_networks`.
- The local path can come from an `[image: <path>]` marker or from a browser screenshot.

The tool chooses its provider in this order:

1. `agent.vision_provider`, when it is set. The call goes to that provider entry only, with no
   fallback chain. The value `primary` uses the default fallback chain.
2. The primary provider, when its entry has `vision: true`. The call goes through the default
   fallback chain, but only the entries with `vision: true` get it.
3. No provider. The tool is not registered.

The same vision provider describes the static stickers that you send in Telegram. An entry with
`vision: true` also gets the images of the conversation inline. Refer to
[Providers](Providers).

## Browser

The browser tools control one headless Chrome through the Chrome DevTools Protocol. Each session
has its own tab.

The result goes to the model inside an `untrusted_tool_result` block, so the model treats it as
data. See [Security](Security#untrusted-content).

### Install Chrome

Tether Agent finds Chrome in this order:

1. `browser.chrome_path` in `config.yaml`.
2. The `CHROME_PATH` environment variable.
3. `google-chrome`, `chromium`, or `chromium-browser` in `PATH`.
4. `/snap/bin/chromium` on Linux, or the Chrome and Chromium apps on macOS.

Install Chrome with the command for your system:

| System | Command |
|---|---|
| Ubuntu | `sudo apt install chromium-browser` |
| Debian | `sudo apt install chromium` |
| macOS | `brew install --cask google-chrome` |

### How the browser runs

- Chrome starts at the first browser call.
- Chrome stops after `browser.idle_close_minutes` minutes with no browser call. The default is 10.
- All sessions use one Chrome profile in `~/.tether/cache/chrome-profile/`. The sessions share the
  cookies and the logins. The profile stays after a restart.
- `browser_cookies` with `get` returns no cookie values, only the names, the domains, the expiry,
  and the length of each value.
- The browser tools do not apply `web.block_private_networks`. A page can open a local address.

```yaml
browser:
  chrome_path: ""          # "" finds Chrome automatically
  idle_close_minutes: 10
```

## MCP servers

Tether Agent is an MCP client. It supports the stdio, Streamable HTTP, and SSE transports. It does
not support OAuth.

The result of an MCP tool goes to the model inside an `untrusted_tool_result` block, so the model
treats it as data. See [Security](Security#untrusted-content).

### Add a server

Add an entry under `mcp.servers`. Use `command` for a stdio server, or `url` for an HTTP server.

```yaml
mcp:
  servers:
    github:
      command: [npx, -y, some-mcp-server]
      env:
        GITHUB_TOKEN: "${GITHUB_TOKEN}"
    remote:
      url: https://example.com/mcp
      headers:
        Authorization: "Bearer ${REMOTE_TOKEN}"
```

- `transport` is `""` for Streamable HTTP, or `sse`.
- `env` gives variables to a stdio server. A stdio server gets no other secrets.
- `enabled: false` turns off a server and keeps its entry.
- The [configuration reference](https://github.com/dnwandana/tether-agent/blob/main/docs/CONFIG.md)
  gives the timeouts and the other keys.

### Tool names

An MCP tool has the name `mcp_<server>_<tool>`. The program changes characters that a provider does
not accept to `_`.

Two server names must stay different after this change, also when the case is ignored. For example,
`a b` and `a_b`, or `GitHub` and `github`, are the same name. The program refuses such a
configuration, because the two servers share the tool names and the cache file.

### How a server runs

An idle server costs nothing:

1. At startup, the program reads the tool list of each server from a cache in
   `~/.tether/cache/mcp-tools/`. No server process starts.
2. A server with no cache starts one time to list its tools. Then it stops.
3. The first call to a tool starts its server.
4. The server stops after `idle_stop_minutes` minutes with no call. The default is 10.

Set `always_on: true` to keep a server connected all the time.

### Filter the tools

Use `tools.include` and `tools.exclude` to limit the tools of one server.

```yaml
mcp:
  servers:
    github:
      command: [npx, -y, some-mcp-server]
      tools:
        include: [list_*, get_*, create_draft]
        exclude: [delete_*]
```

- Each entry is a raw MCP tool name, or a pattern with `*`. It is not the `mcp_<server>_<tool>` name.
- An empty `include` keeps all tools. A non-empty `include` keeps only the tools that match.
- An exclude wins over an include.
- A hidden tool is not in the prompt. A call to it fails.
- `/reload-mcp` shows "N tools hidden by tools.include or tools.exclude" for each server that hides tools.
- `/reload-mcp` and `tether doctor` warn about an entry that matches no tool.

### Tool classes

The gate gives each MCP tool one class. It reads the tool name and the hints of the server.

| Class | Example | What the gate does |
|---|---|---|
| `read` | `list_issues` | Runs with no question. |
| `write` | `create_draft` | Follows the approval gate. |
| `send` | `send_message` | Follows the approval gate. |
| `human-only` | `create_payment` | Asks the owner each time. No Always answer covers it. |

- A `read` tool runs with no question. The other classes follow the approval gate.
- In a draft-only cron job, a `read` tool that takes a URL is blocked. A tool that is `read` only
  from the hint of its server is blocked too, also with `approvals.mode: off`. To allow such a
  tool, set `tools.class` to `read` for it, then send `/reload-mcp`. A draft tool runs in such a
  job only after you gave ✅ Always for it.
- A server can select the class `read` for a tool with its hint. `/reload-mcp`, `tether doctor`,
  and the System page of the dashboard list each tool that is `read` only from the hint. Read the
  list after you add a server. Set `write` or `send` in `tools.class` for a tool that changes data.
- Set `tools.class` to give a tool the class `read`, `write`, or `send`. It cannot change a human-only
  tool.
- In `/mode read-only`, only `read` tools run.
- The gate also scans the arguments of a `send` call for secrets, card numbers, IBANs, and phone
  numbers. A finding adds the button `✅ Send redacted`.

```yaml
tools:
  class:
    create_draft: write
```

See [Security](Security#mcp-tool-classes).

### Reload the servers

Send `/reload-mcp` to read the server list again. In the Telegram menu, the command is
`/reload_mcp`. The program restarts the servers and lists their tools again. You do not have to
restart the gateway. The changes apply from the next message. The reply has one line for each
server with hint tools: `• <server>: <n> tools are read-class only from the hint of the server: <names>`.

> [!WARNING]
> Enable only MCP servers that you trust. The approval gate uses the class of the tool name. It
> cannot see what the server does with a call.

## Media

The media tools make images, speech, and transcripts. Each tool has a backend:

- `command`: a command on the host. The program runs it directly, not through a shell.
- `endpoint`: a provider entry. The tool sends the OpenAI media requests to the `base_url` of
  the entry: `/audio/speech`, `/audio/transcriptions`, or `/images/generations`. The `format` of
  the entry has no effect, and the call has no fallback chain.
- `""`: no backend. The tool is hidden.

A command template can use these placeholders: `{text}`, `{in}`, `{out}`, `{out_base}`,
`{prompt}`, and `{size}`. A media command stops after 120 seconds (`media.<backend>.timeout_s`).

### The defaults

| Tool | Default backend | Install |
|---|---|---|
| `text_to_speech` | `edge-tts --voice en-US-AriaNeural --text {text} --write-media {out}` | `pipx install edge-tts` |
| `transcribe_audio` | `whisper-cli -m ~/models/ggml-base.bin -f {in} -otxt -of {out_base}` | `brew install whisper-cpp` on macOS. Build whisper.cpp yourself on Linux. |
| `generate_image` | None | Set an `endpoint` backend. |

To use a provider endpoint, add a provider entry and point the media tool at it. An empty
`provider` uses `primary`. The entry must exist under `providers:`. If it does not exist, the
tool is hidden and the log shows a warning. A preset entry also works, because the preset fills
the `base_url` and the key.

```yaml
providers:
  primary:
    # ... your primary entry ...
  openai_audio:
    preset: openai          # reads OPENAI_API_KEY from .env
    model: <speech model>
  openai_img:
    preset: openai
    model: <image model>
media:
  tts:
    backend: endpoint
    provider: openai_audio
  image:
    backend: endpoint
    provider: openai_img
```

### ffmpeg

ffmpeg is optional. It does two jobs:

- It changes audio to 16 kHz WAV before the speech-to-text command.
- It changes speech output to OGG/Opus, so Telegram can show it as a voice note. Without ffmpeg,
  Telegram gets the audio as a file.

### Voice notes in Telegram

When speech-to-text is set up, the program transcribes each voice note before the agent reads it.
Without speech-to-text, the agent gets the text
`[voice message received, but transcription is not set up]`.

## Delegation

`delegate_task` starts child agents. Each child runs in a new session with a short, focused
prompt. The parent sees only the summary of each child.

There are two modes:

- One `goal` starts one child.
- A `tasks` list starts a batch of children that run in parallel.

### The limits

| Key | Default | Effect |
|---|---|---|
| `delegation.max_concurrent_children` | `5` | The maximum number of children at the same time. |
| `delegation.max_iterations` | `50` | The maximum number of tool rounds in one child. |
| `delegation.child_timeout_s` | `600` | The timeout of one child, in seconds. |
| `delegation.max_spawn_depth` | `1` | The depth of child agents. With `1`, a child cannot start a child. |

`agent.delegation_provider` can give the children a different provider entry, for example a
less expensive model. The child chain starts at that entry, then `primary` and the entries of
`agent.fallback`. When the key is `""`, the children use the chain of the parent session. A
child also copies the reasoning effort of the parent session. Refer to
[How It Works](How-It-Works#child-runs).

### What a child cannot do

A child cannot call these tools:

- `delegate_task` (an orchestrator child can, when the depth limit permits it)
- `clarify`
- `memory`
- `execute_code`
- `cronjob`
- `acp_delegate`

A child can only make its toolsets smaller than the toolsets of its parent.

### Background batches

In the gateway, `background: true` returns a batch id at once. The parent can continue its work.
When the batch ends, the results come back as a new turn with the text
`[Background delegation <id> finished]`. `/stop` cancels the children.

The second line of that text names a result file with the full results as JSON:

```text
[Background delegation bg_04c15f37b175 finished]
Result file (kept 7 days): /home/u/.tether/cache/spill/delegate_task-20261224-160547a1b2c3.txt
{"results":[…]}
```

- The file is for `python`, `jq`, or a skill script. `read_file` cuts each line at 2000
  characters.
- The redactor masks the summary and the error of each result, so the file stays valid JSON. The
  program deletes it after `context.spill_retention_days`
  days (default 7).
- When a child read outside content, the file name starts with `delegate_outside`, and
  `read_file` gives its text as untrusted content.
- When the write of the file fails, the text has no path line. The JSON is always in the
  text.
- The agent must not read `state.db` for the results. When the file is gone, it uses the JSON
  of the message, or it runs the tasks again.

A batch that runs for 3 minutes or more shows one status message in the chat of the session.
The message has no sound. It shows the run time and the count of finished tasks, and it
changes each minute. At the end, it shows the end line:

```text
⏳ Background delegation still runs · 6 min · 3 of 4 tasks done
✅ Background delegation done · 10 min · 4 of 4 tasks
```

- A batch with a failed task ends with `· 1 failed`, with the count of failed tasks.
- `/stop` changes the message to `⏹ Background delegation stopped · 6 min · 2 of 4 tasks done`.
- When you delete the message, the bot does not update it again. The results still come.
- When the gateway stops, the message shows "stopped: the gateway stops". A crash of the
  gateway leaves the last text.
- The status message is for you only. The agent does not see it, and it does not start a turn.

On Telegram, `telegram.tool_progress: off` turns off the status message. See
[Telegram](Telegram#typing-and-tool-status-lines).

### Coding agents

`acp_delegate` gives a coding task to an external coding agent, for example Claude Code. The
coding agent runs on the host as a separate process. Tether Agent talks to it over the Agent
Client Protocol (ACP). The coding agent uses its own login. Tether Agent never sends it an API
key.

The tool has these arguments:

| Argument | Required | Meaning |
|---|---|---|
| `agent` | yes | The id of an enabled agent in `acp.agents`. |
| `task` | yes | The full task brief. The coding agent sees only this text and the files. |
| `workdir` | yes, except in `tether chat` | The folder of the repository. It must be inside an entry of `acp.workdir_allowlist`. `tether chat` uses its current folder. |
| `model` | no | A model that the agent offers. |
| `permission_preset` | no | The config preset or a stricter one. |
| `timeout_s` | no | The limit of this turn. At most `acp.turn_timeout_s`. |

The permission preset sets what the coding agent asks before it acts. The presets, from strict
to loose, are `all`, `risky`, `auto`, and `folder`. The default is `auto`. Each request of the
coding agent comes to you as an approval with three buttons: "Deny", "Once", and
"Session". A request with no session answer, for example a compound command, has
two buttons: "Deny" and "Once". A command with the note `(the command could not be read)` also has
two buttons. The card says what "Session" permits, for example each later file search in the work
folder. There is no "Always" button. No answer in
`approvals.timeout_s` denies the request. Refer to [Security](Security#coding-agents).

The status message shows the `acp_delegate` call as its own tool line. Below it, the status
message shows one line for each tool call of the coding agent, for example:

```text
🤖 acp_delegate: "Fix the flaky cron test"
🔀 [claude-code] edit "internal/acp/client.go"
```

The coding agent session belongs to the Tether session:

- A later task in the same session continues the context of the coding agent, also after an
  idle stop or a restart.
- An error also keeps the context. Examples are a rejected `model`, a mode that the agent does
  not offer, a login error, a crash, and `/stop` or the turn timeout during the setup.
- When the agent reports another mode after the mode change, and that mode is not stricter,
  the next task starts a new ACP session. When a task cannot continue the earlier ACP session,
  the tool result says `the earlier context of the coding agent is lost`.
- `/new`, `/reset`, and `/delete` close the coding agent session. The next task starts a new
  one.
- `/stop` cancels the running task. Open approvals then end.
- `acp.max_sessions` limits the number of coding agent processes in each Tether process.

A cron job and a `delegate_task` child cannot use `acp_delegate`.

Set up the host before you turn on the tool:

1. Install Node 22 or later.
2. Run `npm i -g @agentclientprotocol/claude-agent-acp`. Do not use `--omit=optional`.
3. Run `claude` once as the user that runs `tether`, and sign in.
4. Set `acp.enabled`, `acp.workdir_allowlist`, and `acp.agents`. Refer to
   [Configuration](Configuration).
5. Run `tether doctor`. It starts each enabled agent once and shows the result.

On a host with nvm, set `command` to the absolute path of the adapter. The `tether` service does
not have the `PATH` of your shell.

## Code execution

`execute_code` runs a Python script on the host. It needs `python3` in `PATH`.

The script can call some tools as Python functions:

```python
from tether_tools import web_fetch, ToolError
```

The tools that a script can call depend on `code_execution.callable`:

- `core` (the default): `web_search`, `web_fetch`, `read_file`, `write_file`, `patch`,
  `terminal`, `session_search`, `skills_list`, and `skill_view`.
- `all`: the `core` tools, `view_image`, and each MCP tool of the session. In a function
  name, each character that Python does not accept becomes `_`.

Each call goes through the same checks as a call from the model. The tools of the turn limit
the set, so a member turn gets only the member tools.

The module also has these helpers:

- `call(tool, **args)` calls a tool by its real name. It returns the parsed JSON when the
  result is a JSON object or array, and the text otherwise.
- `attempt(tool, **args)` returns a `ToolResult` with `.ok`, `.text`, `.json`, and
  `.error`. It never raises.
- `parallel(calls, workers=None)` runs a list of `(tool, args)` pairs at the same time. It
  returns a list of `(ok, text_or_error)` in the order of `calls`. It never raises.
- A failed call of a tool function or of `call` raises `ToolError`. `ToolError.tool` names
  the tool.

```python
from tether_tools import parallel

paths = ["notes/a.md", "notes/b.md", "notes/c.md"]
for ok, text in parallel([("read_file", {"path": p}) for p in paths]):
    print(ok, text.splitlines()[0] if ok else text)
```

Read calls run at the same time, up to `agent.tool_concurrency`. A call of a tool that is
not safe to run in parallel, for example `terminal` or `write_file`, runs alone.

The agent uses `execute_code` when 3 or more related tool calls need logic between them: a
loop, a filter of large output, or independent calls that can run in parallel. It uses a
direct call for one call, for a result that it must read in full, and for anything that
needs you.

Each tool call of a script gets one row in the `code_calls` table. The dashboard shows the
rows under the output of the script, in the table "Script calls". `tether sessions trace`
prints one line for each call. `/trace` shows the count of the calls and of the failed
calls. The model does not read the rows.

| Key | Default | Effect |
|---|---|---|
| `code_execution.timeout_s` | `300` | The timeout of one script, in seconds. The time at an approval prompt does not count, up to `approvals.timeout_s` in total. |
| `code_execution.max_tool_calls` | `50` | The maximum number of tool calls from one script. |
| `code_execution.max_stdout_bytes` | `50000` | The maximum output that goes back to the model. |
| `code_execution.max_stderr_chars` | `10000` | The maximum length of the stderr text that a failed script returns, in characters. |
| `code_execution.callable` | `core` | The tools that a script can call: `core` or `all`. `all` adds `view_image` and the MCP tools. A change needs a restart. |

- The script runs in a scratch folder.
- The script gets an environment with no secrets. The only exception is the names in
  `terminal.env_passthrough`.
- A bound secret of `exec_secrets` never reaches a script.
- Each script needs an approval for the rule `execute_code` (`run a Python script on the
  host`). Each new script text needs one approval. A ✅ Session answer covers only the same
  script text. A script with a literal dangerous command, or with the name of a protected path,
  asks each time. A joined path counts too, for example `Path.home()/'.tether'/'.env'`.
  In an `auto` chat, a script with a literal dangerous command that is hard to
  undo goes to the check model, and the gate does not ask. A script that names only `skills/` or
  a memory file also goes to the check model. A script with the name of a core path, for example
  `config.yaml` or `.env`, still asks. Refer to
  [Security](Security#scripts-of-execute_code).
- When the text of a script names a network module, for example `requests` or `httplib2`, the model
  gets the output of the script as untrusted content, and the memory writes of the turn wait for
  you.
