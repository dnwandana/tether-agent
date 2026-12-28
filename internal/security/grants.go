package security

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GrantsOff reports whether the gate turned off all saved answers, because the grant store is
// damaged. cause is the first error. A restart clears it.
func (g *Gate) GrantsOff() (off bool, cause string) {
	if !g.grantsOff.Load() {
		return false, ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return true, g.offCause
}

// setGrantsOff turns off all saved answers. It keeps the first cause and logs it one time.
func (g *Gate) setGrantsOff(cause string) {
	g.mu.Lock()
	first := !g.grantsOff.Load()
	if first {
		g.offCause = cause
		g.grantsOff.Store(true)
	}
	g.mu.Unlock()
	if first {
		g.logf("approval: the grant store is damaged, so the gate asks each time and saves no answer", "cause", cause)
	}
}

// grantStoreDamaged reports whether err shows a damaged grant store. A stop, a timeout, and a
// busy database are not damage.
func grantStoreDamaged(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	text := err.Error()
	if strings.Contains(text, "SQLITE_BUSY") || strings.Contains(text, "database is locked") {
		return false
	}
	for _, s := range []string{"no such table", "no such column", "sql: Scan error"} {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

// grantKey returns the session grant key of a rule: the rule ID, plus the wrapper text.
func grantKey(patternID, via string) string {
	if via == "" {
		return patternID
	}
	return patternID + " via " + via
}

// scriptGrantKey returns the session grant key of a script: the SHA-256 hex of the exact bytes.
func scriptGrantKey(code string) string {
	sum := sha256.Sum256([]byte(code))
	return ScriptPatternID + ":" + hex.EncodeToString(sum[:])
}

// shellExpansion matches a variable expansion in a command.
var shellExpansion = regexp.MustCompile(`\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*`)

// sessionApproved reports whether the session memory has a "this session"
// answer for the rule. Unlike granted, it does not read approval_grants.
func (g *Gate) sessionApproved(session, patternID string) bool {
	if session == "" || g.grantsOff.Load() {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sessions[session][patternID]
}

// ResetSession removes the "This session" answers of sessionID and the check state of the
// root session sessionID.
func (g *Gate) ResetSession(sessionID string) {
	g.mu.Lock()
	delete(g.sessions, sessionID)
	g.mu.Unlock()
	g.auto.drop(sessionID)
}

func (g *Gate) timeout() time.Duration {
	if g.Timeout <= 0 {
		return DefaultApprovalTimeout
	}
	return g.Timeout
}

// sessionOf returns the key for the session answers of req.
func sessionOf(req ApprovalRequest) string {
	if req.SessionID != "" {
		return req.SessionID
	}
	return req.SessionKey
}

func (g *Gate) approveSession(session, patternID string) {
	if session == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions == nil {
		g.sessions = map[string]map[string]bool{}
	}
	if g.sessions[session] == nil {
		g.sessions[session] = map[string]bool{}
	}
	g.sessions[session][patternID] = true
}

// firstUngranted returns the first rule in pats that has no grant, or false when no rule needs
// an answer. Each protected rule needs its own session answer. An Always answer for one general
// rule covers each general rule, because its row binds the command bytes, the folder, and the
// programs. With no such row, the first general rule needs a session answer. Like Hermes, the
// function ignores the general rules after the first. With outside, the run read outside
// content: a rule that only says that a script runs ignores the session answer, and the function
// tests each such rule. pats must be in the order of MatchAllDangerous. via is the wrapper text
// of the command. A nil b means that no Always row can cover the request.
func (g *Gate) firstUngranted(ctx context.Context, session string, pats []Pattern, via string, b *alwaysBind, outside bool) (Pattern, bool) {
	var general []Pattern
	for _, pat := range pats {
		if !IsProtectedPatternID(pat.ID) {
			general = append(general, pat)
		} else if !g.granted(ctx, session, pat.ID, via, b) {
			return pat, true
		}
	}
	missing := slices.IndexFunc(general, func(pat Pattern) bool {
		if outside && autoRuns(pat.ID) {
			return true
		}
		return pat.ID == general[0].ID && !g.sessionApproved(session, grantKey(pat.ID, via))
	})
	if missing < 0 {
		return Pattern{}, false
	}
	if b != nil && slices.ContainsFunc(general, func(pat Pattern) bool { return g.alwaysGranted(ctx, pat.ID, *b) }) {
		return Pattern{}, false
	}
	return general[missing], true
}

// autoGranted reports whether an earlier answer covers a check case of an auto chat: each rule
// of checks has a grant. checks is the list of autoCasePats. With outside, a grant never covers
// a rule that only says that a script runs, so an answer from before the outside content does
// not skip the check. firstUngranted cannot do this test, because it does not need a grant for
// each general rule.
func (g *Gate) autoGranted(ctx context.Context, session string, checks []Pattern, via string, b *alwaysBind, outside bool) bool {
	if len(checks) == 0 {
		return false
	}
	for _, pat := range checks {
		if outside && !IsProtectedPatternID(pat.ID) && autoRuns(pat.ID) {
			return false
		}
		if !g.granted(ctx, session, pat.ID, via, b) {
			return false
		}
	}
	return true
}

// granted reports whether an earlier answer allows the rule. A state.db rule
// never has a grant. A protected rule reads only the session answers. A general
// rule reads the session answers and, with a bind, the Always rows.
func (g *Gate) granted(ctx context.Context, session, patternID, via string, b *alwaysBind) bool {
	key := grantKey(patternID, via)
	switch {
	case g.grantsOff.Load(), IsStateDBPatternID(patternID):
		return false
	case IsProtectedPatternID(patternID):
		return g.sessionApproved(session, key)
	}
	if g.sessionApproved(session, key) {
		return true
	}
	return b != nil && g.alwaysGranted(ctx, patternID, *b)
}

// alwaysBind is what an Always row binds: the command bytes, the workdir, the wrappers, and
// the real paths of the programs.
type alwaysBind struct {
	Content, Workdir, Via, Preview string
	Programs                       []string
}

// commandHash returns the SHA-256 hex of the command with the outer white space trimmed.
func commandHash(command string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(command)))
	return hex.EncodeToString(sum[:])
}

// grantID returns the row id of a grant: the SHA-256 hex of the four values joined with "\x00".
func grantID(patternID, content, workdir, via string) string {
	sum := sha256.Sum256([]byte(patternID + "\x00" + content + "\x00" + workdir + "\x00" + via))
	return hex.EncodeToString(sum[:])
}

// grantPreview returns the one-line text that /approvals shows for a command.
func (g *Gate) grantPreview(command string) string {
	if g.Redactor != nil {
		command = g.Redactor.Redact(command)
	}
	line := ShowHidden(strings.TrimSpace(command))
	line = strings.NewReplacer("\n", " ", "\r", " ").Replace(line)
	return cutRunes(line, 60)
}

// bindAlways returns the bind of an Always answer for the request. It returns false when the
// request is not eligible: no workdir, a command that the reader could not read, or a program
// that the gate cannot resolve.
func (g *Gate) bindAlways(req ApprovalRequest, p Parsed) (alwaysBind, bool) {
	if req.Workdir == "" || !p.Read || p.RuntimeText || g.hasCredential(req.Command) {
		return alwaysBind{}, false
	}
	programs, ok := ResolvePrograms(p, req.Workdir, req.Path)
	if !ok {
		return alwaysBind{}, false
	}
	return alwaysBind{
		Content:  commandHash(req.Command),
		Workdir:  req.Workdir,
		Via:      p.ViaKey(),
		Preview:  g.grantPreview(req.Command),
		Programs: programs,
	}, true
}

// programsJSON returns the JSON list of programs. A nil list gives "[]".
func programsJSON(programs []string) string {
	if programs == nil {
		programs = []string{}
	}
	out, err := json.Marshal(programs)
	if err != nil {
		return "[]"
	}
	return string(out)
}

// alwaysGranted reports whether approval_grants has a row for the rule and the bind, and the
// row has the same programs. A database error counts as "no grant", so the gate asks.
func (g *Gate) alwaysGranted(ctx context.Context, patternID string, b alwaysBind) bool {
	if g.DB == nil || g.grantsOff.Load() {
		return false
	}
	id := grantID(patternID, b.Content, b.Workdir, b.Via)
	var raw string
	err := g.DB.QueryRowContext(ctx, "SELECT programs FROM approval_grants WHERE id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		if grantStoreDamaged(err) {
			g.setGrantsOff(err.Error())
		} else {
			g.logf("approval: cannot read approval_grants", "pattern", patternID, "err", err)
		}
		return false
	}
	var stored []string
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		g.setGrantsOff("the programs value of the grant " + id + " is not a JSON list of strings")
		return false
	}
	return slices.Equal(stored, b.Programs)
}

