package issues

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

const (
	defaultDays = 7
	maxDays     = 90
	topItems    = 10
	// loopMin is the count of one signature in one turn that makes a repeat loop.
	loopMin    = 3
	costLimit  = 5.0
	shownRunes = 60
	// kindWidth is the width of the kind column. A longer kind is cut.
	kindWidth = 13

	levelError   = 1
	levelStopped = 2
	levelCost    = 2
	levelLoop    = 3
)

// notFork leaves out a fork, because a fork copies the rows of its parent.
const notFork = `NOT (s.kind = 'chat' AND s.parent_id != '')`

// Item is one line of the report.
type Item struct {
	// Kind is the tool name, "repeat loop", "turn stopped", or "turn over $5".
	Kind string
	// Text is the shown text.
	Text string
	// Count is the number of cases of the item.
	Count int
	// Rank is the level times the count, doubled for a new signature.
	Rank int
	// New is true when no row of the signature is older than the window.
	New bool
	// SessionID is the session of the newest row of the item.
	SessionID string
}

// Report is the ranked list of failures of the last days.
type Report struct {
	// Since is the time of the first row with an error flag in the window, or zero when the
	// window has none.
	Since time.Time
	Days  int
	Items []Item
	// NoData is true when the schema is under 16.
	NoData bool
}

type errRow struct {
	session, tool, content string
	turn                   int64
}

