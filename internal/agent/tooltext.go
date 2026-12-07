package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// bgLogTool is the tool name that handleTool gives to a read_file call of a background log.
const bgLogTool = "read_file:bg-log"

// handleTool returns bgLogTool for a read_file call of <SpillDir>/bg-<pid>.log, else the name
// of the call.
func (a *Agent) handleTool(c provider.ToolCall, env *tools.Env) string {
	if c.Name != "read_file" || a.SpillDir == "" {
		return c.Name
	}
	var args struct {
		Path string `json:"path"`
	}
	if json.Unmarshal([]byte(c.Args), &args) != nil || args.Path == "" {
		return c.Name
	}
	p := args.Path
	switch {
	case p == "~" || strings.HasPrefix(p, "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			return c.Name
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	case !filepath.IsAbs(p):
		if env == nil || env.WorkDir == "" {
			return c.Name
		}
		p = filepath.Join(env.WorkDir, p)
	}
	p = filepath.Clean(p)
	if filepath.Dir(p) != filepath.Clean(a.SpillDir) {
		return c.Name
	}
	if bgLogName.MatchString(filepath.Base(p)) {
		return bgLogTool
	}
	return c.Name
}

// bgLogName matches the file name of a background log.
var bgLogName = regexp.MustCompile(`^bg-[0-9]+\.log$`)

// toolText returns the stored text of one tool result. A terminal result and a background
// log read get the handles of root first. Then the text is redacted and truncated. The text of an
// outside result goes into the untrusted block last, so the spill note is inside the block and the
// close tag is never cut. The note of Tether Agent follows the block.
func (a *Agent) toolText(tool, root string, r tools.Result) string {
	s := r.Text
	if a.Handles != nil && (tool == "terminal" || tool == bgLogTool) {
		s = a.Handles.Swap(root, s, a.Redactor)
	}
	s = a.Redactor.Redact(s)
	max := a.config().Context.ToolOutputMaxChars
	var out string
	var err error
	if r.Outside {
		out, err = ctxmgr.TruncateNamed(s, max, a.SpillDir, tool)
	} else {
		out, err = ctxmgr.Truncate(s, max, a.SpillDir)
	}
	if err != nil {
		a.logger().Warn("agent: cannot write the spill file; the tool output is cut without a copy",
			"dir", a.SpillDir, "err", err.Error())
		out = cutNoSpill(ctxmgr.SanitizeUTF8(s), max)
	}
	if r.Outside {
		out = security.WrapUntrusted(tool, out)
	}
	if r.Note != "" {
		out += "\n\n" + r.Note
	}
	return out
}

// cutNoSpill keeps the head (60%) and the tail (30%) of s when no spill file can be written.
func cutNoSpill(s string, max int) string {
	r := []rune(s)
	head, tail := max*6/10, max*3/10
	return string(r[:head]) + fmt.Sprintf("\n[… %d chars omitted. The full output could not be saved.]\n", len(r)-head-tail) +
		string(r[len(r)-tail:])
}