// saveAlways stores an "Always" answer in approval_grants. A row with the same id gets the new
// programs, preview, and time.
func (g *Gate) saveAlways(ctx context.Context, patternID string, b alwaysBind) error {
	if g.DB == nil {
		return errors.New("no state.db")
	}
	_, err := g.DB.ExecContext(ctx, `INSERT INTO approval_grants(id, pattern_id, content_sha256, workdir, via,
		programs, preview, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET programs=excluded.programs, preview=excluded.preview,
		created_at=excluded.created_at`,
		grantID(patternID, b.Content, b.Workdir, b.Via), patternID, b.Content, b.Workdir, b.Via,
		programsJSON(b.Programs), b.Preview, time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("approval: save Always answer for %s: %w", patternID, err)
	}
	return nil
}

// removedAlwaysKey is the kv key of the count of the Always rows that an update removed.
const removedAlwaysKey = "approvals_always_removed"

// RemovedAlwaysCount returns the count of the old Always answers that the update removed. 0
// means that no notice is due. A nil DB gives 0.
func (g *Gate) RemovedAlwaysCount(ctx context.Context) (int, error) {
	if g.DB == nil {
		return 0, nil
	}
	v, ok, err := g.DB.KVGet(ctx, removedAlwaysKey)
	if err != nil {
		return 0, fmt.Errorf("approval: read the count of removed Always answers: %w", err)
	}
	if !ok {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("approval: the count of removed Always answers is not a number: %w", err)
	}
	return n, nil
}

