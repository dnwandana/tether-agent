package tools

import (
	"maps"
)

// ReadOnlyRule tells how read-only mode treats a tool.
type ReadOnlyRule int

const (
	// ReadOnlyUnset is the zero value. Read-only mode refuses a tool with this rule.
	ReadOnlyUnset ReadOnlyRule = iota
	// ReadOnlyAllow marks a whole tool that runs in read-only mode.
	ReadOnlyAllow
	// ReadOnlyDeny marks a whole tool that read-only mode hides.
	ReadOnlyDeny
	// ReadOnlyPerCall marks a tool with read and write actions. It decides through ReadOnlyCaller.
	ReadOnlyPerCall
)

// DraftRule tells how a draft-only cron run treats a tool.
type DraftRule int

const (
	// DraftUnset is the zero value. A draft-only run hides and refuses a tool with this rule.
	DraftUnset DraftRule = iota
	// DraftAllow marks a tool that runs in a draft-only run.
	DraftAllow
	// DraftDeny marks a tool that a draft-only run hides and refuses.
	DraftDeny
)

// CallableTier tells which code_execution.callable mode lets a script call a tool.
type CallableTier int

const (
	// CallableTierNone: a script cannot call the tool.
	CallableTierNone CallableTier = iota
	// CallableTierCore: a script can call the tool in the core and all modes.
	CallableTierCore
	// CallableTierAll: a script can call the tool only in the all mode.
	CallableTierAll
)

// TimerRule tells whether a running foreground call of a tool shows its elapsed time.
type TimerRule int

const (
	// TimerShow is the zero value. Dispatch shows the elapsed time of the call. MCP tools use it.
	TimerShow TimerRule = iota
	// TimerOwn marks a tool that starts its own time entry with its output (terminal).
	TimerOwn
	// TimerNone marks a tool that waits for the user, so it shows no time.
	TimerNone
)

// ToolSpec holds the facts about one built-in tool that other code reads by tool name.
type ToolSpec struct {
	// ReadOnly is the rule of read-only mode.
	ReadOnly ReadOnlyRule
	// Draft is the rule of a draft-only cron run.
	Draft DraftRule
	// Callable is the tier of the tool for scripts of execute_code.
	Callable CallableTier
	// Needs is what the tool needs on the host or in the config, or "".
	Needs string
	// Outside is true when the result of the tool comes from outside content.
	Outside bool
	// Emoji is the emoji of the status line, or "".
	Emoji string
	// Preview is the argument that ArgPreview shows, or "".
	Preview string
	// Timer is the rule of the elapsed time of a running call.
	Timer TimerRule
}

// Specs returns a copy of the rows of the built-in tools.
func Specs() map[string]ToolSpec { return maps.Clone(builtinSpecs) }

// TimerOf returns the time rule of the tool name. A tool with no row, for example an MCP tool, gets TimerShow.
func TimerOf(name string) TimerRule { return builtinSpecs[name].Timer }

// builtinSpecs has one row for each built-in tool. A new tool needs a row here, with a read-only rule and a draft-only rule. Add a Timer rule when the tool waits for the user or shows its own time.
var builtinSpecs = map[string]ToolSpec{
	"acp_delegate": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyDeny,
		Needs:    "acp.enabled, an agent, and acp.workdir_allowlist.",
		Emoji:    "🤖", // Tether Agent only
		Preview:  "task",
	},
	"browser_click": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyDeny,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "👆",
		Preview:  "selector",
	},
	"browser_cookies": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyPerCall,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Preview:  "action",
	},
	"browser_fill": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyDeny,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "⌨️", // browser_type
		Preview:  "selector",
	},
	"browser_navigate": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyAllow,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "🌐",
		Preview:  "url",
	},
	"browser_read": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyAllow,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "📸", // browser_snapshot
	},
	"browser_run_js": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyDeny,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "🖥️", // browser_console
		Preview:  "code",
	},
	"browser_take_screenshot": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyAllow,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "👁️", // browser_vision
	},
	"clarify": {
		Timer:    TimerNone,
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyAllow,
		Emoji:    "❓",
		Preview:  "question",
	},
	"cronjob": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyPerCall,
		Emoji:    "⏰",
		Preview:  "action",
	},
	"delegate_task": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyAllow,
		Needs:    "the gateway role for background: true. The chat role runs the tasks in the foreground.",
		Emoji:    "🔀",
		Preview:  "goal",
	},
	"execute_code": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyDeny,
		Needs:    "python3 on PATH. Without it, the tool is not registered.",
		Emoji:    "🐍",
		Preview:  "code",
	},
	"generate_image": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Needs:    "media.image. It has no default backend, so the tool is not registered until you set one.",
		Emoji:    "🎨",
		Preview:  "prompt",
	},
	"memory": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyPerCall,
		Emoji:    "🧠",
		Preview:  "action",
	},
	"patch": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyDeny,
		Callable: CallableTierCore,
		Emoji:    "🔧",
		Preview:  "path",
	},
	"read_file": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Emoji:    "📖",
		Preview:  "path",
	},
	"request_secret": {
		Timer:    TimerNone,
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyDeny,
		Needs:    "a chat turn of the owner (CLI, or Telegram with interactive buttons).",
	},
	"session_search": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Emoji:    "🔍",
		Preview:  "query",
	},
	"skill_manage": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyDeny,
		Emoji:    "📝",
		Preview:  "name",
	},
	"skill_view": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Emoji:    "📚",
		Preview:  "name",
	},
	"skills_list": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Emoji:    "📚",
	},
	"terminal": {
		Timer:    TimerOwn,
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyDeny,
		Callable: CallableTierCore,
		Emoji:    "💻",
		Preview:  "command",
	},
	"text_to_speech": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Needs:    "media.tts. The default command needs edge-tts. With an empty backend, the tool is not registered.",
		Emoji:    "🔊",
		Preview:  "text",
	},
	"todo_list": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Emoji:    "📋", // todo
	},
	"transcribe_audio": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Needs:    "media.stt. The default command needs whisper-cli. With an empty backend, the tool is not registered.",
		Preview:  "path",
	},
	"view_image": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierAll,
		Needs:    "a vision provider: agent.vision_provider, or vision: true on the primary provider. Without it, the tool is not registered.",
		Emoji:    "👁️", // vision_analyze
		Preview:  "path",
	},
	"web_fetch": {
		Draft:    DraftDeny,
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Outside:  true,
		Emoji:    "📄", // web_extract
		Preview:  "urls",
	},
	"web_search": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Outside:  true,
		Emoji:    "🔍",
		Preview:  "query",
	},
	"write_file": {
		Draft:    DraftAllow,
		ReadOnly: ReadOnlyDeny,
		Callable: CallableTierCore,
		Emoji:    "✍️",
		Preview:  "path",
	},
}
