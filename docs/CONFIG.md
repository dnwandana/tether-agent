# Configuration reference

Tether Agent reads all settings from one file: `~/.tether/config.yaml`. Put secrets in
`~/.tether/.env`, not in the config file. [SECURITY.md](SECURITY.md) tells how the program
keeps the secrets safe.

## How the file works

- Every key has a default. The tables below give each key, its default, and its effect.
- A missing file is valid, but `providers.primary` is necessary. Run `tether setup` to
  write the first file.
- Each string value can refer to an environment variable with `${VAR}`. The program reads the
  value from the process environment first, then from `.env`.
- A reference to a variable that is not set stops the load. The error names the variable and
  the key.
- An enum key with an unknown value stops the load. The error gives the permitted values.
- A number below its minimum, or above its maximum, stops the load. A time in seconds has a
  maximum of 2592000 (30 days). Some pairs must be in order, for example `cron.grace_min_s`
  and `cron.grace_max_s`. The error names the key.
- A config change applies after a restart. There are two exceptions:
  - The program reads the skills again at the start of each session.
  - The `/reload-mcp` command reloads the MCP servers.
- `--data-dir` or the `TETHER_HOME` environment variable moves the data folder from
  `~/.tether`.

In a key, `<name>` is a name that you choose. For example, `providers.<name>.model` can be
`providers.primary.model` or `providers.cheap.model`.

An empty string is `""`. An empty list is `[]`. An empty map is `{}`.

## providers

Each entry is one model endpoint. The entry `primary` is necessary. Other keys can refer to any
entry by its name. `agent.fallback` gives the entries that get a call when the entries before them
fail. "The fallback chain" below links to the rules for the next entry. An entry
with the name `fallback` is the old shape of `agent.fallback`: when `agent.fallback` is absent, the
agent uses that entry as the only fallback.

An entry with `preset` takes the values of a known endpoint from the table below:

- An empty `format` or `base_url` takes the value of the preset. A value that you set wins.
- An empty `api_key` takes the value of the key env of the preset. This occurs only when the
  `base_url` is the URL of the preset, so the key of a preset never goes to another host.
- A key env that is set but empty counts as not set.
- The URL compare ignores a trailing slash.
- The quirks and the effort style of the preset also apply only on the URL of the preset.
- The preset does not fill `model`. Each entry must set it.

An entry is not usable when it has no model. An entry with a preset is also not usable when it
has no API key. The entry `primary` that is not usable stops the load. Another entry that is not
usable loads, and the agent logs a warning for it. The fallback chain skips the entry, so no call
goes to it. `/model` refuses the entry and shows the cause.

An entry with no preset and no `api_key` loads. The agent sends no auth header to it, for example
to a local model server.

The key `flat_rate` is removed. The usage report counts every provider in dollars. The program
ignores the key, and `tether doctor` gives a warning for it.

| Wizard item | Preset | Format | Base URL | Key env | Quirks |
|---|---|---|---|---|---|
| Alibaba | `alibaba` | `openai` | `https://dashscope-intl.aliyuncs.com/compatible-mode/v1` | `DASHSCOPE_API_KEY` | `reasoning_content` |
| Anthropic | `anthropic` | `anthropic` | `https://api.anthropic.com` | `ANTHROPIC_API_KEY` | none |
| DeepSeek | `deepseek` | `openai` | `https://api.deepseek.com/v1` | `DEEPSEEK_API_KEY` | `reasoning_content` |
| MiniMax | `minimax` | `anthropic` | `https://api.minimax.io/anthropic` | `MINIMAX_API_KEY` | `bearer_auth` |
| Moonshot | `moonshot` | `openai` | `https://api.moonshot.ai/v1` | `MOONSHOT_API_KEY` | `reasoning_content`, `prompt_cache_key` |
| Ollama | `ollama-cloud` | `openai` | `https://ollama.com/v1` | `OLLAMA_API_KEY` | none |
| OpenAI | `openai` | `responses` | `https://api.openai.com/v1` | `OPENAI_API_KEY` | `prompt_cache_key` |
| OpenCode, Go | `opencode-go` | by model (see Providers) | `https://opencode.ai/inference/go` | `OPENCODE_GO_API_KEY` | `opencode_session` |
| OpenCode, Zen | `opencode-zen` | by model (see Providers) | `https://opencode.ai/inference` | `OPENCODE_ZEN_API_KEY` | `opencode_session` |
| OpenRouter | `openrouter` | `openai` | `https://openrouter.ai/api/v1` | `OPENROUTER_API_KEY` | `openrouter_headers`, `session_id` |
| xAI | `xai` | `responses` | `https://api.x.ai/v1` | `XAI_API_KEY` | `conv_id_header`, `prompt_cache_key` |
| Z.AI, Pay as you go | `zai` | `openai` | `https://api.z.ai/api/paas/v4` | `ZAI_API_KEY` | `reasoning_content`, `keep_thinking` |
| Z.AI, Coding Plan | `zai-coding` | `openai` | `https://api.z.ai/api/coding/paas/v4` | `ZAI_API_KEY` | `reasoning_content` |

