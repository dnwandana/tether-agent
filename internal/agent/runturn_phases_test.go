package agent

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dnwandana/tether-agent/internal/provider"
)

var updateRunTurnGolden = flag.Bool("update-runturn", false, "write testdata/runturn_phases.golden.json")

// turnRecord holds what one turn shows outside the agent.
type turnRecord struct {
	Requests [][]string // one line for each message of each request: role, tool call id, content
	Systems  []string   // the system prompt of each request
	Rows     []string   // one line for each stored row: role, finish reason, content
	Final    string
	Rounds   int
	HitLimit bool
	Pending  string
	Err      string
}

// recordTurn reads the requests of the fake provider and the stored rows of the session.
func recordTurn(t *testing.T, a *Agent, sessionID string, fp *fakeProv, res TurnResult, err error) turnRecord {
	t.Helper()
	rec := turnRecord{Final: res.Final, Rounds: res.ToolRounds, HitLimit: res.HitLimit, Pending: res.PendingSteer}
	if err != nil {
		rec.Err = err.Error()
	}
	fp.mu.Lock()
	for _, req := range fp.requests {
		var lines []string
		for _, m := range req.Messages {
			lines = append(lines, fmt.Sprintf("%s|%s|%s", m.Role, m.ToolCallID, m.Content))
		}
		rec.Requests = append(rec.Requests, lines)
		rec.Systems = append(rec.Systems, req.System)
	}
	fp.mu.Unlock()
	rows, merr := a.Store.Messages(ctx, sessionID)
	if merr != nil {
		t.Fatal(merr)
	}
	for _, r := range rows {
		rec.Rows = append(rec.Rows, fmt.Sprintf("%s|%s|%s", r.Msg.Role, r.Meta.FinishReason, r.Msg.Content))
	}
	return rec
}

// TestRunTurnPhasesGolden runs three scripted turns and compares the requests, the stored
// rows, and the result with a golden file.
func TestRunTurnPhasesGolden(t *testing.T) {
	call := provider.ToolCall{ID: "c1", Name: "echo", Args: `{"S":"a"}`}
	cases := []struct {
		name     string
		script   []step
		maxTurns int
		steer    string // pushed during the first model call
	}{
		{"tool round, steer, answer", []step{{calls: []provider.ToolCall{call}}, {text: "done"}}, 0, "go left"},
		{"round limit and summary", []step{{calls: []provider.ToolCall{call}}, {text: "summary"}}, 1, ""},
		{"model error after a tool round", []step{{calls: []provider.ToolCall{call}}, {err: errors.New("boom")}}, 0, ""},
	}
	got := map[string]turnRecord{}
	for _, c := range cases {
		fp := &fakeProv{name: "primary", model: "test-model", script: c.script}
		a, sess := newAgent(t, fp, echoTool{})
		q := NewSteerQueue()
		if c.steer != "" {
			fp.onRequest = func(i int) {
				if i == 0 {
					q.Push(c.steer)
				}
			}
		}
		res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{},
			System: "SYS", MaxTurns: c.maxTurns, Steer: q})
		got[c.name] = recordTurn(t, a, sess.ID, fp, res, err)
	}
	data, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	path := filepath.Join("testdata", "runturn_phases.golden.json")
	if *updateRunTurnGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read the golden file: %v", err)
	}
	if string(want) != string(data) {
		t.Errorf("the turn record differs from %s.\nwant:\n%s\ngot:\n%s", path, want, data)
	}
}
