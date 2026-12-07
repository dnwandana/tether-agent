package tools

// defaultEmoji is the emoji of a tool whose spec row has no Emoji value.
const defaultEmoji = "🔧"

// Emoji returns the emoji of the tool name, from the Emoji field of its row in builtinSpecs. The
// values come from the Hermes tool registry (agent/display.py get_tool_emoji). Where Tether Agent
// has a different name for the same tool, the Hermes tool is in this list:
//   - web_fetch is web_extract
//   - view_image is vision_analyze
//   - browser_fill is browser_type
//   - browser_read is browser_snapshot
//   - browser_take_screenshot is browser_vision
//   - browser_run_js is browser_console
//   - todo_list is todo
//
// acp_delegate is only in Tether Agent. Other tools use defaultEmoji. Telegram and the CLI use
// this function. The dashboard draws its own icons from web/src/lib/glyphs.json.
func Emoji(name string) string {
	if e := builtinSpecs[name].Emoji; e != "" {
		return e
	}
	return defaultEmoji
}
