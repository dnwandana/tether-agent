package sessions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// ErrNoTurn means the session has no finished turn at the asked position.
var ErrNoTurn = errors.New("sessions: no finished turn")

// Trace is the read of one finished turn of a session.
type Trace struct {
	SessionID string
	// UserText is the content of the user row that starts the turn.
	UserText string
	// Start is the time of the starting user row. End is the time of the last row of the turn.
	Start, End time.Time
	// Cost is the cost of the model calls plus the cost of the child runs.
	Cost  float64
	Model TracePart
	// Subagents and Reviews are the child runs that started in the turn.
	Subagents, Reviews TracePart
	// Tools is sorted by Time, longest first.
	Tools []TraceTool
	// Calls holds each model call and each tool call in row order.
	Calls []TraceCall
	// Approvals counts the decisions of the turn by source: the decisions of the tool calls of
	// the turn, and each decision of a child session in the time of the turn.
	Approvals map[string]int
	// NoTimes is true when the turn has tool rows and none of them has a duration (rows from
	// before schema 16).
	NoTimes bool
	// Script counts the inner calls of the scripts of the turn.
	Script TraceScript
}

// TraceScript counts the inner tool calls of the execute_code scripts of a turn.
type TraceScript struct{ Calls, Failed int }

// TracePart is the sum of one group of calls or runs.
type TracePart struct {
	Count int
	Cost  float64
	// Time is the sum of latency_ms for model calls, and the sum of the run times for child runs.
	Time time.Duration
}

// TraceTool is the sum of the calls of one tool.
type TraceTool struct {
	Name   string
	Count  int
	Errors int
	Time   time.Duration
}

// TraceCall is one model call or one tool call.
type TraceCall struct {
	At time.Time
	// Role is "assistant" or "tool".
	Role string
	// Name is the tool name of a tool call. Model is the model of a model call.
	Name, Model string
	Cost        float64
	Time        time.Duration
	// HasTime is false when the row has no time.
	HasTime bool
	IsError bool
	// ToolCallID is the id of the tool call of a tool row.
	ToolCallID string
	// Inner holds the code_calls rows of an execute_code call, in the order of seq.
	Inner []CodeCall
	// Interrupted is true for an execute_code call of an assistant row that has no tool row.
	Interrupted bool
}

// traceChildrenQuery reads the child sessions of one turn. It searches the index sessions_parent.
const traceChildrenQuery = `SELECT c.kind, COALESCE(SUM(m.cost_usd), 0), c.started_at,
			COALESCE(MAX(m.timestamp), c.started_at)
		FROM sessions c LEFT JOIN messages m ON m.session_id = c.id AND m.role = 'assistant'
		WHERE c.parent_id = ? AND c.kind IN ('subagent', 'review') AND c.started_at >= ?
			AND (? = 0 OR c.started_at < ?)
		GROUP BY c.id`

