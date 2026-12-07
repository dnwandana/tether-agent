package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// textTool returns a fixed text or a fixed error under a fixed name.
type textTool struct {
	name, text string
	err        error
}

func (x textTool) Name() string       { return x.name }
func (x textTool) Toolset() string    { return tools.SetTerminal }
func (x textTool) ParallelSafe() bool { return false }
func (x textTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: x.name, Description: x.name, Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (x textTool) Run(context.Context, json.RawMessage, *tools.Env) (string, error) {
	return x.text, x.err
}

// blockTool waits for the end of the context.
type blockTool struct{}

func (blockTool) Name() string       { return "block" }
func (blockTool) Toolset() string    { return tools.SetTerminal }
func (blockTool) ParallelSafe() bool { return false }
func (blockTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: "block", Description: "block", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (blockTool) Run(ctx context.Context, _ json.RawMessage, _ *tools.Env) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// toolRowCols is the error flag and the duration of one stored tool row.
type toolRowCols struct {
	name       string
	isErr, dur sql.NullInt64
}

// toolRowColumns returns the tool rows of the session in row order.
func toolRowColumns(t *testing.T, a *Agent, sessID string) []toolRowCols {
	t.Helper()
	rows, err := a.DB.QueryContext(ctx, `SELECT tool_name, is_error, duration_ms FROM messages
		WHERE session_id = ? AND role = 'tool' ORDER BY id`, sessID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []toolRowCols
	for rows.Next() {
		var r toolRowCols
		if err := rows.Scan(&r.name, &r.isErr, &r.dur); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestToolRowMeta(t *testing.T) {
	ptrB := func(b bool) *bool { return &b }
	ptrI := func(n int64) *int64 { return &n }
	for _, c := range []struct {
		name        string
		tool        string
		r           tools.Result
		d           time.Duration
		interrupted bool
		want        sessions.MessageMeta
	}{
		{"error result", "read_file", tools.Result{Text: "no such file", IsError: true}, 250 * time.Millisecond, false,
			sessions.MessageMeta{IsError: ptrB(true), DurationMS: ptrI(250)}},
		{"success", "read_file", tools.Result{Text: "ok"}, 40 * time.Millisecond, false,
			sessions.MessageMeta{IsError: ptrB(false), DurationMS: ptrI(40)}},
		{"checkpoint time is not counted", "write_file", tools.Result{Text: "ok", CheckpointDur: 200 * time.Millisecond}, 250 * time.Millisecond, false,
			sessions.MessageMeta{IsError: ptrB(false), DurationMS: ptrI(50)}},
		{"checkpoint time over the run time", "write_file", tools.Result{Text: "ok", CheckpointDur: 300 * time.Millisecond}, 250 * time.Millisecond, false,
			sessions.MessageMeta{IsError: ptrB(false), DurationMS: ptrI(0)}},
		{"terminal exit code", "terminal", tools.Result{Text: "FAIL\n[exit code: 1]"}, time.Second, false,
			sessions.MessageMeta{IsError: ptrB(true), DurationMS: ptrI(1000)}},
		{"terminal timeout", "terminal", tools.Result{Text: "x\n[timed out after 30s]"}, time.Second, false,
			sessions.MessageMeta{IsError: ptrB(true), DurationMS: ptrI(1000)}},
		{"terminal kill", "terminal", tools.Result{Text: "x\n[killed by signal killed]"}, time.Second, false,
			sessions.MessageMeta{IsError: ptrB(true), DurationMS: ptrI(1000)}},
		{"terminal success", "terminal", tools.Result{Text: "ok"}, time.Second, false,
			sessions.MessageMeta{IsError: ptrB(false), DurationMS: ptrI(1000)}},
		{"terminal success that prints an old exit code", "terminal",
			tools.Result{Text: "old run:\n[exit code: 1]\nnew run:\nPASS\nok  x 0.1s\n"}, time.Second, false,
			sessions.MessageMeta{IsError: ptrB(false), DurationMS: ptrI(1000)}},
		{"exit code text of another tool", "read_file", tools.Result{Text: "[exit code: 1]"}, time.Second, false,
			sessions.MessageMeta{IsError: ptrB(false), DurationMS: ptrI(1000)}},
		{"interrupted round", "terminal", tools.Result{Text: cancelledText, IsError: true}, 0, true,
			sessions.MessageMeta{Outside: []string{"web_fetch"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var outside []string
			if c.interrupted {
				outside = []string{"web_fetch"}
			}
			got := toolRowMeta(c.tool, c.r, c.d, c.interrupted, outside)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v (%v, %v), want %+v", got, deref(got.IsError), deref(got.DurationMS), c.want)
			}
		})
	}
}

// deref returns the value of p, or "nil".
func deref[T any](p *T) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

func TestToolRowsStoreFlagAndDuration(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "echo", `{"s":"x"}`), tc("c2", "terminal", `{}`), tc("c3", "fail", `{}`)), text("done"))
	a, sess := newAgent(t, fp, echoTool{},
		textTool{name: "terminal", text: "FAIL ./x\n[exit code: 1]"},
		textTool{name: "fail", err: errors.New("boom")})
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}}); err != nil {
		t.Fatal(err)
	}
	rows := toolRowColumns(t, a, sess.ID)
	if len(rows) != 3 {
		t.Fatalf("%+v", rows)
	}
	for i, want := range []int64{0, 1, 1} {
		r := rows[i]
		if !r.isErr.Valid || r.isErr.Int64 != want || !r.dur.Valid || r.dur.Int64 < 0 {
			t.Fatalf("row %d (%s): %+v", i, r.name, r)
		}
	}
}