// ClearRemovedAlways deletes the notice count, so the notice shows one time only.
func (g *Gate) ClearRemovedAlways(ctx context.Context) error {
	if g.DB == nil {
		return nil
	}
	if _, err := g.DB.ExecContext(ctx, "DELETE FROM kv WHERE key = '"+removedAlwaysKey+"'"); err != nil {
		return fmt.Errorf("approval: clear the count of removed Always answers: %w", err)
	}
	return nil
}

// AlwaysRow is one stored "Always" answer. ID is the row id. Preview is the redacted command
// and Workdir is the folder of the command. Server and ToolName are set for an MCP row.
type AlwaysRow struct {
	ID, PatternID, Preview, Workdir, Server, ToolName string
	// Via is the wrapper text of the command, for example `bash -c`. Programs are the real
	// paths of the programs, in command order.
	Via       string
	Programs  []string
	CreatedAt time.Time
}

// ListAlways returns the stored "Always" answers, newest first. It leaves out
// the rows of protected rules, because the gate never reads them.
func (g *Gate) ListAlways(ctx context.Context) ([]AlwaysRow, error) {
	if g.DB == nil {
		return nil, nil
	}
	rows, err := g.DB.QueryContext(ctx, `SELECT id, pattern_id, preview, workdir, server, tool_name, via, programs, created_at
		FROM approval_grants ORDER BY created_at DESC, pattern_id, id`)
	if err != nil {
		g.noteDamage(err)
		return nil, fmt.Errorf("approval: list the Always answers: %w", err)
	}
	defer rows.Close()
	var out []AlwaysRow
	for rows.Next() {
		var r AlwaysRow
		var ms int64
		var programs string
		if err := rows.Scan(&r.ID, &r.PatternID, &r.Preview, &r.Workdir, &r.Server, &r.ToolName, &r.Via, &programs, &ms); err != nil {
			g.noteDamage(err)
			return nil, fmt.Errorf("approval: read an Always answer: %w", err)
		}
		var list []string
		if err := json.Unmarshal([]byte(programs), &list); err != nil {
			g.setGrantsOff("the programs value of the grant " + r.ID + " is not a JSON list of strings")
			continue
		}
		if IsProtectedPatternID(r.PatternID) {
			continue
		}
		r.Programs = list
		r.CreatedAt = time.UnixMilli(ms)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		g.noteDamage(err)
		return nil, fmt.Errorf("approval: list the Always answers: %w", err)
	}
	return out, nil
}

