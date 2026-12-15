package tools

import (
	"log/slog"
	"slices"
	"sync"
	"testing"
)

// recToolTime records the ToolTime calls of an env and the calls of their stops.
type recToolTime struct {
	mu    sync.Mutex
	tools []string
	stops int
}

func (r *recToolTime) fn(tool string) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools = append(r.tools, tool)
	return func() {
		r.mu.Lock()
		r.stops++
		r.mu.Unlock()
	}
}

func (r *recToolTime) counts() ([]string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.tools), r.stops
}

// TestDispatchToolTimeRule: a TimerShow tool gets one entry and one stop. terminal, clarify, and
// request_secret get none.
func TestDispatchToolTimeRule(t *testing.T) {
	for _, c := range []struct {
		name string
		want bool
	}{
		{"web_fetch", true}, {"acp_delegate", true}, {"delegate_task", true}, {"mcp_github_search", true},
		{"terminal", false}, {"clarify", false}, {"request_secret", false},
	} {
		rec := &recToolTime{}
		res := dispatch(t, fakeTool{name: c.name, set: "file", out: "ok"}, `{}`, &Env{ToolTime: rec.fn})
		if res.IsError {
			t.Fatalf("%s: %+v", c.name, res)
		}
		tools, stops := rec.counts()
		if c.want && (!slices.Equal(tools, []string{c.name}) || stops != 1) {
			t.Errorf("%s: entries %v, stops %d, want [%s] and 1", c.name, tools, stops, c.name)
		}
		if !c.want && (len(tools) != 0 || stops != 0) {
			t.Errorf("%s: entries %v, stops %d, want none", c.name, tools, stops)
		}
	}
}

// TestDispatchToolTimeForExecuteCode: execute_code runs through RunOutsideNote and still gets the time.
func TestDispatchToolTimeForExecuteCode(t *testing.T) {
	rec := &recToolTime{}
	tool := noteRunTool{outsideRunTool{fakeTool: fakeTool{name: "execute_code", out: "[exit code: 0]"}}, ""}
	dispatch(t, tool, `{}`, &Env{ToolTime: rec.fn})
	if tools, stops := rec.counts(); !slices.Equal(tools, []string{"execute_code"}) || stops != 1 {
		t.Fatalf("entries %v, stops %d", tools, stops)
	}
}

// TestDispatchToolTimeWrapsTheRun: the entry starts before the tool runs and stops after it.
func TestDispatchToolTimeWrapsTheRun(t *testing.T) {
	rec := &recToolTime{}
	ran := false
	tool := probeTool{fakeTool: fakeTool{name: "web_search", set: "web"}, run: func() {
		ran = true
		if tools, stops := rec.counts(); len(tools) != 1 || stops != 0 {
			t.Errorf("during the run: entries %v, stops %d, want 1 and 0", tools, stops)
		}
	}}
	dispatch(t, tool, `{}`, &Env{ToolTime: rec.fn})
	if _, stops := rec.counts(); !ran || stops != 1 {
		t.Fatalf("ran %v, stops %d", ran, stops)
	}
}

// TestDispatchToolTimeStopsOnPanic: a panic of the tool also stops the entry.
func TestDispatchToolTimeStopsOnPanic(t *testing.T) {
	rec := &recToolTime{}
	res := dispatch(t, fakeTool{name: "web_search", set: "web", panics: true}, `{}`, &Env{ToolTime: rec.fn, Log: slog.Default()})
	if _, stops := rec.counts(); !res.IsError || stops != 1 {
		t.Fatalf("res %+v, stops %d", res, stops)
	}
}

// TestDispatchNoToolTimeOnRefusal: a call that Dispatch refuses before the tool shows no time.
func TestDispatchNoToolTimeOnRefusal(t *testing.T) {
	rec := &recToolTime{}
	res := dispatch(t, fakeTool{name: "web_fetch", set: "web", out: "ok"}, `{}`, &Env{ToolTime: rec.fn, DraftOnly: true})
	if tools, _ := rec.counts(); !res.IsError || len(tools) != 0 {
		t.Fatalf("res %+v, entries %v", res, tools)
	}
}
