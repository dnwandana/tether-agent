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

// ToolSpec holds the facts about one built-in tool that other code reads by tool name.
type ToolSpec struct {
	// ReadOnly is the rule of read-only mode.
	ReadOnly ReadOnlyRule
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
}

// Specs returns a copy of the rows of the built-in tools.
func Specs() map[string]ToolSpec { return maps.Clone(builtinSpecs) }

// builtinSpecs has one row for each built-in tool. A new tool needs a row here.
var builtinSpecs = map[string]ToolSpec{
	"acp_delegate": {
		ReadOnly: ReadOnlyDeny,
		Needs:    "acp.enabled, an agent, and acp.workdir_allowlist.",
		Emoji:    "🤖", // Tether Agent only
		Preview:  "task",
	},
	"browser_click": {
		ReadOnly: ReadOnlyDeny,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "👆",
		Preview:  "selector",
	},
	"browser_cookies": {
		ReadOnly: ReadOnlyPerCall,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Preview:  "action",
	},
	"browser_fill": {
		ReadOnly: ReadOnlyDeny,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "⌨️", // browser_type
		Preview:  "selector",
	},
	"browser_navigate": {
		ReadOnly: ReadOnlyAllow,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "🌐",
		Preview:  "url",
	},
	"browser_read": {
		ReadOnly: ReadOnlyAllow,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "📸", // browser_snapshot
	},
	"browser_run_js": {
		ReadOnly: ReadOnlyDeny,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "🖥️", // browser_console
		Preview:  "code",
	},
	"browser_take_screenshot": {
		ReadOnly: ReadOnlyAllow,
		Needs:    "Chrome or Chromium (browser.chrome_path, CHROME_PATH, or PATH). Without it, the tool returns an error.",
		Outside:  true,
		Emoji:    "👁️", // browser_vision
	},
	"clarify": {
		ReadOnly: ReadOnlyAllow,
		Emoji:    "❓",
		Preview:  "question",
	},
	"cronjob": {
		ReadOnly: ReadOnlyPerCall,
		Emoji:    "⏰",
		Preview:  "action",
	},
	"delegate_task": {
		ReadOnly: ReadOnlyAllow,
		Needs:    "the gateway role for background: true. The chat role runs the tasks in the foreground.",
		Emoji:    "🔀",
		Preview:  "goal",
	},
	"execute_code": {
		ReadOnly: ReadOnlyDeny,
		Needs:    "python3 on PATH. Without it, the tool is not registered.",
		Emoji:    "🐍",
		Preview:  "code",
	},
	"generate_image": {
		ReadOnly: ReadOnlyAllow,
		Needs:    "media.image. It has no default backend, so the tool is not registered until you set one.",
		Emoji:    "🎨",
		Preview:  "prompt",
	},
	"memory": {
		ReadOnly: ReadOnlyPerCall,
		Emoji:    "🧠",
		Preview:  "action",
	},
	"patch": {
		ReadOnly: ReadOnlyDeny,
		Callable: CallableTierCore,
		Emoji:    "🔧",
		Preview:  "path",
	},
	"read_file": {
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Emoji:    "📖",
		Preview:  "path",
	},
	"request_secret": {
		ReadOnly: ReadOnlyDeny,
		Needs:    "a chat turn of the owner (CLI, or Telegram with interactive buttons).",
	},
	"session_search": {
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Emoji:    "🔍",
		Preview:  "query",
	},
	"skill_manage": {
		ReadOnly: ReadOnlyDeny,
		Emoji:    "📝",
		Preview:  "name",
	},
	"skill_view": {
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Emoji:    "📚",
		Preview:  "name",
	},
	"skills_list": {
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Emoji:    "📚",
	},
	"terminal": {
		ReadOnly: ReadOnlyDeny,
		Callable: CallableTierCore,
		Emoji:    "💻",
		Preview:  "command",
	},
	"text_to_speech": {
		ReadOnly: ReadOnlyAllow,
		Needs:    "media.tts. The default command needs edge-tts. With an empty backend, the tool is not registered.",
		Emoji:    "🔊",
		Preview:  "text",
	},
	"todo_list": {
		ReadOnly: ReadOnlyAllow,
		Emoji:    "📋", // todo
	},
	"transcribe_audio": {
		ReadOnly: ReadOnlyAllow,
		Needs:    "media.stt. The default command needs whisper-cli. With an empty backend, the tool is not registered.",
		Preview:  "path",
	},
	"view_image": {
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierAll,
		Needs:    "a vision provider: agent.vision_provider, or vision: true on the primary provider. Without it, the tool is not registered.",
		Emoji:    "👁️", // vision_analyze
		Preview:  "path",
	},
	"web_fetch": {
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Outside:  true,
		Emoji:    "📄", // web_extract
		Preview:  "urls",
	},
	"web_search": {
		ReadOnly: ReadOnlyAllow,
		Callable: CallableTierCore,
		Outside:  true,
		Emoji:    "🔍",
		Preview:  "query",
	},
	"write_file": {
		ReadOnly: ReadOnlyDeny,
		Callable: CallableTierCore,
		Emoji:    "✍️",
		Preview:  "path",
	},
}