// noteDamage turns off all saved answers when err shows a damaged grant store.
func (g *Gate) noteDamage(err error) {
	if grantStoreDamaged(err) {
		g.setGrantsOff(err.Error())
	}
}

// RemoveAlways removes the "Always" row with the row id. It also removes the "this session"
// answers for the rule of the row from each session of this gate: the keys with the rule ID,
// with the rule ID and a wrapper text, and, for an MCP rule, the keys of its content hashes.
func (g *Gate) RemoveAlways(ctx context.Context, id string) error {
	if g.DB == nil {
		return nil
	}
	var patternID string
	err := g.DB.QueryRowContext(ctx, "SELECT pattern_id FROM approval_grants WHERE id = ?", id).Scan(&patternID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("approval: find the Always answer %s: %w", id, err)
	}
	if _, err := g.DB.ExecContext(ctx, "DELETE FROM approval_grants WHERE id = ?", id); err != nil {
		return fmt.Errorf("approval: remove the Always answer for %s: %w", patternID, err)
	}
	g.mu.Lock()
	for _, m := range g.sessions {
		for k := range m {
			if k == patternID || strings.HasPrefix(k, patternID+" via ") ||
				(strings.HasPrefix(patternID, "mcp:") && strings.HasPrefix(k, patternID+":")) {
				delete(m, k)
			}
		}
	}
	g.mu.Unlock()
	return nil
}

// mcpAlwaysGranted reports whether approval_grants has an Always row for the tool and the
// config hash. An error that is not damage counts as "no grant", so the gate asks.
func (g *Gate) mcpAlwaysGranted(ctx context.Context, call MCPCall) bool {
	granted, _ := g.mcpAlwaysState(ctx, call)
	return granted
}

// mcpAlwaysState reports whether approval_grants has an Always row for the tool and the config
// hash. readable is false when the gate cannot read the saved approvals: the gate has no
// database, the grant store is off, or the query failed.
func (g *Gate) mcpAlwaysState(ctx context.Context, call MCPCall) (granted, readable bool) {
	if g.DB == nil || g.grantsOff.Load() {
		return false, false
	}
	pattern := "mcp:" + call.Server + "." + call.Tool
	var one int
	err := g.DB.QueryRowContext(ctx, "SELECT 1 FROM approval_grants WHERE id=?",
		grantID(pattern, call.ConfigHash, "", "")).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, true
	}
	if err != nil {
		if grantStoreDamaged(err) {
			g.setGrantsOff(err.Error())
		} else {
			g.logf("approval: cannot read approval_grants", "pattern", pattern, "err", err)
		}
		return false, false
	}
	return true, true
}

// saveMCPAlways stores an Always answer for an MCP tool and the config hash of its server.
func (g *Gate) saveMCPAlways(ctx context.Context, call MCPCall) error {
	pattern := "mcp:" + call.Server + "." + call.Tool
	_, err := g.DB.ExecContext(ctx, `INSERT INTO approval_grants(id, pattern_id, content_sha256, workdir, via,
		programs, preview, server, tool_name, created_at) VALUES (?, ?, ?, '', '', '[]', '', ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET created_at=excluded.created_at`,
		grantID(pattern, call.ConfigHash, "", ""), pattern, call.ConfigHash, call.Server, call.Tool,
		time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("approval: save Always answer for %s: %w", pattern, err)
	}
	return nil
}
