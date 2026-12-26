package gateway

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/checkpoint"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// CheckpointSource gives /rollback the checkpoints. The app sets it to the checkpoint manager.
type CheckpointSource interface {
	List(sessionIDs []string, n int) ([]checkpoint.Checkpoint, error)
	Preview(ctx context.Context, hash string) (checkpoint.Preview, error)
	Restore(ctx context.Context, hash string, all bool) (checkpoint.RestoreResult, error)
}

// rollbackListMax is the number of checkpoints in the /rollback list.
const rollbackListMax = 10

// rollbackNamesMax is the number of file names in the preview and in the restore reply.
const rollbackNamesMax = 10

// rollbackProcsMax is the number of background commands in the preview.
const rollbackProcsMax = 5

// rollbackNoteNamesMax is the number of file names in the restore note.
const rollbackNoteNamesMax = 20

// rollbackRowButtons is the number of number buttons in a row of the list.
const rollbackRowButtons = 5

// checkpointBeforeRollback is the Kind of the point that a restore takes first. A restore of
// it undoes that restore.
const checkpointBeforeRollback = "before-rollback"

const (
	rollbackNoSuch  = "No such checkpoint. Send /rollback for the list."
	rollbackOldList = "This list is old. Send /rollback again."
)

var (
	rollbackHashRE  = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	rollbackStampRE = regexp.MustCompile(`^[0-9a-f]{4}$`)
	rollbackPosRE   = regexp.MustCompile(`^[0-9]{1,2}$`)
)

// rollbackArgs is the parsed argument text of /rollback.
type rollbackArgs struct {
	list   bool   // no argument
	cancel bool   // "cancel"
	pos    int    // a row number of the list, or 0
	hash   string // a hash prefix of 7 to 40 hex characters, or ""
	verb   string // "", "go", or "all"
	stamp  string // the 4-hex stamp of a button action, or ""
	bad    bool   // any other text
}

// parseRollbackArgs reads "", "cancel", "<n>", "<hash> [<stamp>]", and
// "<hash> go|all [<stamp>]".
func parseRollbackArgs(args string) rollbackArgs {
	f := strings.Fields(args)
	switch {
	case len(f) == 0:
		return rollbackArgs{list: true}
	case len(f) == 1 && f[0] == "cancel":
		return rollbackArgs{cancel: true}
	case len(f) == 1 && rollbackPosRE.MatchString(f[0]):
		n, _ := strconv.Atoi(f[0])
		return rollbackArgs{pos: n}
	case !rollbackHashRE.MatchString(f[0]) || len(f) > 3:
		return rollbackArgs{bad: true}
	}
	a := rollbackArgs{hash: f[0]}
	rest := f[1:]
	if len(rest) > 0 && (rest[0] == "go" || rest[0] == "all") {
		a.verb = rest[0]
		rest = rest[1:]
	}
	switch {
	case len(rest) == 0:
	case len(rest) == 1 && rollbackStampRE.MatchString(rest[0]):
		a.stamp = rest[0]
	default:
		return rollbackArgs{bad: true}
	}
	return a
}

// rollbackBusyOK lets the list and the preview run during a task, but not a restore.
func rollbackBusyOK(_ *CommandCtx, args string) bool {
	return parseRollbackArgs(args).verb == ""
}

// rollbackStamp returns the stamp of a list: 4 hex characters of the FNV-32a hash of the
// hashes.
func rollbackStamp(list []checkpoint.Checkpoint) string {
	hashes := make([]string, len(list))
	for i, cp := range list {
		hashes[i] = cp.Hash
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.Join(hashes, "\n")))
	return fmt.Sprintf("%08x", h.Sum32())[:4]
}