// Build returns the ranked failures of the last days. It only reads, so it works on a
// read-only handle.
func Build(ctx context.Context, d *db.DB, days int, now time.Time) (Report, error) {
	if days < 1 {
		days = defaultDays
	}
	if days > maxDays {
		days = maxDays
	}
	r := Report{Days: days}
	ver, err := d.SchemaVersion(ctx)
	if err != nil {
		return r, err
	}
	if ver < 16 {
		r.NoData = true
		return r, nil
	}
	start := now.Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()

	var first sql.NullInt64
	if err := d.QueryRowContext(ctx,
		`SELECT MIN(timestamp) FROM messages WHERE is_error IS NOT NULL AND timestamp >= ?`, start).Scan(&first); err != nil {
		return r, err
	}
	if first.Valid {
		r.Since = time.UnixMilli(first.Int64).In(now.Location())
	}

	rows, err := readErrors(ctx, d, start)
	if err != nil {
		return r, err
	}
	old, err := readOldSignatures(ctx, d, start)
	if err != nil {
		return r, err
	}

	var items []Item
	// One item for each signature.
	bySig := map[string]*Item{}
	var order []string
	for _, e := range rows {
		sig := Signature(e.tool, e.content)
		it, ok := bySig[sig]
		if !ok {
			it = &Item{Kind: e.tool, Text: cut(Normalize(headLine(e.content)), shownRunes), New: !old[sig]}
			bySig[sig] = it
			order = append(order, sig)
		}
		it.Count++
		it.SessionID = e.session
	}
	for _, sig := range order {
		it := *bySig[sig]
		it.Rank = levelError * it.Count
		items = append(items, it)
	}

	// Repeat loops: one signature 3 times or more in one turn.
	type turnSig struct {
		session string
		turn    int64
		sig     string
	}
	perTurn := map[turnSig]int{}
	var turnOrder []turnSig
	for _, e := range rows {
		k := turnSig{e.session, e.turn, Signature(e.tool, e.content)}
		if perTurn[k] == 0 {
			turnOrder = append(turnOrder, k)
		}
		perTurn[k]++
	}
	loops := map[string]*Item{}
	var loopOrder []string
	toolOf := map[string]string{}
	for _, e := range rows {
		toolOf[Signature(e.tool, e.content)] = e.tool
	}
	for _, k := range turnOrder {
		if perTurn[k] < loopMin {
			continue
		}
		tool := toolOf[k.sig]
		it, ok := loops[tool]
		if !ok {
			it = &Item{Kind: "repeat loop", Text: tool + " failed 3 or more times in one turn"}
			loops[tool] = it
			loopOrder = append(loopOrder, tool)
		}
		it.Count++
		it.SessionID = k.session
	}
	for _, tool := range loopOrder {
		it := *loops[tool]
		it.Rank = levelLoop * it.Count
		items = append(items, it)
	}

	// Stopped turns.
	stopped, err := readStopped(ctx, d, start)
	if err != nil {
		return r, err
	}
	if len(stopped) > 0 {
		items = append(items, Item{Kind: "turn stopped", Text: "max tool rounds reached",
			Count: len(stopped), Rank: levelStopped * len(stopped), SessionID: stopped[len(stopped)-1]})
	}

	// Expensive turns.
	costItems, err := readCosts(ctx, d, start)
	if err != nil {
		return r, err
	}
	items = append(items, costItems...)

	for i := range items {
		if items[i].New {
			items[i].Rank *= 2
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Rank != b.Rank {
			return a.Rank > b.Rank
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Text < b.Text
	})
	if len(items) > topItems {
		items = items[:topItems]
	}
	r.Items = items
	return r, nil
}

func readErrors(ctx context.Context, d *db.DB, start int64) ([]errRow, error) {
	rows, err := d.QueryContext(ctx, `
SELECT m.session_id, m.tool_name, m.content,
  COALESCE((SELECT MAX(u.id) FROM messages u WHERE u.session_id = m.session_id
    AND u.role = 'user' AND u.observed = 0 AND u.id <= m.id), 0)
FROM messages m JOIN sessions s ON s.id = m.session_id
WHERE m.role = 'tool' AND m.is_error = 1 AND m.timestamp >= ? AND `+notFork+`
ORDER BY m.id`, start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []errRow
	for rows.Next() {
		var e errRow
		if err := rows.Scan(&e.session, &e.tool, &e.content, &e.turn); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func readOldSignatures(ctx context.Context, d *db.DB, start int64) (map[string]bool, error) {
	rows, err := d.QueryContext(ctx, `
SELECT m.tool_name, m.content
FROM messages m JOIN sessions s ON s.id = m.session_id
WHERE m.role = 'tool' AND m.is_error = 1 AND m.timestamp < ? AND `+notFork, start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := map[string]bool{}
	for rows.Next() {
		var tool, content string
		if err := rows.Scan(&tool, &content); err != nil {
			return nil, err
		}
		set[Signature(tool, content)] = true
	}
	return set, rows.Err()
}

// stoppedQuery reads the sessions with a turn that used all its tool rounds. The term
// m.role = 'assistant' lets SQLite use the partial index messages_assistant_at. Only assistant
// rows get a finish_reason. The + in ORDER BY +m.id stops a scan in id order, and the order of
// the rows does not change.
const stoppedQuery = `
SELECT m.session_id FROM messages m JOIN sessions s ON s.id = m.session_id
WHERE m.role = 'assistant' AND m.finish_reason = ? AND m.timestamp >= ? AND ` + notFork + ` ORDER BY +m.id`

func readStopped(ctx context.Context, d *db.DB, start int64) ([]string, error) {
	rows, err := d.QueryContext(ctx, stoppedQuery, sessions.FinishRoundLimit, start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// costsQuery reads the cost of each turn: its own assistant rows and the rows of its child
// sessions. The turns CTE reads all user rows once. The child cost searches sessions_parent.
const costsQuery = `
WITH turns AS (
  SELECT m.session_id, m.id AS start_id, m.timestamp AS start_at,
    LEAD(m.id) OVER w AS next_id, LEAD(m.timestamp) OVER w AS next_at
  FROM messages m JOIN sessions s ON s.id = m.session_id
  WHERE m.role = 'user' AND m.observed = 0 AND s.kind IN ('chat', 'cron') AND ` + notFork + `
  WINDOW w AS (PARTITION BY m.session_id ORDER BY m.id))
SELECT t.session_id, s.title,
  COALESCE((SELECT SUM(a.cost_usd) FROM messages a WHERE a.session_id = t.session_id
    AND a.role = 'assistant' AND a.id >= t.start_id
    AND (t.next_id IS NULL OR a.id < t.next_id)), 0),
  COALESCE((SELECT SUM(a.cost_usd) FROM messages a JOIN sessions c ON c.id = a.session_id
    WHERE c.parent_id = t.session_id AND c.kind IN ('subagent', 'review') AND a.role = 'assistant'
    AND c.started_at >= t.start_at AND (t.next_at IS NULL OR c.started_at < t.next_at)), 0)
FROM turns t JOIN sessions s ON s.id = t.session_id
WHERE t.start_at >= ? ORDER BY t.start_id`

func readCosts(ctx context.Context, d *db.DB, start int64) ([]Item, error) {
	rows, err := d.QueryContext(ctx, costsQuery, start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type agg struct {
		title    string
		count    int
		max      float64
		maxChild float64
	}
	bySession := map[string]*agg{}
	var order []string
	for rows.Next() {
		var id, title string
		var own, child float64
		if err := rows.Scan(&id, &title, &own, &child); err != nil {
			return nil, err
		}
		total := own + child
		if total <= costLimit {
			continue
		}
		a, ok := bySession[id]
		if !ok {
			a = &agg{title: title}
			bySession[id] = a
			order = append(order, id)
		}
		a.count++
		if total > a.max {
			a.max, a.maxChild = total, child
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Item
	for _, id := range order {
		a := bySession[id]
		title := a.title
		if title == "" {
			title = "New session"
		}
		text := fmt.Sprintf("session %q, $%.2f", cut(title, 40), a.max)
		if a.maxChild > 0 {
			text += " with subagents"
		}
		out = append(out, Item{Kind: "turn over $5", Text: text, Count: a.count,
			Rank: levelCost * a.count, SessionID: id})
	}
	return out, nil
}

// cut returns s, or its first n-1 runes and "…" when s has more than n runes.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// Format returns the text of the report, one line for each item. The line ends with the session
// of the newest case of the item, so the owner can run tether sessions trace on it.
func Format(r Report) string {
	if r.NoData {
		return "No data yet. The error flag of tool calls starts with schema 16. Start the gateway of this release once.\n"
	}
	days := fmt.Sprintf("%d days", r.Days)
	if r.Days == 1 {
		days = "1 day"
	}
	var b strings.Builder
	if r.Since.IsZero() {
		fmt.Fprintf(&b, "Failures of the last %s (no row with an error flag yet):\n\n", days)
	} else {
		fmt.Fprintf(&b, "Failures since %s (the first row with an error flag), last %s:\n\n",
			r.Since.Format("2006-01-02"), days)
	}
	if len(r.Items) == 0 {
		b.WriteString("No failures.\n")
		return b.String()
	}
	width, anyNew, anyID := 0, false, false
	for _, it := range r.Items {
		if n := utf8.RuneCountInString(it.Text); n > width {
			width = n
		}
		anyNew = anyNew || it.New
		anyID = anyID || it.SessionID != ""
	}
	for _, it := range r.Items {
		fmt.Fprintf(&b, "%4d×  %-*s  %s", it.Count, kindWidth, cut(it.Kind, kindWidth), it.Text)
		pad := strings.Repeat(" ", width-utf8.RuneCountInString(it.Text))
		switch {
		case it.SessionID != "":
			b.WriteString(pad)
			if it.New {
				b.WriteString("  new")
			} else if anyNew {
				b.WriteString("     ")
			}
			b.WriteString("  ")
			b.WriteString(it.SessionID)
		case anyNew && it.New:
			b.WriteString(pad)
			b.WriteString("  new")
		}
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	if anyID {
		b.WriteString("The last column is the session of the newest case.\n")
	}
	b.WriteString("Run tether sessions trace <id> for one turn.\n")
	return b.String()
}
