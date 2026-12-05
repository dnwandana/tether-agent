package agent

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// observedAt marks the rows at the indexes as observed group messages.
func observedAt(ms []sessions.StoredMessage, idx ...int) []sessions.StoredMessage {
	for _, i := range idx {
		ms[i].Meta.Observed = true
	}
	return ms
}

// ids returns the id of each row.
func ids(ms []sessions.StoredMessage) []int64 {
	out := make([]int64, len(ms))
	for i, m := range ms {
		out[i] = m.ID
	}
	return out
}

func TestRepairSkipsObservedRows(t *testing.T) {
	for _, c := range []struct {
		name string
		in   []sessions.StoredMessage
		want []int64 // 0 is a synthetic result
		same bool    // the output is the input slice
	}{
		{"before the block", observedAt(stored(user("a"), user("o1"), asst("c1"), res("c1"), assistant("done")), 1),
			[]int64{1, 2, 3, 4, 5}, true},
		{"inside the block", observedAt(stored(user("a"), asst("c1", "c2"), res("c1"), user("o1"), res("c2"), assistant("done")), 3),
			[]int64{1, 2, 3, 5, 4, 6}, false},
		{"two inside the block", observedAt(stored(user("a"), asst("c1", "c2", "c3"), res("c1"), user("o1"), res("c2"), user("o2"), res("c3")), 3, 5),
			[]int64{1, 2, 3, 5, 7, 4, 6}, false},
		{"inside the block with a missing result", observedAt(stored(user("a"), asst("c1", "c2"), res("c1"), user("o1")), 3),
			[]int64{1, 2, 3, 0, 4}, false},
		{"after the block", observedAt(stored(user("a"), asst("c1"), res("c1"), user("o1"), assistant("done")), 3),
			[]int64{1, 2, 3, 4, 5}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := slices.Clone(c.in)
			got := repairToolCalls(c.in)
			if !slices.Equal(ids(got), c.want) {
				t.Fatalf("ids %v, want %v", ids(got), c.want)
			}
			if !reflect.DeepEqual(c.in, before) {
				t.Fatal("repairToolCalls must not change its input")
			}
			if c.same && &got[0] != &c.in[0] {
				t.Fatal("with nothing to move, the output is the input slice")
			}
			for _, m := range got {
				if m.ID == 0 {
					wantSynthetic(t, m, "c2")
				}
			}
		})
	}
}

// observeTool saves an observed group message while it runs, as Telegram does during a
// tool call.
type observeTool struct {
	a      *Agent
	sessID string
}

func (observeTool) Name() string       { return "observe" }
func (observeTool) Toolset() string    { return tools.SetTerminal }
func (observeTool) ParallelSafe() bool { return false }
func (observeTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: "observe", Description: "observe", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (o observeTool) Run(ctx context.Context, _ json.RawMessage, _ *tools.Env) (string, error) {
	_, err := o.a.Store.Append(ctx, o.sessID, user("[Carol|333]\nlate talk"), sessions.MessageMeta{Observed: true})
	if err != nil {
		return "", err
	}
	return "ran", nil
}

func TestObservedRowDuringToolCall(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "observe", `{}`)), text("done"), text("next"))
	a, sess := newAgent(t, fp)
	a.Tools.Register(observeTool{a: a, sessID: sess.ID})
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "[Bob|222]\ngo", Toolsets: all(), Sink: &recSink{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "[Bob|222]\nnext", Toolsets: all(), Sink: &recSink{}}); err != nil {
		t.Fatal(err)
	}
	for i, req := range fp.requests[1:] {
		results := map[string]int{}
		for _, m := range req.Messages {
			if m.Role == provider.RoleTool {
				results[m.ToolCallID]++
				if m.Content == missingToolResult {
					t.Errorf("request %d has a synthetic result for %s", i+1, m.ToolCallID)
				}
			}
		}
		if results["c1"] != 1 || len(results) != 1 {
			t.Fatalf("request %d: want exactly one result for c1, got %v", i+1, results)
		}
	}
	users := userContents(fp.requests[2].Messages)
	last := users[len(users)-1]
	if !strings.HasPrefix(last, ObservedHeader) || !strings.Contains(last, "late talk") ||
		!strings.HasSuffix(last, CurrentHeader+"\n[Bob|222]\nnext") {
		t.Fatalf("the observed text must be in the block of the next turn: %q", last)
	}
}