// chatSessionIDs returns the sessions of the key of c, the runs of the cron jobs that this chat
// made (key "cron:<job id>"), and the subagent sessions of all these sessions. The origin of
// a cron job holds the key of the chat that made the job.
func (c *CommandCtx) chatSessionIDs(ctx context.Context) ([]string, error) {
	if c.Deps == nil || c.Deps.Agent == nil || c.Deps.Agent.DB == nil {
		return nil, errors.New("gateway: /rollback needs state.db")
	}
	// The CASE stops json_extract on an origin that is not valid JSON, because that is an error.
	rows, err := c.Deps.Agent.DB.QueryContext(ctx,
		`WITH own(id) AS (
			SELECT id FROM sessions WHERE session_key = ?
			UNION SELECT s.id FROM sessions s JOIN cron_jobs j ON s.session_key = 'cron:' || j.id
			WHERE CASE WHEN json_valid(j.origin) THEN json_extract(j.origin, '$.session_key') END = ?
		)
		SELECT id FROM own
		UNION SELECT c.id FROM sessions c JOIN own ON own.id = c.parent_id WHERE c.kind = ?`,
		c.Key, c.Key, sessions.KindSubagent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// rollbackClean removes the control characters of s, so a note holds no newline outside the
// untrusted block.
func rollbackClean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// rollbackCleanLabel cleans a project name or a turn label for a note. The restore note puts
// these texts between quotes in an untrusted block, and the undo note puts the project
// between quotes outside a block. The text must not close the quote or end the note early,
// because OwnerWords ends the note at the first "]\n\n". It does the work of rollbackClean,
// replaces each `"` with `'`, and removes "[" and "]". A file name keeps its brackets, so the
// file list uses rollbackClean.
func rollbackCleanLabel(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '"':
			return '\''
		case r == '[' || r == ']' || unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}

// rollbackFiles returns "1 file" or "<n> files".
func rollbackFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// rollbackNoteFiles returns the quoted file names of a note: at most rollbackNoteNamesMax
// names, then "and <n> more".
func rollbackNoteFiles(files []string) string {
	var names []string
	for i, f := range files {
		if i == rollbackNoteNamesMax {
			break
		}
		names = append(names, `"`+rollbackClean(f)+`"`)
	}
	list := strings.Join(names, ", ")
	if len(files) > rollbackNoteNamesMax {
		list += fmt.Sprintf(", and %d more", len(files)-rollbackNoteNamesMax)
	}
	return list
}

// rollbackNote returns the note of a restore for the next turn of the session. The model can
// select the project and the label, so both go into one untrusted block.
func rollbackNote(project, label string, files []string) string {
	list := rollbackNoteFiles(files)
	return agent.RollbackNotePrefix + "the owner restored " + rollbackFiles(len(files)) +
		" to the state before a turn. The project and the turn: " +
		security.WrapUntrustedAlways("checkpoint", `project "`+rollbackCleanLabel(project)+
			`", turn "`+rollbackCleanLabel(label)+`"`) +
		". The changes of that turn are gone from these files: " +
		security.WrapUntrusted("restored file names", list) + "]"
}

// rollbackUndoNote returns the note of the undo of a restore: a restore of a "before rollback"
// point. The next turn already read the note of the undone restore, so this note says that
// the restore is gone.
func rollbackUndoNote(project string, files []string) string {
	return agent.RollbackNotePrefix + `the owner undid a restore in "` + rollbackCleanLabel(project) +
		`". The restore is gone, and these files are back to the state before the restore: ` +
		security.WrapUntrusted("restored file names", rollbackNoteFiles(files)) + "]"
}

// rollbackTime returns the day and the local time of a checkpoint.
func rollbackTime(at, now time.Time) string {
	return formatDay(at, now) + " " + at.In(time.Local).Format("15:04")
}

// rollbackNames returns one "- <name>" line for each of the first names, then an "and <n> more"
// line.
func rollbackNames(names []string) string {
	var b strings.Builder
	for i, n := range names {
		if i == rollbackNamesMax {
			fmt.Fprintf(&b, "- and %d more\n", len(names)-rollbackNamesMax)
			break
		}
		b.WriteString("- ")
		b.WriteString(EscapeMarkdown(n))
		b.WriteString("\n")
	}
	return b.String()
}

// rollbackRunning returns the background commands that still run.
func rollbackRunning(c *CommandCtx) []tools.ProcInfo {
	if c.Deps.BackgroundProcs == nil {
		return nil
	}
	return slices.DeleteFunc(c.Deps.BackgroundProcs(), func(p tools.ProcInfo) bool { return p.Exited })
}

// rollbackCommandText returns the text of a command as one safe line for a code span. The
// redactor reads the full text before the cut, because a cut can split a secret.
func rollbackCommandText(redact func(string) string, cmd string) string {
	if redact != nil {
		cmd = redact(cmd)
	}
	cmd = security.CleanPreview(nil, cmd, true, 80)
	// A backtick would close the code span.
	return security.ShowHidden(strings.ReplaceAll(cmd, "`", "'"))
}

// rollbackStillRun returns "1 background command still runs" or the plural form.
func rollbackStillRun(n int) string {
	verb := " still run"
	if n == 1 {
		verb = " still runs"
	}
	return plural(n, "background command") + verb
}

// rollbackProcsBlock returns the warning of the preview for the running commands, or "". A
// chat that is not private to the owner gets no command text, because its members read it.
func rollbackProcsBlock(c *CommandCtx, procs []tools.ProcInfo) string {
	if len(procs) == 0 {
		return ""
	}
	lines := []string{"⚠️ " + rollbackStillRun(len(procs)) + " and can write during the restore:"}
	group := groupChat(c)
	for i, p := range procs {
		if i == rollbackProcsMax {
			lines = append(lines, fmt.Sprintf("• and %d more", len(procs)-rollbackProcsMax))
			break
		}
		if group {
			lines = append(lines, fmt.Sprintf("• pid %d", p.PID))
			continue
		}
		lines = append(lines, fmt.Sprintf("• `%s` (pid %d)", rollbackCommandText(c.Deps.Redact, p.Command), p.PID))
	}
	return strings.Join(lines, "\n")
}

func cmdRollback(ctx context.Context, c *CommandCtx, args string) error {
	if c.Deps.Checkpoints == nil {
		c.send(Reply{Text: "Checkpoints are off. Set `checkpoints.enabled: true` in config.yaml and restart the gateway."})
		return nil
	}
	a := parseRollbackArgs(args)
	edit := a.stamp != "" || a.cancel
	say := func(text string) { c.send(Reply{Text: text, Edit: edit}) }
	if a.cancel {
		say("↩️ Rollback cancelled. No file changed.")
		return nil
	}
	ids, err := c.chatSessionIDs(ctx)
	if err != nil {
		return err
	}
	list, err := c.Deps.Checkpoints.List(ids, rollbackListMax)
	if err != nil {
		return err
	}
	stamp := rollbackStamp(list)
	now := nowFunc()
	if a.list {
		return rollbackList(c, list, stamp, now)
	}
	if a.bad {
		say(rollbackNoSuch)
		return nil
	}
	hash := a.hash
	if a.pos > 0 {
		if a.pos > len(list) {
			say(rollbackNoSuch)
			return nil
		}
		hash = list[a.pos-1].Hash
	}
	p, err := c.Deps.Checkpoints.Preview(ctx, hash)
	// Preview gives the session also with the error of a project folder that is gone, so the
	// reply does not show the folder of a checkpoint of another chat.
	if errors.Is(err, checkpoint.ErrNoCheckpoint) || ((err == nil || p.SessionID != "") && !slices.Contains(ids, p.SessionID)) {
		say(rollbackNoSuch)
		return nil
	}
	if err != nil {
		// For example a project folder that was deleted or moved. The cause stays, so the
		// reply names it and does not ask for a new try.
		say("⚠️ **Restore failed**\n" + EscapeMarkdown(strings.TrimSuffix(err.Error(), ".")) + ".")
		return nil
	}
	if a.stamp != "" && a.stamp != stamp {
		say(rollbackOldList)
		return nil
	}
	// The undo button has no stamp, so a tap on it is not an old list after a new checkpoint.
	// Its reply replaces the restore message and its undo button.
	undoing := p.Kind == checkpointBeforeRollback
	if undoing && a.verb != "" {
		edit = true
	}
	short := p.Hash[:min(7, len(p.Hash))]
	if a.verb == "" {
		rollbackPreview(c, p, short, stamp, now, edit)
		return nil
	}
	if c.Deps.TasksRunning != nil && c.Deps.TasksRunning() {
		say("A task runs now. Wait for the end, or send /stop in the chat that runs it.")
		return nil
	}
	res, err := c.Deps.Checkpoints.Restore(ctx, p.Hash, a.verb == "all")
	switch {
	case errors.Is(err, checkpoint.ErrRestoreBusy):
		say("A restore runs now. Wait for the end, then try again.")
		return nil
	case err != nil:
		say("⚠️ **Restore failed**\n" + EscapeMarkdown(strings.TrimSuffix(err.Error(), ".")) + ".")
		return nil
	}
	if len(res.Restored) > 0 {
		c.addRollbackNote(ctx, p, res, undoing)
	}
	project := filepath.Base(res.Project)
	text := "↩️ **Restored " + rollbackFiles(len(res.Restored)) + "** in " + EscapeMarkdown(project) + "."
	if len(res.Refused) > 0 {
		var names []string
		for i, n := range res.Refused {
			if i == rollbackNamesMax {
				names = append(names, fmt.Sprintf("and %d more", len(res.Refused)-rollbackNamesMax))
				break
			}
			names = append(names, EscapeMarkdown(n))
		}
		text += "\nNot restored: " + strings.Join(names, ", ")
	}
	if n := len(rollbackRunning(c)); n > 0 {
		text += "\n⚠️ " + rollbackStillRun(n) + " and can write the restored files."
	}
	r := Reply{Edit: edit}
	if res.Undo != "" {
		undo := res.Undo[:min(7, len(res.Undo))]
		if c.interactive() {
			text += "\nUndo: /rollback " + undo + " all"
			r.Buttons = [][]Button{{{Text: "↩️ Undo this restore", Data: "/rollback " + undo + " all"}}}
		} else {
			text += "\nSend /rollback " + undo + " all to undo this restore."
		}
	}
	r.Text = text
	c.send(r)
	return nil
}

// addRollbackNote puts the restore note into the next turn. A child session never gets a next
// turn, so its note goes to the parent session. undo is true for the restore of a "before
// rollback" point. When the note of the undone restore still waits for the next turn, the
// undo removes that note and adds none: the model never knew about the restore.
func (c *CommandCtx) addRollbackNote(ctx context.Context, p checkpoint.Preview, res checkpoint.RestoreResult, undo bool) {
	target := p.SessionID
	if s, err := c.store().Get(ctx, target); err == nil && s.Kind == sessions.KindSubagent && s.ParentID != "" {
		target = s.ParentID
	}
	warn := func(err error) {
		if err != nil && c.Deps.Log != nil {
			c.Deps.Log.Warn("rollback note failed", "session", target, "err", err)
		}
	}
	project := filepath.Base(res.Project)
	if !undo {
		warn(c.Deps.Agent.AddRollbackNoteFor(ctx, target, rollbackNote(project, p.Label, res.Restored), res.Undo))
		return
	}
	taken, err := c.Deps.Agent.TakeBackRollbackNote(ctx, target, p.Hash)
	warn(err)
	if taken {
		return
	}
	warn(c.Deps.Agent.AddRollbackNote(ctx, target, rollbackUndoNote(project, res.Restored)))
}

// rollbackList sends the list of the checkpoints of this chat.
func rollbackList(c *CommandCtx, list []checkpoint.Checkpoint, stamp string, now time.Time) error {
	if len(list) == 0 {
		c.send(Reply{Text: "No checkpoint yet."})
		return nil
	}
	interactive := c.interactive()
	var b strings.Builder
	b.WriteString("↩️ **Checkpoints of this chat**\n")
	var row []Button
	var rows [][]Button
	for i, cp := range list {
		fmt.Fprintf(&b, "%d. ", i+1)
		if !interactive {
			fmt.Fprintf(&b, "%s · ", cp.Hash[:min(7, len(cp.Hash))])
		}
		fmt.Fprintf(&b, "%s · %s · %s · %s\n", rollbackTime(cp.At, now), EscapeMarkdown(filepath.Base(cp.Project)),
			EscapeMarkdown(cp.Label), rollbackFiles(cp.Files))
		row = append(row, Button{Text: strconv.Itoa(i + 1), Data: "/rollback " + cp.Hash[:min(7, len(cp.Hash))] + " " + stamp})
		if len(row) == rollbackRowButtons {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}
	if interactive {
		b.WriteString("Tap a number to see the files.")
		c.send(Reply{Text: b.String(), Buttons: rows})
		return nil
	}
	b.WriteString("Send /rollback <hash> to see one.")
	c.send(Reply{Text: b.String()})
	return nil
}

// rollbackPreview sends the files that a restore changes and the buttons to restore.
func rollbackPreview(c *CommandCtx, p checkpoint.Preview, short, stamp string, now time.Time, edit bool) {
	var b strings.Builder
	fmt.Fprintf(&b, "↩️ **Checkpoint %s**\n", short)
	fmt.Fprintf(&b, "%s · %s · %s\n", EscapeMarkdown(filepath.Base(p.Project)), rollbackTime(p.At, now), EscapeMarkdown(p.Label))
	n, m := len(p.Restore), len(p.Restore)+len(p.Keep)
	fmt.Fprintf(&b, "%s go back to the state before the turn.\n", rollbackFiles(n))
	if len(p.Keep) > 0 {
		fmt.Fprintf(&b, "%s changed after the turn and stays as it is:\n", rollbackFiles(len(p.Keep)))
		b.WriteString(rollbackNames(p.Keep))
	}
	b.WriteString("Compared with: ")
	b.WriteString(EscapeMarkdown(p.Source))
	if block := rollbackProcsBlock(c, rollbackRunning(c)); block != "" {
		b.WriteString("\n")
		b.WriteString(block)
	}
	if !c.interactive() {
		if n > 0 {
			fmt.Fprintf(&b, "\nSend /rollback %s go to restore %s.", short, rollbackFiles(n))
		}
		fmt.Fprintf(&b, "\nSend /rollback %s all to restore all %s.", short, rollbackFiles(m))
		c.send(Reply{Text: b.String(), Edit: edit})
		return
	}
	var second []Button
	if n > 0 {
		second = append(second, Button{Text: "↩️ Restore " + strconv.Itoa(n), Data: "/rollback " + short + " go " + stamp})
	}
	second = append(second, Button{Text: "↩️ Restore all " + strconv.Itoa(m), Data: "/rollback " + short + " all " + stamp})
	c.send(Reply{Text: b.String(), Edit: edit, Buttons: [][]Button{{{Text: "❌ Cancel", Data: "/rollback cancel"}}, second}})
}

func init() {
	Register(Command{Name: "rollback", Help: "Undo the file changes of a turn: /rollback [<n> | <hash> [go|all]]",
		Run: cmdRollback, BusyOK: rollbackBusyOK})
}