func TestCancelledRoundStoresNull(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "block", `{}`), tc("c2", "echo", `{"s":"x"}`)))
	a, sess := newAgent(t, fp, blockTool{}, echoTool{})
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := a.RunTurn(cctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	rows := toolRowColumns(t, a, sess.ID)
	if len(rows) != 2 {
		t.Fatalf("%+v", rows)
	}
	for _, r := range rows {
		if r.isErr.Valid || r.dur.Valid {
			t.Fatalf("a cut round must store NULL: %+v", r)
		}
	}
}

func TestRoundLimitFinishReason(t *testing.T) {
	// The summary text gets round_limit.
	fp := echoRounds(2, text("summary"))
	a, sess := newAgent(t, fp, echoTool{})
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "loop", Toolsets: all(), Sink: &recSink{}, MaxTurns: 2}); err != nil {
		t.Fatal(err)
	}
	msgs := messages(t, a, sess.ID)
	if last := msgs[len(msgs)-1]; last.Msg.Content != "summary" || last.Meta.FinishReason != sessions.FinishRoundLimit {
		t.Fatalf("%+v", last)
	}

	// The empty row after two empty summaries gets round_limit.
	fp = echoRounds(2, text(""), text(""))
	a, sess = newAgent(t, fp, echoTool{})
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "loop", Toolsets: all(), Sink: &recSink{}, MaxTurns: 2})
	if err != nil || !res.NoSummary {
		t.Fatal(res, err)
	}
	msgs = messages(t, a, sess.ID)
	if last := msgs[len(msgs)-1]; last.Msg.Content != "" || last.Meta.FinishReason != sessions.FinishRoundLimit {
		t.Fatalf("%+v", last)
	}

	// The partial text of a failed summary call gets round_limit.
	fp = echoRounds(2, step{text: "partial", err: errors.New("provider down")})
	a, sess = newAgent(t, fp, echoTool{})
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "loop", Toolsets: all(), Sink: &recSink{}, MaxTurns: 2}); err == nil {
		t.Fatal("want the call error")
	}
	msgs = messages(t, a, sess.ID)
	if last := msgs[len(msgs)-1]; last.Msg.Content != "partial" || last.Meta.FinishReason != sessions.FinishRoundLimit {
		t.Fatalf("%+v", last)
	}

	// A turn under the limit keeps the finish reason of the provider.
	fp = scripted(toolCalls(tc("c1", "echo", `{"s":"x"}`)), text("done"))
	a, sess = newAgent(t, fp, echoTool{})
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}, MaxTurns: 2}); err != nil {
		t.Fatal(err)
	}
	msgs = messages(t, a, sess.ID)
	if last := msgs[len(msgs)-1]; last.Meta.FinishReason != "stop" {
		t.Fatalf("%+v", last)
	}
}

func TestToolRowMetaMatchesCallFailed(t *testing.T) {
	for _, c := range []struct {
		tool string
		r    tools.Result
	}{
		{"terminal", tools.Result{Text: "boom\n[exit code: 2]"}},
		{"terminal", tools.Result{Text: "ok"}},
		{"read_file", tools.Result{Text: "[exit code: 1]"}},
		{"web_fetch", tools.Result{Text: "no page", IsError: true}},
	} {
		m := toolRowMeta(c.tool, c.r, time.Second, false, nil)
		if m.IsError == nil || *m.IsError != tools.CallFailed(c.tool, c.r) {
			t.Fatalf("%s %q: toolRowMeta and CallFailed differ", c.tool, c.r.Text)
		}
	}
}