// Trace returns one finished turn of the session. A turn starts at a user row with observed = 0
// and ends before the next such row. A steer goes into a tool row, so it does not start a turn.
// Compacted rows count. Back 1 is the last finished turn. A true running skips the newest turn.
// It also reads the inner calls of each execute_code call, and it lists an execute_code call
// with no tool row as interrupted.
func (s *Store) Trace(ctx context.Context, sessionID string, back int, running bool) (Trace, error) {
	if _, err := s.Get(ctx, sessionID); err != nil {
		return Trace{}, err
	}
	if back < 1 {
		back = 1
	}
	type turnStart struct {
		id, at  int64
		content string
	}
	var starts []turnStart
	rows, err := s.db.QueryContext(ctx, `SELECT id, timestamp, content FROM messages
		WHERE session_id = ? AND role = 'user' AND observed = 0 ORDER BY id`, sessionID)
	if err != nil {
		return Trace{}, fmt.Errorf("sessions: trace starts: %w", err)
	}
	for rows.Next() {
		var st turnStart
		if err := rows.Scan(&st.id, &st.at, &st.content); err != nil {
			rows.Close()
			return Trace{}, fmt.Errorf("sessions: trace starts: %w", err)
		}
		starts = append(starts, st)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Trace{}, fmt.Errorf("sessions: trace starts: %w", err)
	}
	n := len(starts)
	if running {
		n--
	}
	if n-back < 0 {
		return Trace{}, ErrNoTurn
	}
	turn := starts[n-back]
	var nextID, nextAt int64
	if n-back+1 < len(starts) {
		nextID, nextAt = starts[n-back+1].id, starts[n-back+1].at
	}
	tr := Trace{SessionID: sessionID, UserText: turn.content, Start: time.UnixMilli(turn.at).UTC()}

	rows, err = s.db.QueryContext(ctx, `SELECT role, tool_name, tool_call_id, model, cost_usd, latency_ms,
		is_error, duration_ms, timestamp, tool_calls FROM messages
		WHERE session_id = ? AND id >= ? AND (? = 0 OR id < ?) ORDER BY id`, sessionID, turn.id, nextID, nextID)
	if err != nil {
		return Trace{}, fmt.Errorf("sessions: trace rows: %w", err)
	}
	byTool := map[string]*TraceTool{}
	var callIDs []string
	var toolRows, timedTools int
	// script is one execute_code call of the turn. idx is its index in tr.Calls.
	type script struct {
		id       string
		from, to int64
		idx      int
		matched  bool
	}
	var scripts []script
	for rows.Next() {
		var (
			role, tool, callID, model string
			cost                      sql.NullFloat64
			latency                   sql.NullInt64
			isErr, dur                sql.NullInt64
			ts                        int64
			toolCalls                 sql.NullString
		)
		if err := rows.Scan(&role, &tool, &callID, &model, &cost, &latency, &isErr, &dur, &ts, &toolCalls); err != nil {
			rows.Close()
			return Trace{}, fmt.Errorf("sessions: trace rows: %w", err)
		}
		at := time.UnixMilli(ts).UTC()
		tr.End = at
		switch role {
		case "assistant":
			lat := time.Duration(latency.Int64) * time.Millisecond
			tr.Model.Count++
			tr.Model.Cost += cost.Float64
			tr.Model.Time += lat
			tr.Calls = append(tr.Calls, TraceCall{At: at, Role: role, Model: model, Cost: cost.Float64,
				Time: lat, HasTime: latency.Int64 > 0})
			// A bad tool_calls value only skips the scripts of the row.
			var tcs []provider.ToolCall
			if toolCalls.Valid && json.Unmarshal([]byte(toolCalls.String), &tcs) == nil {
				for _, c := range tcs {
					if c.Name == "execute_code" {
						scripts = append(scripts, script{id: c.ID, from: ts, idx: -1})
					}
				}
			}
		case "tool":
			toolRows++
			t := byTool[tool]
			if t == nil {
				t = &TraceTool{Name: tool}
				byTool[tool] = t
			}
			t.Count++
			call := TraceCall{At: at, Role: role, Name: tool, ToolCallID: callID, IsError: isErr.Valid && isErr.Int64 == 1}
			if call.IsError {
				t.Errors++
			}
			if dur.Valid {
				call.Time = time.Duration(dur.Int64) * time.Millisecond
				call.HasTime = true
				t.Time += call.Time
				timedTools++
			}
			if tool == "execute_code" {
				// Match the last open call with the same id. A tool row with no assistant row
				// uses the turn start.
				j := -1
				for k, sc := range slices.Backward(scripts) {
					if !sc.matched && sc.id == callID {
						j = k
						break
					}
				}
				if j < 0 {
					scripts = append(scripts, script{id: callID, from: turn.at})
					j = len(scripts) - 1
				}
				scripts[j].matched, scripts[j].to, scripts[j].idx = true, ts, len(tr.Calls)
			}
			tr.Calls = append(tr.Calls, call)
			if callID != "" {
				callIDs = append(callIDs, callID)
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Trace{}, fmt.Errorf("sessions: trace rows: %w", err)
	}
	tr.NoTimes = toolRows > 0 && timedTools == 0
	for _, t := range byTool {
		tr.Tools = append(tr.Tools, *t)
	}
	sort.Slice(tr.Tools, func(i, j int) bool {
		a, b := tr.Tools[i], tr.Tools[j]
		if a.Time != b.Time {
			return a.Time > b.Time
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Name < b.Name
	})

	rows, err = s.db.QueryContext(ctx, traceChildrenQuery, sessionID, turn.at, nextAt, nextAt)
	if err != nil {
		return Trace{}, fmt.Errorf("sessions: trace children: %w", err)
	}
	for rows.Next() {
		var kind string
		var cost float64
		var started, last int64
		if err := rows.Scan(&kind, &cost, &started, &last); err != nil {
			rows.Close()
			return Trace{}, fmt.Errorf("sessions: trace children: %w", err)
		}
		part := &tr.Subagents
		if kind == "review" {
			part = &tr.Reviews
		}
		part.Count++
		part.Cost += cost
		part.Time += time.Duration(last-started) * time.Millisecond
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Trace{}, fmt.Errorf("sessions: trace children: %w", err)
	}

	query := `SELECT source, COUNT(*) FROM approval_log
		WHERE session_id IN (SELECT id FROM sessions WHERE parent_id = ? AND kind IN ('subagent', 'review'))
			AND at >= ? AND (? = 0 OR at < ?)
		GROUP BY source`
	args := []any{sessionID, turn.at, nextAt, nextAt}
	if len(callIDs) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(callIDs)), ",")
		query = `SELECT source, COUNT(*) FROM approval_log
			WHERE ((session_id = ? AND tool_call_id IN (` + marks + `))
				OR session_id IN (SELECT id FROM sessions WHERE parent_id = ? AND kind IN ('subagent', 'review')))
				AND at >= ? AND (? = 0 OR at < ?)
			GROUP BY source`
		args = []any{sessionID}
		for _, id := range callIDs {
			args = append(args, id)
		}
		args = append(args, sessionID, turn.at, nextAt, nextAt)
	}
	rows, err = s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return Trace{}, fmt.Errorf("sessions: trace approvals: %w", err)
	}
	for rows.Next() {
		var source string
		var count int
		if err := rows.Scan(&source, &count); err != nil {
			rows.Close()
			return Trace{}, fmt.Errorf("sessions: trace approvals: %w", err)
		}
		if tr.Approvals == nil {
			tr.Approvals = map[string]int{}
		}
		tr.Approvals[source] = count
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Trace{}, fmt.Errorf("sessions: trace approvals: %w", err)
	}

	// Each open call is interrupted. Its window ends just before the next script of the turn
	// with the same id, else at the next turn, so a row never counts for two calls. All other
	// rows are closed here, because the store has one connection.
	for k := range scripts {
		if !scripts[k].matched {
			to := nextAt
			for _, later := range scripts[k+1:] {
				if later.id == scripts[k].id {
					to = later.from - 1
					break
				}
			}
			scripts[k].to, scripts[k].idx = to, len(tr.Calls)
			tr.Calls = append(tr.Calls, TraceCall{At: time.UnixMilli(scripts[k].from).UTC(), Role: "tool",
				Name: "execute_code", ToolCallID: scripts[k].id, Interrupted: true})
		}
	}
	for _, sc := range scripts {
		inner, err := s.CodeCalls(ctx, sessionID, sc.id, sc.from, sc.to)
		if err != nil {
			return Trace{}, fmt.Errorf("sessions: trace script calls: %w", err)
		}
		tr.Calls[sc.idx].Inner = inner
		tr.Script.Calls += len(inner)
		for _, r := range inner {
			if r.IsError {
				tr.Script.Failed++
			}
		}
	}
	tr.Cost = tr.Model.Cost + tr.Subagents.Cost + tr.Reviews.Cost
	return tr, nil
}