The `openrouter` and `alibaba` presets also send prompt cache markers for some model
families. The family comes from the model ID: the text after the last `/`, in lower case,
that starts with `claude`, `qwen`, or `kimi`. `openrouter` marks the `claude`, `qwen`, and
`kimi` families. `alibaba` marks the `qwen` family. Refer to
[Providers](https://github.com/dnwandana/tether-agent/wiki/Providers#quirks).

The quirks change the requests to one provider:

- `conv_id_header`: the Responses call sends the session id in the `x-grok-conv-id` header.
- `prompt_cache_key`: the Responses call or the chat call sends the session id as
  `prompt_cache_key`. The provider uses the key for its prompt cache.
- `session_id`: the chat call sends the session id as `session_id`. OpenRouter sends the
  calls of one session to the same upstream provider, so the upstream can reuse its prompt
  cache.
- `openrouter_headers`: the chat call and the model list call send `HTTP-Referer` and `X-Title`.
  These headers name Tether Agent to OpenRouter.
- `reasoning_content`: the adapter reads the reasoning text from the `reasoning_content` field of
  the stream. It sends the field back on each assistant message. The value is the stored text
  when the same endpoint and model wrote it, else one space.
- `keep_thinking`: the request sends `thinking` with `clear_thinking: false`, so Z.AI keeps the
  thinking of earlier turns.
- `bearer_auth`: the calls of the `anthropic` format send the key as `Authorization: Bearer
  <key>`, not as `x-api-key`.
- `opencode_session`: each call sends the session id in the `x-opencode-session` header.
  A call with no session, for example the doctor test call or a model list call, sends a
  new random id. OpenCode Go needs the header to route a conversation and to reuse its
  prompt cache. An entry on the host `opencode.ai` gets the quirk with no preset.
- `no_encrypted_reasoning`: the Responses call does not ask for the encrypted reasoning
  and sends no stored reasoning back. OpenCode refuses encrypted reasoning that another
  upstream account issued.

The `opencode-zen` and `opencode-go` presets pick the wire format, the effort style, and
more quirks for each model from a route table. Some routes add `reasoning_content`,
`bearer_auth`, `prompt_cache_key`, or `no_encrypted_reasoning`. Refer to
[Providers](https://github.com/dnwandana/tether-agent/wiki/Providers#notes-for-some-providers).

The Ollama preset is Ollama Cloud. For a local model server, for example Ollama, LM Studio, or
llama.cpp, use an entry with no preset: set `format: openai` and a `base_url` such as
`http://localhost:11434/v1`. The preset `ollama` is removed, and a config that uses it does
not load. The error tells what to set in its place.

| Key | Default | Effect |
|---|---|---|
| `providers.<name>.preset` | `""` | The id of a preset from the table above. It fills `format`, `base_url`, the key env, and the quirks. `""` is an entry with no preset. An unknown id stops the load, and the error gives the known ids. |
| `providers.<name>.format` | `""` | The wire format of the endpoint: `openai`, `anthropic`, or `responses`. It is necessary only for an entry with no preset. The `opencode-zen` and `opencode-go` presets pick the format of each model. On these presets, a `format` other than `openai` needs a `base_url` with the full API URL, for example `https://opencode.ai/inference/go/anthropic/v1`. Else the load stops. |
| `providers.<name>.base_url` | `""` | The base URL of the API, for example `https://openrouter.ai/api/v1`. With `format: anthropic`, the chat call goes to `<base_url>/v1/messages`, or to `<base_url>/messages` when the URL ends in `/v1`. The model list call uses the same rule. |
| `providers.<name>.api_key` | `""` | The API key. Use `${VAR}` and keep the value in `.env`. |
| `providers.<name>.model` | `""` | The model name that the agent sends to the endpoint. |
| `providers.<name>.vision` | `false` | When `true`, images go inline to this model. When `false`, the `view_image` tool uses `agent.vision_provider`. |
| `providers.<name>.context_window` | `0` | The context window in tokens. `0` takes the value from the price data. When the price data has no value, the agent uses `provider.default_context_window` (128000). |
| `providers.<name>.price_key` | `""` | The LiteLLM price key, for example `zai/glm-5.3`. Set it when the automatic key match fails. |
| `providers.<name>.effort` | `""` | The reasoning effort of this entry: `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, or `max`. `""` sends no effort field, so the provider uses its default. The `/effort` command of a session wins. The compaction summary does not use the level of `/effort`. It uses this key, but at most `low`. With `""`, the summary sends `low`, but a model with the MiniMax or the Qwen effort style gets no effort field. Each level goes to the nearest level that the provider accepts. The effort style of a preset applies only on the preset URL. Else the entry uses the standard style of its `format`. When the entry rejects the effort with an HTTP 400 that names `effort`, `reasoning`, or `thinking`, the chain sends the call again with no effort. When that call works, the entry gets no effort until a restart. A rejected level of a compaction summary changes only that summary. |

### The fallback chain

Each model call goes through a chain of entries: the pinned entry, then `primary`, then the
entries of `agent.fallback`. The wiki page
[The fallback chain](https://github.com/dnwandana/tether-agent/wiki/Providers#the-fallback-chain)
gives the order, the failures that move a call to the next entry, and the wait times.

## provider

These keys apply to all entries of `providers`.

| Key | Default | Effect |
|---|---|---|
| `provider.failure_skip_s` | `60` | The time in seconds that the chain skips an entry after the entry fails before the first byte. A used-up plan quota skips the entry until its reset time instead. When only the `Retry-After` header names that time, the skip ends after at most 4 hours. A limit for one model skips only that model of the entry. The minimum is 1. The maximum is 2592000. |
| `provider.anthropic_max_tokens` | `8192` | The `max_tokens` value of a call to an `anthropic` entry when the call sets no value. A value above the output limit of the model gives HTTP 400 on each call. The chain then skips the entry and uses the fallback. The minimum is 1. |
| `provider.cache_ttl` | `auto` | The cache time of the prompt cache markers and keys that Tether Agent sends. `auto` starts each chat session on 5 minutes. When a new user turn starts 300 seconds or more after the last model call of the session, the session uses 1 hour until the process stops. `5m` always uses 5 minutes. `1h` uses 1 hour for each chat session. Only an `anthropic` entry on `api.anthropic.com` and a Claude model on `openrouter` can use 1 hour. Other hosts keep the time of the provider. A machine session (for example cron) and each call outside a turn (compaction, goal judge, guard, smart approval, the check of an `auto` chat, vision, doctor) always use 5 minutes. `off` sends no cache marker, no cache part, no `prompt_cache_key`, no `session_id`, and no `x-grok-conv-id`, for each call. `off` keeps the `x-opencode-session` header, because OpenCode Go refuses a call without it. `off` does not stop the automatic caches of the providers. An empty value is `auto`. |
| `provider.model_cache_ttl_s` | `3600` | The time in seconds that `/model` keeps the model list of an entry. The minimum is 1. The maximum is 2592000. |
| `provider.model_list_timeout_s` | `10` | The time limit of one model list call of `/model`, in seconds. `tether setup` does not use it. The minimum is 1. The maximum is 2592000. |
| `provider.default_context_window` | `128000` | The context window in tokens when the entry and the price data give no value. The minimum is 1000. |

## agent

| Key | Default | Effect |
|---|---|---|
| `agent.max_turns` | `90` | The maximum number of tool rounds in one turn. After the last round, the model writes a summary. |
| `agent.tool_concurrency` | `4` | The maximum number of tool calls that run at the same time in one round. It also limits the parallel tool calls of one `execute_code` script. |
| `agent.vision_provider` | `""` | The provider entry for `view_image`. `""` uses the default chain when `primary` has `vision: true`. Else the agent has no `view_image` tool. `primary` uses the default chain. In the default chain, the call goes only to the entries with `vision: true`. Another name uses that entry alone, with no fallback. |
| `agent.delegation_provider` | `""` | The provider for child runs of `delegate_task`, as `name` or `name:model`. The value is the pin of the child session, so that entry is first in the chain of the child. `""` uses the pin of the parent session. |
| `agent.restart_drain_timeout_s` | `180` | The maximum time in seconds that a stop or a restart waits for the running turns. The turns that still run after it are cancelled, and they continue after the restart. `tether setup` writes `TimeoutStopSec` from this value. |
| `agent.fallback` | `[]` | The ordered list of entry names after `primary` in the chain (see "The fallback chain"). Each name must be an entry in `providers`. The list must not contain `primary` or a name two times. The default is no key. With no key, the list is the entry `fallback` when it exists, else there is no fallback. An explicit `[]` turns off the fallback. |
| `agent.resume_freshness_s` | `3600` | A turn that a restart or a crash cut continues at the next start when the cut is not older than this time, in seconds. `0` turns off the resume. An active goal also continues only within this time. Else it pauses. `0` pauses each goal. A goal that waits for a usage limit keeps its wait. |
| `agent.limit_wait_max_s` | `691200` | The longest wait for the reset of a used-up quota, in seconds. Work that stops at a limit waits, and it continues by itself after the reset. This applies to chats, goals, cron jobs, and an open `tether chat`. When the reset is later than this time, the work stops with a message. When the provider names no reset time, the tries end after at most 24 hours. `0` turns the wait off, also for the waits that exist. Another value must be from 60 to 2764800. |
| `agent.stream_idle_timeout_s` | `300` | A model call stops when its stream sends no data for this time, in seconds. The turn keeps the partial answer and ends with an error. The minimum is 1. The maximum is 2592000. |
| `agent.max_same_tool_failures` | `3` | The turn stops when the model calls an unknown tool, or sends JSON arguments that are not valid, this number of times in a row. The minimum is 1. |
| `agent.tool_preview_chars` | `40` | The maximum length, in characters, of the argument preview in a tool status line on Telegram and in the CLI. The minimum is 4. |

## context

| Key | Default | Effect |
|---|---|---|
| `context.compact_threshold` | `0.5` | Compaction starts when the context is above this part of the context window, or above `context.compact_at_tokens`. |
| `context.compact_at_tokens` | `200000` | Compaction also starts when the context is above this number of tokens. `0` turns the cap off. Another value must be from 50000 to 2147483647. |
| `context.protect_first_n` | `3` | Compaction keeps this number of messages at the start of the conversation. |
| `context.protect_last_n` | `20` | Compaction keeps this number of messages at the end of the conversation. |
| `context.summary_target_ratio` | `0.2` | The target size of the compaction summary, as a part of the trigger size. |
| `context.tool_output_max_chars` | `50000` | A longer tool output keeps its head and its tail. The full output goes to a spill file in `cache/spill/`. |
| `context.spill_retention_days` | `7` | The program deletes spill files that are older than this number of days. A value of 0 or less uses the default. |
| `context.summary_timeout_s` | `300` | The time limit of one compaction summary call, in seconds. The minimum is 1. The maximum is 2592000. |
| `context.summary_min_tokens` | `2000` | The lowest token budget of a compaction summary. It must not be more than `context.summary_max_tokens`. The minimum is 100. |
| `context.summary_max_tokens` | `12000` | The highest token budget of a compaction summary. The output limit of the call is 130% of the budget, plus up to 12000 tokens for the thinking of the model. When the provider answers with HTTP 400 or 422, the program sends the call one more time with no tokens for the thinking. The minimum is 100. |
| `context.compact_max_failures` | `3` | After this number of failed compactions in a row, the program tells the user. It tells the user again at each multiple of this number. After a failure, the next automatic try waits 1 minute, then 5 minutes, and then 15 minutes after each later failure. When the context is over 85% of the context window, the wait is at most 1 minute. `/compact` ignores the wait. The minimum is 1. |
| `context.compact_max_ineffective` | `2` | After this number of compactions in a row that leave the context over the compaction trigger, the automatic compaction stops until the context is under the trigger again, and the program tells the user. When `context.compact_at_tokens` was the lower trigger, automatic compaction then waits for `context.compact_threshold` of the context window. The minimum is 1. |
| `context.compact_notice` | `true` | After each automatic compaction, the program sends a notice with the number of replaced messages and the context size before and after. `false` stops this notice. The failure notice and the stop warning still go out. |

## sessions

| Key | Default | Effect |
|---|---|---|
| `sessions.retention_days` | `90` | The gateway deletes an automatic session when its last activity is older than this number of days. `0` keeps all sessions. |
| `sessions.search_default_results` | `5` | The number of `session_search` results when the call sets no limit. It must not be more than `sessions.search_max_results`. The minimum is 1. |
| `sessions.search_max_results` | `20` | The maximum number of `session_search` results. The minimum is 1. |
| `sessions.scroll_default_window` | `10` | The number of messages in a `session_search` scroll when the call sets no window. It must not be more than `sessions.scroll_max_window`. The minimum is 1. |
| `sessions.scroll_max_window` | `50` | The maximum number of messages in one `session_search` scroll. The minimum is 1. |

The gateway deletes old automatic sessions when it starts, and then one time each day (`gateway.housekeeping_interval_s`). These
kinds of session are automatic:

- `cron`: one session for each cron run.
- `subagent`: one session for each `delegate_task` child.
- `review`: one session for each background review.
- `goal_judge`: one session for the judge calls and the draft calls of each goal.

The deletion also removes the messages, the search index rows, the compaction rows, the key
mappings, the goal rows, and the finished delegation batches of the session. Chat sessions from
the CLI and Telegram always stay. A session that a deleted session started, for example a fork,
stays with no parent.

## memory

| Key | Default | Effect |
|---|---|---|
| `memory.memory_char_limit` | `2200` | The maximum size of `memory/memory.md`, in characters. |
| `memory.user_char_limit` | `1375` | The maximum size of `memory/user_profile.md`, in characters. |
| `memory.rules_char_limit` | `1000` | The maximum size of `memory/rules.md`, in characters. The owner rules load first in the system prompt. A rule that does not fit is refused. It does not go to a note. A value of 0 or less uses the default. |
| `memory.review_interval_turns` | `10` | A background memory review starts after this number of user turns. `0` stops the reviews. |
| `memory.notifications` | `on` | `off` sends no line after a review or a chat turn. `on` sends one silent line with the kind of each change after a review, and the full line with the quote after each chat-turn write to `rules.md`. `verbose` also shows the new text, and a chat turn with a memory write also sends the line. A held write always sends its card. Undo goes through `/memory log` and `/skills log`. With `on`, another chat-turn write shows only as the tool status line, and with `telegram.tool_progress: off` or `telegram.cleanup_progress: true` it shows in no message. |
| `memory.entry_max_chars` | `4000` | The maximum length of one memory entry, in characters. The memory threat scan uses the same limit. The minimum is 100. |
| `memory.lock_wait_s` | `30` | The maximum time that a memory change waits for the file lock, in seconds. The minimum is 1. The maximum is 2592000. |
| `memory.read_max_chars` | `32000` | The maximum length of the result of a memory `read` action, in characters. The minimum is 1000. |
| `memory.search_max_hits` | `8` | The maximum number of hits of a memory `search` action. The minimum is 1. |
| `memory.prompt_max_topics` | `40` | The maximum number of note topics in the MEMORY TOPICS section of the system prompt. The minimum is 1. |

## review

The background memory and skill review.

| Key | Default | Effect |
|---|---|---|
| `review.max_rounds` | `16` | The maximum number of tool rounds in one background review. The minimum is 1. |
| `review.max_concurrent` | `2` | The maximum number of background reviews that run at the same time. The other reviews wait. The minimum is 1. |
| `review.min_user_turns` | `6` | A review at compaction or at `/new` starts only when the session has this number of user turns or more. The minimum is 1. |

## skills

| Key | Default | Effect |
|---|---|---|
| `skills.external_dirs` | `[]` | More skill folders. The agent reads them but never writes to them. |
| `skills.review_interval_tool_rounds` | `10` | A background skill review starts after this number of tool rounds. `0` stops the reviews. |
| `skills.guard` | `true` | When `true`, the skill guard scans agent-written skills and skills in external folders. The gateway also scans the local skills in the background, and it sends the owner one message for the new dangerous skills. |
| `skills.git_timeout_s` | `120` | The time limit of each git call of `tether skills`, in seconds. The minimum is 1. The maximum is 2592000. |
| `skills.skill_md_max_chars` | `100000` | The maximum length of a `SKILL.md` file that `skill_manage` writes, in characters. The minimum is 1000. |
| `skills.support_file_max_bytes` | `1048576` | The maximum size of a support file that `skill_manage` writes, in bytes. The minimum is 1024. |
| `skills.view_max_linked_files` | `50` | The maximum number of support files that `skill_view` lists. The minimum is 1. |
| `skills.review_max_changes` | `3` | The maximum number of skill changes in one background review. The review refuses each change after this number. A value of 0 or less uses the default. |
| `skills.history_keep` | `5` | The number of copies that `skills/.history/` keeps for each skill. Each skill change makes a copy first, so the owner can undo the change. A value of 0 or less uses the default. |
| `skills.curator.enabled` | `true` | When `true`, the gateway runs the skill curator. The curator moves a skill with no read to `skills/.archive/`. It never deletes a skill. |
| `skills.curator.interval_hours` | `168` | The minimum time between two curator runs, in hours. A value of 0 or less uses the default. |
| `skills.curator.min_idle_hours` | `2` | The curator runs only when no chat session was active for this number of hours. A value of 0 or less uses the default. |
| `skills.curator.stale_after_days` | `14` | A skill with no read for this number of days is stale. `/skills stale` lists it. A value of 0 or less uses the default. |
| `skills.curator.archive_after_days` | `30` | The curator archives a skill with no read for this number of days. A value of 0 or less uses the default. A value lower than `skills.curator.stale_after_days` uses that value. |

## web

| Key | Default | Effect |
|---|---|---|
| `web.search_backend` | `duckduckgo` | The backend of `web_search`. v1 has only `duckduckgo`. |
| `web.fetch_max_urls` | `5` | The maximum number of URLs in one `web_fetch` call. |
| `web.fetch_max_bytes` | `750000` | The maximum size of one page that `web_fetch` downloads. |
| `web.block_private_networks` | `true` | When `true`, the web tools refuse loopback, private, link-local, and CGNAT addresses. |
| `web.http_timeout_s` | `30` | The time limit of one HTTP request of `web_search` and `web_fetch`, in seconds. The minimum is 1. The maximum is 2592000. |
| `web.search_default_results` | `5` | The number of `web_search` results when the call sets no limit. It must not be more than `web.search_max_results`. The minimum is 1. |
| `web.search_max_results` | `10` | The maximum number of `web_search` results. The minimum is 1. |

## browser

| Key | Default | Effect |
|---|---|---|
| `browser.chrome_path` | `""` | The path of the Chrome program. `""` uses the `CHROME_PATH` environment variable, then finds Chrome or Chromium in `PATH`. Then it tries `/snap/bin/chromium` on Linux, and the Chrome and Chromium apps on macOS. |
| `browser.idle_close_minutes` | `10` | The program stops Chrome after this number of minutes with no browser call. |
| `browser.action_timeout_s` | `30` | The time limit of each browser action, in seconds. The minimum is 1. The maximum is 2592000. |
| `browser.navigate_excerpt_chars` | `2000` | The length of the page text excerpt that `browser_navigate` returns, in characters. The minimum is 100. |
| `browser.settle_s` | `0.5` | The wait after a page is ready, in seconds, so that the page scripts can render. It must be less than `browser.action_timeout_s`. The value must be above 0. The maximum is 2592000. |

## terminal

| Key | Default | Effect |
|---|---|---|
| `terminal.default_timeout_s` | `120` | The default timeout of the `terminal` tool, in seconds. |
| `terminal.env_passthrough` | `[]` | Names of secret environment variables that child processes can see. A secret that a skill needs passes only through this list. |
| `terminal.process_keep_s` | `3600` | The time that the program keeps the record of a background process after the process exits, in seconds. The minimum is 1. The maximum is 2592000. |

## exec_secrets

| Key | Default | Effect |
|---|---|---|
| `exec_secrets.<name>.commands` | `[]` | The command prefixes that get the `.env` value of `<name>`, for example `["twine upload", "uv publish"]`. Each entry is a list of words. A `/` in the first word makes it an absolute program path. Only a `terminal` command that is one simple command, with only fixed wrappers such as `timeout` before a matching prefix, gets the value. A command with `;`, `&&`, `\|`, or a shell wrapper gets no value. The name must not also be in `terminal.env_passthrough`. A change needs a restart. |

The map is empty by default. The value stays in `.env`. Use `exec_secrets` for a secret that
only some commands need, and `terminal.env_passthrough` for a name that each command needs.
See "The child environment" in [SECURITY.md](SECURITY.md).

## code_execution

| Key | Default | Effect |
|---|---|---|
| `code_execution.timeout_s` | `300` | The timeout of one `execute_code` call, in seconds. The time at an approval prompt does not count, up to `approvals.timeout_s` in total. |
| `code_execution.max_tool_calls` | `50` | The maximum number of tool calls from one `execute_code` call. |
| `code_execution.max_stdout_bytes` | `50000` | The maximum stdout of one `execute_code` call that goes back to the model. |
| `code_execution.max_stderr_chars` | `10000` | The maximum stderr text that a failed `execute_code` script returns, in characters. The minimum is 100. |
| `code_execution.callable` | `core` | The tools that an `execute_code` script can call. `core` gives `web_search`, `web_fetch`, `read_file`, `write_file`, `patch`, `terminal`, `session_search`, `skills_list`, and `skill_view`. `all` also gives `view_image` and each MCP tool of the session. With `all`, the script gets the raw MCP results, and plain Python can send data out with no outbound scan. A change needs a restart. |

## files

| Key | Default | Effect |
|---|---|---|
| `files.read_max_lines` | `2000` | The maximum number of lines that one `read_file` call returns. The minimum is 1. |
| `files.read_max_line_chars` | `2000` | `read_file` cuts a longer line to this number of characters. The minimum is 100. |
| `files.patch_context_lines` | `3` | The number of unchanged lines around each change in the diff that the file tools return. The minimum is 1. |

## checkpoints

The file checkpoints of `/rollback`. They need `git` 2.32 or later. See
[Checkpoints](https://github.com/dnwandana/tether-agent/wiki/Checkpoints).

| Key | Default | Effect |
|---|---|---|
| `checkpoints.enabled` | `false` | Take a checkpoint of the project folder before the agent changes a file in it, once in each turn. `/rollback` restores one. The checkpoints need the `git` program, version 2.32 or later. With no usable `git`, the checkpoints stay off and `tether doctor` shows a warning. A change applies after a restart of the gateway. |
| `checkpoints.max_snapshots` | `20` | The number of checkpoints that the store keeps for each project folder. A new checkpoint removes the oldest one over this number. The minimum is 1. |
| `checkpoints.max_total_size_mb` | `500` | The size limit of the checkpoint store in `checkpoints/` of the data dir, in MB. Over the limit, the gateway removes the oldest checkpoints of all projects. The minimum is 1. |
| `checkpoints.max_file_size_mb` | `10` | A file larger than this size, in MB, is not stored in a checkpoint. The minimum is 1. |
| `checkpoints.retention_days` | `7` | The gateway removes all checkpoints of a project folder when the project got no new checkpoint for this number of days. The count starts at the last checkpoint of the project, not at the age of each checkpoint. The minimum is 1. The maximum is 36500. |

## todo

| Key | Default | Effect |
|---|---|---|
| `todo.max_items` | `256` | The maximum number of items in the todo list of a session. When you lower the value, the next write cuts a longer list to the new limit. The minimum is 1. |
| `todo.max_item_chars` | `4000` | The maximum length of one todo item, in characters. The minimum is 100. |

## delegation

| Key | Default | Effect |
|---|---|---|
| `delegation.max_concurrent_children` | `5` | The maximum number of child runs at the same time. |
| `delegation.max_spawn_depth` | `1` | The maximum depth of child runs. With `1`, a child cannot start a child. |
| `delegation.max_iterations` | `50` | The maximum number of tool rounds in one child run. |
| `delegation.child_timeout_s` | `600` | The timeout of one child run, in seconds. |

## approvals

| Key | Default | Effect |
|---|---|---|
| `approvals.mode` | `smart` | The approval mode for dangerous commands: `manual`, `smart`, or `off`. |
| `approvals.chat_mode` | `auto` | The `/mode` of the CLI, the dashboard, and a Telegram private chat of an owner with no stored mode: `guarded` or `auto`. The old value `full` means `auto`. An older binary refuses the value `auto`. To set `auto` in the file, write `full` until you do not need a downgrade, or remove the key. A group or forum topic with no stored mode is always `guarded`. Restart the gateway and each open `tether chat` after a change. |
| `approvals.timeout_s` | `600` | The time that the gate waits for an answer, in seconds. No answer is a denial. It also ends the confirm of a dangerous goal gate. It also limits the total paused time of one `execute_code` script. |
| `approvals.cron_mode` | `deny` | The result for a dangerous command and for each `execute_code` script in a cron run: `deny` or `approve`. Each spelling of inline code is a dangerous command, for example `python3 - <<EOF`. |
| `approvals.smart_timeout_s` | `30` | The time limit of one call of the smart judge, in seconds. The key is also the time limit of one check call of an `auto` chat. A high value can use all the time of a subagent. The minimum is 1. The maximum is 2592000. |
| `approvals.smart_script_max_chars` | `8000` | The smart judge reads a script only when the script has at most this number of characters. A longer script goes to the owner for approval. The check of an `auto` chat uses the same limit for a command and for a script. A longer text gets no model call, and the check blocks it. The minimum is 100. |
| `approvals.human_only` | `[]` | More rules that need the owner to tap Approve each time. Each entry is a rule ID, for example `git_force_push`, or an MCP tool as `mcp:<server>.<tool>`. The list can only raise a rule. The built-in human-only rules always apply. |
| `approvals.smart_members` | `[]` | The Telegram user ids of the group members whose dangerous commands can go to the smart judge. The judge skips each other member request, and the gate asks the owner. |
| `approvals.log_retention_days` | `180` | The gateway deletes an approval log row when it is older than this number of days. It also clears the stored args of the inner calls of `execute_code` scripts. `0` keeps all rows and args. |

## outbound

| Key | Default | Effect |
|---|---|---|
| `outbound.scan` | `true` | Scan each send to a target that is not private: a group answer, a `MEDIA:` file, a cron delivery, and each MCP send. The scan masks secrets, card numbers, IBANs, and phone numbers, and offers the original to the owner. `false` turns the scan off. A cron delivery is still redacted. |
| `outbound.private_chats` | `[]` | Telegram chat ids that count as private, for example an owner-only forum group. The owner's private chats and the CLI are always private. |
| `outbound.guard` | `true` | Run `model_guard` before an unattended send when the run read outside content. The guard can hold a send for the owner. |
| `outbound.guard_provider` | `""` | The provider entry of the guard. `""` uses the primary chain. The name must be an entry in `providers`. |

## goals

| Key | Default | Effect |
|---|---|---|
| `goals.max_turns` | `20` | The turn budget of a new goal. When the goal uses all its turns, it pauses. |
| `goals.judge_provider` | `""` | The provider entry of the goal judge and of `/goal draft`. The chain is the entry, then `primary`, then `agent.fallback`. `""` uses the chain of the session. The name must be an entry in `providers`. |
| `goals.judge_timeout_s` | `30` | The timeout of one judge call or draft call, in seconds. |
| `goals.judge_max_tokens` | `4096` | The output limit of one judge call, in tokens. The minimum is 256. |
| `goals.judge_max_parse_failures` | `3` | The goal pauses after this number of judge replies in a row that the program cannot parse. The minimum is 1. |
| `goals.judge_max_transport_failures` | `5` | The goal pauses after this number of failed judge calls in a row. The minimum is 1. |
| `goals.gate_timeout_s` | `300` | The time limit of one gate run, in seconds. A gate with its own timeout keeps it. The value applies to a gate that you add after the change. A stored gate keeps its value. The minimum is 1. The maximum is 2592000. |
| `goals.gate_max_retries` | `3` | The number of failed gate runs before the goal pauses. The value applies to a gate that you add after the change. A stored gate keeps its value. The minimum is 1. |
| `goals.gate_output_tail_chars` | `3000` | The number of output characters that one gate run keeps. The minimum is 100. |
| `goals.max_barrier_wait_s` | `1800` | The longest time that a pid or a process barrier holds a goal, in seconds. The minimum is 1. The maximum is 2592000. |
| `goals.draft_objective_chars` | `4000` | The maximum length of the objective in a `/goal draft` prompt, in characters. The minimum is 100. |
| `goals.judge_chars.goal` | `2000` | The judge prompt cuts the goal text to this number of characters. The minimum is 1. |
| `goals.judge_chars.response` | `4000` | The judge prompt cuts the last answer of the agent to this number of characters. The minimum is 1. |
| `goals.judge_chars.contract` | `2500` | The judge prompt cuts the completion contract to this number of characters. The minimum is 1. |
| `goals.judge_chars.subgoal` | `2000` | The judge prompt cuts each subgoal to this number of characters. The minimum is 1. |
| `goals.judge_chars.todo` | `2000` | The judge prompt cuts the todo list to this number of characters. The minimum is 1. |
| `goals.judge_chars.process` | `120` | The judge prompt cuts each background process line to this number of characters. The minimum is 1. |

## toolsets

| Key | Default | Effect |
|---|---|---|
| `toolsets.<name>` | `[all]` | The toolsets that the channel `<name>` can use. The channels are `cli`, `telegram`, `dashboard`, and `cron`. `member` is not a channel: it limits the turns of a member. The value `all` gives every toolset. |

The default is `cli: [all]`, `telegram: [all]`, `dashboard: [all]`, `cron: [all]`, and `member: [web, ask, todo]`.
A cron job or a child run can only make its channel set smaller.

A member is a sender that only `telegram.group_allowed_chats` admits. A member turn gets the
toolsets of its channel that `toolsets.member` also names. An empty or null `toolsets.member`
gives no tools. `all` gives the channel set. A member never gets `cronjob` or `delegate_task`,
also when the list names `cron`, `delegation`, or `all`. An unknown name in a toolset list
stops the start, for example `config: toolsets.member: unknown toolset "<name>"`.
`tether doctor` and `/reload-mcp` report it too. See
"Toolsets" in [SECURITY.md](SECURITY.md#toolsets).

## cron

| Key | Default | Effect |
|---|---|---|
| `cron.max_parallel_jobs` | `2` | The maximum number of cron jobs that run at the same time. More due jobs wait for the next tick. |
| `cron.missed_runs` | `skip` | The rule for a run that the program missed while it was stopped: `skip` or `catchup`. |
| `cron.script_timeout_s` | `120` | The time limit of one cron script run, in seconds. It applies to a script job and to the data script of an agent job. At the limit, the program stops the script. A script job sends an alert. In an agent job, the failure goes into the prompt, and the model reports it. The minimum is 1. The maximum is 2592000. |
| `cron.agent_timeout_s` | `0` | The time limit of the agent turn of one cron job, in seconds. `0` means no limit. At the limit, the program stops the turn and sends an alert. A partial answer follows the alert. The script of the job does not count. The maximum is 2592000. |
| `cron.script_output_max_chars` | `50000` | The maximum number of stdout characters that a cron script result keeps. A longer stdout goes to a spill file. The minimum is 1000. |
| `cron.script_stderr_tail_lines` | `20` | The number of last stderr lines in the alert of a failed cron script. The minimum is 1. |
| `cron.tick_s` | `30` | The time between two checks for due cron jobs, in seconds. The minimum is 1. The maximum is 2592000. |
| `cron.grace_min_s` | `120` | The minimum grace window of a late recurring run, in seconds. It must not be more than `cron.grace_max_s`. The minimum is 1. The maximum is 2592000. |
| `cron.grace_max_s` | `7200` | The maximum grace window of a late recurring run, in seconds. The minimum is 1. The maximum is 2592000. |
| `cron.run_history` | `50` | The number of runs that `state.db` keeps for each cron job, in the table `cron_runs`. The scheduler deletes the oldest runs of a job when it records a new run of that job. A lower value applies to each job at its next run. `0` keeps no runs. The maximum is 1000. |
| `cron.fail_streak_limit` | `10` | The number of failed runs in a row after which a cron job pauses itself. The last alert tells why. A good run, a resume, or an edit of the task (prompt, script, skills, model, toolsets, workdir, or schedule) sets the count to 0. When the last alert cannot be sent, the job does not pause, and the next failure tries again. A delivery failure alone does not count as a failed run. A stopped run does not change the count. `0` turns the pause off. The maximum is 10000. |
| `cron.quiet_hours` | `""` | A window in the host time zone, `HH:MM-HH:MM`, for example `22:00-07:00`. In the window, cron sends go out with no sound. Nothing is held. The window can cross midnight. `""` turns it off. |
| `cron.brief_at` | `""` | A time in the host time zone, `HH:MM`. Each day from that time, for 2 hours, the gateway tries to send the status text of `/brief`, when one or more things need the owner. `""` turns it off. |

One run of an agent job can last `cron.script_timeout_s` plus `cron.agent_timeout_s`. For that time,
the run holds one slot of `cron.max_parallel_jobs`.

The gateway applies `cron.missed_runs` when it starts. The rules are:

- `skip`: a recurring job that is late by less than its grace window still runs one time. The
  grace window is half the period of the schedule, with a minimum of `cron.grace_min_s` (2 minutes) and a maximum of
  `cron.grace_max_s` (2 hours). For example, an `every 30m` job has a grace window of 15 minutes, and a daily job has
  a grace window of 2 hours. A job that is later than its grace window does not run. It moves to
  its next scheduled time after the start. A job that waits for a usage limit still runs when it is
  at most 24 hours late.
- `catchup`: each recurring job that is due runs one time, also when it missed more than one run.
- A one-shot job always runs one time when it is late, because it has no next run. This applies
  to the two rules.

## gateway

These keys set the gateway: the message queue, the command lists, the housekeeping, and the local files that an answer can send.

| Key | Default | Effect |
|---|---|---|
| `gateway.max_queued_messages` | `20` | The maximum number of messages that wait in the queue of a busy session. The minimum is 1. |
| `gateway.debounce_s` | `0.35` | While a session is busy, the gateway merges the texts that arrive within this time, in seconds. It must not be more than `gateway.debounce_max_s`. The value must be above 0. The maximum is 2592000. |
| `gateway.debounce_max_s` | `1` | The maximum wait of one merge, in seconds. The value must be above 0. The maximum is 2592000. |
| `gateway.model_page_size` | `8` | The number of models on one page of `/model`. The minimum is 1. |
| `gateway.session_page_size` | `8` | The number of sessions on one page of `/sessions`. The minimum is 1. |
| `gateway.help_max_skills` | `10` | The number of skill commands that `/help` shows with no argument. The minimum is 1. |
| `gateway.housekeeping_interval_s` | `86400` | The time between two housekeeping runs of the gateway, in seconds. A run deletes old sessions and old media files. The minimum is 60. The maximum is 2592000. |
| `gateway.media_delivery_strict` | `false` | When `true`, an answer can send a local file only from an allowed folder, or a file that changed recently. `TETHER_MEDIA_DELIVERY_STRICT` wins when it is set. |
| `gateway.media_allow_dirs` | `[]` | More folders that an answer can send files from. Each entry must be an absolute path, or a path that starts with `~/`. `TETHER_MEDIA_ALLOW_DIRS` wins when it is set. |
| `gateway.media_trust_recent_files` | `true` | When `true`, strict mode also sends a file that changed in the last `gateway.media_trust_recent_s` seconds. `TETHER_MEDIA_TRUST_RECENT_FILES` wins when it is set. |
| `gateway.media_trust_recent_s` | `600` | The recency window of strict mode, in seconds. `0` trusts no recent file. `TETHER_MEDIA_TRUST_RECENT_SECONDS` wins when it is set to a whole number of 0 or more. The maximum is 2592000. |

The four `gateway.media_*` keys control the local files that an answer can send. Each key has an
environment variable. When the variable is set in `.env` or in the process environment, it wins
over the key. `docs/SECURITY.md` ("Files that the bot sends") gives the full rule.

- `gateway.media_delivery_strict`: `TETHER_MEDIA_DELIVERY_STRICT`
- `gateway.media_allow_dirs`: `TETHER_MEDIA_ALLOW_DIRS`. The variable separates the folders
  with `:` or `,`.
- `gateway.media_trust_recent_files`: `TETHER_MEDIA_TRUST_RECENT_FILES`
- `gateway.media_trust_recent_s`: `TETHER_MEDIA_TRUST_RECENT_SECONDS`. The value must be a whole
  number of 0 or more, for example `600`. A value such as `1.5` is not valid.

A variable with a value that is not valid does not win. The log then gives a warning that names
the variable and the key, and the key gives the value.

## telegram

| Key | Default | Effect |
|---|---|---|
| `telegram.enabled` | `false` | When `true`, the gateway runs the Telegram channel. |
| `telegram.bot_token` | `""` | The bot token. When the file does not set it, the program uses `${TELEGRAM_BOT_TOKEN}`. |
| `telegram.allowed_users` | `[]` | User ids that can use the bot. `*` permits all users. |
| `telegram.allow_all_users` | `false` | When `true`, every user can use the bot. Use it only for a test bot. |
| `telegram.group_allowed_users` | `[]` | User ids that can use the bot in groups. This list does not permit direct messages. A user in this list is an owner in a group. |
| `telegram.group_allowed_chats` | `[]` | Group chat ids where each member can talk to the bot. `*` permits all groups. Only an owner can answer an approval and run the owner commands. Add a trusted member to `group_allowed_users`. |
| `telegram.allowed_chats` | `[]` | When set, the bot answers only in these group chats. `[]` sets no chat limit. When set, a cron job that a group out of the list made sends its output to the private chat of the owner, with a note. With `guest_mode: true`, the output still goes to the group. A change applies after a restart. |
| `telegram.free_response_chats` | `[]` | Group chats where the bot answers every message, with no mention. |
| `telegram.require_mention` | `false` | When `true`, the bot answers in a group only to a mention, a reply, or a mention pattern. |
| `telegram.exclusive_bot_mentions` | `true` | When `true`, the bot ignores a group message that mentions only another bot. |
| `telegram.mention_patterns` | `[]` | Regular expressions. A match in the text counts as a mention. The match ignores case. |
| `telegram.guest_mode` | `false` | When `true`, the bot answers a direct mention in a chat that `allowed_chats` does not list. |
| `telegram.allowed_topics` | `[]` | When set, the bot answers only in these forum topics. A message with no topic id counts as topic `1`. |
| `telegram.ignored_threads` | `[]` | The bot ignores the messages in these threads. |
| `telegram.group_sessions_per_user` | `true` | When `true`, each user in a group without topics has a separate session. |
| `telegram.thread_sessions_per_user` | `false` | When `true`, each user in a forum topic has a separate session. |
| `telegram.observe_unmentioned_group_messages` | `false` | When `true`, the bot saves group messages that it does not answer as context. This applies only in chats that `group_allowed_chats` lists. |
| `telegram.unauthorized_dm_behavior` | `""` | The reply to a direct message from an unknown user: `pair` or `ignore`. `""` gives `ignore` when an allowlist is set, else `pair`. |
| `telegram.home_chat` | `""` | The first home chat. The `/sethome` command saves a newer value in `state.db`. |
| `telegram.home_thread` | `""` | The first home topic. The `/sethome` command saves a newer value in `state.db`. |
| `telegram.cron_thread` | `""` | The topic for cron delivery to the home chat. It overrides `home_thread` for cron only. |
| `telegram.streaming.transport` | `auto` | The streaming method: `auto`, `edit`, or `draft`. `auto` and `draft` use drafts in direct messages and edits in groups. |
| `telegram.streaming.edit_interval_s` | `0.8` | The minimum time between two edits of a streamed answer, in seconds. |
| `telegram.streaming.buffer_threshold` | `24` | An edit also occurs when this number of new characters is in the buffer. |
| `telegram.streaming.cursor` | `" ▉"` | The text at the end of each edit while the answer streams. |
| `telegram.streaming.fresh_final_after_s` | `60` | When the preview message is older than this number of seconds, the final answer goes out as a new message. |
| `telegram.tool_progress` | `all` | The tool status lines: `off`, `new` (a line when the tool changes), `all` (one line per tool, with a count), or `verbose` (each call, with its arguments). With `off`, a goal turn still sends its goal line as one silent message. No plan message goes out. Each tool call that runs for 10 seconds or more shows its run time, except `clarify` and `request_secret`. A long `terminal` call also shows its last 2 output lines. A background delegation that runs for 3 minutes or more shows one status message. `off` turns off the run times, the output lines, and that status message. |
| `telegram.cleanup_progress` | `false` | When `true`, the bot deletes the status message after a successful run. The goal message and the plan messages go too, but the "Plan done" message stays. In `off` mode, the goal message stays. It also deletes the status message of a background delegation that ends done with no failed task. |
| `telegram.api_timeout_s` | `60` | The time limit of one Bot API call, in seconds, when the call has no other limit. The minimum is 1. The maximum is 2592000. |
| `telegram.upload_timeout_s` | `300` | The time limit of one upload or download, in seconds, when the call has no other limit. The minimum is 1. The maximum is 2592000. |
| `telegram.album_wait_s` | `0.8` | The wait for the other parts of an album, in seconds. The value must be above 0. The maximum is 2592000. |
| `telegram.rich_media_timeout_s` | `120` | The time limit for the media parts of one incoming message, in seconds. The later messages of the chat wait for them. The minimum is 1. The maximum is 2592000. |
| `telegram.inline_text_max_bytes` | `102400` | A `.md` or `.txt` file up to this size, in bytes, goes inline into the message text. The minimum is 1024. |
| `telegram.sticker_describe_timeout_s` | `30` | The time limit of the vision call that describes a sticker, in seconds. The minimum is 1. The maximum is 2592000. |
| `telegram.voice_convert_timeout_s` | `60` | The time limit of one voice conversion with `ffmpeg`, in seconds. The minimum is 1. The maximum is 2592000. |
| `telegram.menu_max_commands` | `60` | The maximum number of entries in the bot menu. The count includes the 32 built-in commands. The minimum is 22. A value below 32 shows all built-in commands and no skill commands. The maximum is 100. |
| `telegram.status_interval_s` | `1.5` | The minimum time between two edits of the tool status message, in seconds. The value must be above 0. The maximum is 2592000. |
| `telegram.pairing_code_ttl_s` | `3600` | The time until a pairing code of the bot expires, in seconds. `tether pairing` and `tether setup` always use 3600. The minimum is 1. The maximum is 2592000. |

## dashboard

| Key | Default | Effect |
|---|---|---|
| `dashboard.enabled` | `false` | When `true`, the gateway serves the web dashboard. `tether chat` never serves it. |
| `dashboard.listen` | `127.0.0.1:8787` | The listen address. Any address works. Limit the access with the network: a VPN, a firewall, or a proxy. A wildcard address (`0.0.0.0`, `[::]`, or `:8787`) needs `dashboard.public_url` or `dashboard.allowed_hosts`. |
| `dashboard.tls_cert` | `""` | A PEM certificate file. With `dashboard.tls_key`, the dashboard serves HTTPS. The gateway loads the file again when it changes. |
| `dashboard.tls_key` | `""` | The PEM key file of `dashboard.tls_cert`. Set both keys or none. |
| `dashboard.public_url` | `""` | The external origin behind a TLS proxy, for example `https://agent.example.com`. It sets the origin check, the `Secure` cookie, and the host of `tether dashboard link`. |
| `dashboard.trusted_proxies` | `[]` | The IP addresses or CIDR ranges of the proxies whose `X-Forwarded-*` headers count. `*` and `0.0.0.0/0` are not permitted. |
| `dashboard.allowed_hosts` | `[]` | More host names that the Host and Origin checks accept, for example a MagicDNS name. `localhost`, `127.0.0.1`, and `[::1]` on any port are always accepted. |
| `dashboard.session_hours` | `24` | The life of a browser session, in hours. The value must be from 1 to 720. |
| `dashboard.max_upload_mb` | `20` | The upload limit of one message, in MB. The minimum is 1. |

A bad dashboard value does not stop the start. The gateway writes the cause to the log and
to stderr, and runs with no dashboard. `tether doctor` shows the cause.

## mcp

Each entry of `mcp.servers` is one MCP server. Set `command` for a stdio server, or set `url` for
an HTTP server. A key that the entry does not set keeps the default in this table.

The program changes each character of a server name that is not a letter, a digit, `_`, or `-` to
`_`. Two server names must stay different after this change, also when the case is ignored. For
example, `a b` and `a_b`, or `GitHub` and `github`, are not valid together.

| Key | Default | Effect |
|---|---|---|
| `mcp.servers.<name>.command` | `[]` | The program and its arguments for a stdio server, for example `[npx, -y, some-mcp-server]`. |
| `mcp.servers.<name>.env` | `{}` | Environment variables for a stdio server. These variables go to the server, also when they are secrets. |
| `mcp.servers.<name>.url` | `""` | The URL of an HTTP server. |
| `mcp.servers.<name>.transport` | `""` | The HTTP transport. `""` uses streamable HTTP. `sse` uses server-sent events. |
| `mcp.servers.<name>.headers` | `{}` | HTTP headers for an HTTP server, for example an authorization header. |
| `mcp.servers.<name>.timeout_s` | `120` | The timeout of one tool call, in seconds. |
| `mcp.servers.<name>.connect_timeout_s` | `60` | The timeout of the connection, in seconds. |
| `mcp.servers.<name>.max_dial_tries` | `5` | The number of tries to connect to the server. The wait between two tries doubles. The minimum is 1. The maximum is 10. |
| `mcp.servers.<name>.supports_parallel_tool_calls` | `false` | When `true`, calls to this server can run at the same time. |
| `mcp.servers.<name>.always_on` | `false` | When `true`, the server starts at startup and stays connected. When `false`, it starts at the first call. |
| `mcp.servers.<name>.idle_stop_minutes` | `10` | The program stops the server after this number of minutes with no call. |
| `mcp.servers.<name>.enabled` | `true` | When `false`, the program ignores the server. |
| `mcp.servers.<name>.tools.include` | `[]` | The tools of the server that the model sees. A raw MCP tool name or a pattern with `*`. An empty list means all tools. |
| `mcp.servers.<name>.tools.exclude` | `[]` | The tools of the server that the model does not see. An exclude wins over an include. |
| `mcp.servers.<name>.tools.class` | `{}` | Sets the class of a tool: `read`, `write`, or `send`. It replaces the guess from the tool name. It cannot change a human-only tool. The value `read` also allows a tool with a URL parameter, and a tool that is `read` only from the hint of its server, in a draft-only cron job. Send `/reload-mcp` after a change. |

## acp

The `acp` block sets the `acp_delegate` tool. The tool gives a coding task to an external
coding agent, for example Claude Code, over the Agent Client Protocol (ACP). Each entry of
`acp.agents` is one agent. An entry turns on its agent. A key that the entry does not set keeps
the default in this table. An unknown key in an entry is an error.

`claude-code` and `codex` are built-in agents. For these two ids, an empty `command` and an
empty `modes` get the built-in values. Another id must set `command` and `modes`.

| Key | Default | Effect |
|---|---|---|
| `acp.enabled` | `false` | When `true`, the program registers the `acp_delegate` tool. At least one agent must be enabled. |
| `acp.idle_timeout_s` | `300` | The program stops an adapter process after this number of seconds with no task. The minimum is 60. The next call resumes the session of the coding agent. |
| `acp.max_sessions` | `2` | The maximum number of live adapter processes in one Tether Agent process. The gateway and each `tether chat` process have their own limit. The minimum is 1. |
| `acp.turn_timeout_s` | `1800` | The maximum time of one `acp_delegate` call, in seconds. The `timeout_s` argument of the tool can only make it shorter. The minimum is 60. |
| `acp.result_max_chars` | `16000` | The maximum length of the text in an `acp_delegate` result, in characters. The end of the text stays. The minimum is 1000. |
| `acp.workdir_allowlist` | `[]` | The folders where a coding agent can work. Each entry must be an absolute path. A leading `~/` expands to the home folder. With `[]`, the tool refuses each call. |
| `acp.agents.<name>.enabled` | `true` | When `false`, the program ignores the agent. |
| `acp.agents.<name>.command` | `[]` | The adapter program and its arguments, for example `[npx, -y, @agentclientprotocol/claude-agent-acp]`. `[]` uses `[claude-agent-acp]` for `claude-code` and `[codex-acp]` for `codex`. When the program is an absolute path, its folder goes first in the `PATH` of the adapter. |
| `acp.agents.<name>.env` | `{}` | More environment variables for the adapter. A value replaces the inherited value. A secret name is an error: a name that ends in `_KEY`, `_TOKEN`, or `_SECRET`, or that contains `PASSWORD`. |
| `acp.agents.<name>.permission_preset` | `auto` | The permission preset: `all`, `risky`, `auto`, or `folder`, from strict to loose. The model can choose this preset or a stricter one. |
| `acp.agents.<name>.model` | `""` | The model of the coding agent. `""` uses the default of the adapter. |
| `acp.agents.<name>.version_pin` | `""` | The expected version of the adapter. `tether doctor` warns when the version is different. It does not stop a start. |
| `acp.agents.<name>.modes` | `{}` | The mode id of the agent for each preset. `{}` uses the built-in modes of `claude-code` and `codex`. |

The built-in modes:

| Preset | `claude-code` mode | `codex` mode |
|---|---|---|
| all | `default` | `read-only` |
| risky | `acceptEdits` | `workspace-write` |
| auto | `auto` | `agent` |
| folder | `bypassPermissions` | `agent-full-access` |

## media

Each media tool has a backend. `command` runs a command template on the host. `endpoint` sends
the request to an OpenAI-format endpoint. `""` hides the tool.

The command templates can use the placeholders `{text}`, `{in}`, `{out}`, `{out_base}`,
`{prompt}`, and `{size}`. The program never runs a template through a shell.
When a template word starts with `{text}`, `{prompt}`, or `{size}` and the value starts with
`-`, the program puts one space before the value. Thus the program does not read the value as
an option. A word such as `--text={text}` does not change, because its value is the value of
an option.

| Key | Default | Effect |
|---|---|---|
| `media.tts.backend` | `command` | The backend of `text_to_speech`: `command`, `endpoint`, or `""`. |
| `media.tts.command` | `edge-tts --voice en-US-AriaNeural --text {text} --write-media {out}` | The command template of `text_to_speech`. |
| `media.tts.provider` | `""` | The provider entry for the `endpoint` backend of `text_to_speech`. `""` uses `primary`. |
| `media.tts.timeout_s` | `0` | The time limit of one `text_to_speech` call, in seconds. `0` uses the default of the backend: 120 for `command` and 60 for `endpoint`. The maximum is 2592000. |
| `media.stt.backend` | `command` | The backend of `transcribe_audio`: `command`, `endpoint`, or `""`. |
| `media.stt.command` | `whisper-cli -m ~/models/ggml-base.bin -f {in} -otxt -of {out_base}` | The command template of `transcribe_audio`. |
| `media.stt.provider` | `""` | The provider entry for the `endpoint` backend of `transcribe_audio`. `""` uses `primary`. |
| `media.stt.timeout_s` | `0` | The time limit of one `transcribe_audio` call, in seconds. It also applies to a Telegram voice note. `0` uses 120 for both backends. The maximum is 2592000. |
| `media.image.backend` | `""` | The backend of `generate_image`. `""` hides the tool. |
| `media.image.command` | `""` | The command template of `generate_image`. |
| `media.image.provider` | `""` | The provider entry for the `endpoint` backend of `generate_image`. `""` uses `primary`. |
| `media.image.timeout_s` | `0` | The time limit of one `generate_image` call, in seconds. `0` uses 120 for both backends. The maximum is 2592000. |
| `media.vision_max_bytes` | `10485760` | The maximum size of one image for `view_image`, for an inline image, and for a sticker, in bytes. The minimum is 1024. |
| `media.image_download_timeout_s` | `60` | The time limit of one image download, in seconds. It applies to `view_image` and to the image download of `generate_image`. The minimum is 1. The maximum is 2592000. |
| `media.image_size` | `1024x1024` | The `{size}` value of the `command` backend of `generate_image` when the call gives no size. The form is `<W>x<H>`. The `command` backend refuses a size that is not `<W>x<H>`, with 1 to 5 digits on each side. The `endpoint` backend does not use this key: it sends the size of the call, and no size when the call gives none. |
| `media.cache_retention_days` | `7` | The gateway deletes a file in `cache/media/` and `cache/screenshots/` when its last change is older than this number of days. The check runs at start and each 24 hours (`gateway.housekeeping_interval_s`). `0` keeps all files. A negative value is a config error. `tether chat` alone deletes no files. |

## pricing

| Key | Default | Effect |
|---|---|---|
| `pricing.sources` | `[openrouter, litellm]` | The price data sources. `[]` stops all price downloads. |
| `pricing.refresh_hours` | `24` | The program downloads the price data again after this number of hours. |
| `pricing.overrides.<name>.input` | `0` | A manual input price for the model `<name>`, in USD for 1M tokens. |
| `pricing.overrides.<name>.output` | `0` | A manual output price for the model `<name>`, in USD for 1M tokens. |
| `pricing.overrides.<name>.cache_read` | `0` | A manual cache read price for the model `<name>`, in USD for 1M tokens. |
| `pricing.overrides.<name>.cache_write` | `0` | A manual cache write price for the model `<name>`, in USD for 1M tokens. It is the price of a 5-minute cache write. A 1-hour cache write costs 2 times the input price. `0` uses the input price. An override replaces all source prices of the model, so set `input` and `output` too. |

An override applies to a provider when `<name>` is its `price_key` or its `model`.

## update

| Key | Default | Effect |
|---|---|---|
| `update.download_timeout_s` | `900` | The time limit of the download of `tether update`, in seconds. The minimum is 1. The maximum is 2592000. |
| `update.api_timeout_s` | `30` | The time limit of one GitHub API call of `tether update`, in seconds. The minimum is 1. The maximum is 2592000. |

## doctor

| Key | Default | Effect |
|---|---|---|
| `doctor.check_timeout_s` | `10` | The time limit of each `tether doctor` check that waits for the network or for a process, in seconds. The minimum is 1. The maximum is 2592000. |
| `doctor.acp_check_timeout_s` | `30` | The time limit of the `tether doctor` check of one coding agent, in seconds. The minimum is 1. The maximum is 2592000. |
| `doctor.min_free_bytes` | `2000000000` | `tether doctor` warns when the free disk space is below this number of bytes. The gateway also sends the low disk notice to the private chat of the owner below this number. The minimum is 1. |

## log

| Key | Default | Effect |
|---|---|---|
| `log.level` | `info` | The log level: `debug`, `info`, `warn`, or `error`. The `--log-level` flag overrides it. |
| `log.max_size_mb` | `10` | The log file rotates at this size, in MB. |
| `log.max_files` | `3` | The number of log files that the program keeps. |
