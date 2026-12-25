package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFormatDelegateResultsIndent(t *testing.T) {
	results := []ChildResultLite{
		{Status: "ok", Summary: "found <2> files & more", ToolCalls: 3, DurationS: 1.239},
		{Status: "error", Error: "the child was cancelled"},
	}
	want := `{
  "results": [
    {
      "task": 1,
      "status": "ok",
      "summary": "found <2> files & more",
      "tool_calls": 3,
      "duration_s": 1.24
    },
    {
      "task": 2,
      "status": "error",
      "summary": "",
      "tool_calls": 0,
      "duration_s": 0,
      "error": "the child was cancelled"
    }
  ]
}`
	got := FormatDelegateResultsIndent(results)
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	// The two forms hold the same JSON value.
	var a, b any
	if err := json.Unmarshal([]byte(got), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(FormatDelegateResults(results)), &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("%v != %v", a, b)
	}
}

// slowRunner is a ChildRunner that sleeps for d in each child. It records the specs, the
// highest number of children that ran at the same time, and the tool starts in script.
type slowRunner struct {
	d time.Duration
	// script holds the tool starts that each child reports, by child name.
	script map[string][][2]string

	mu        sync.Mutex
	active    int
	maxActive int
	specs     []ChildSpecLite
}

func (r *slowRunner) RunChild(ctx context.Context, spec ChildSpecLite) ChildResultLite {
	r.mu.Lock()
	r.active++
	r.maxActive = max(r.maxActive, r.active)
	r.specs = append(r.specs, spec)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.active--
		r.mu.Unlock()
	}()
	for _, ts := range r.script[spec.Name] {
		if spec.OnToolStart != nil {
			spec.OnToolStart(ts[0], ts[1])
		}
		if spec.OnToolEnd != nil {
			spec.OnToolEnd(ts[0])
		}
	}
	select {
	case <-time.After(r.d):
		return ChildResultLite{Status: "ok", Summary: "did " + spec.Goal, ToolCalls: 2, DurationS: r.d.Seconds()}
	case <-ctx.Done():
		return ChildResultLite{Status: "cancelled", Error: "the child was cancelled"}
	}
}

// specByGoal returns the recorded spec with the goal.
func (r *slowRunner) specByGoal(goal string) ChildSpecLite {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.specs {
		if s.Goal == goal {
			return s
		}
	}
	return ChildSpecLite{}
}

// envDepth returns an Env of a run at depth d.
func envDepth(d int) *Env {
	return &Env{SessionID: "s1", SessionKey: "cli:test", Depth: d}
}

func TestDepthAndChildNameAreFields(t *testing.T) {
	if got := delegateDepth(&Env{Depth: 2}); got != 2 {
		t.Fatalf("depth = %d, want 2", got)
	}
	if got := childName(&Env{ChildName: "1/3"}); got != "1/3" {
		t.Fatalf("child name = %q, want 1/3", got)
	}
	if delegateDepth(nil) != 0 || childName(nil) != "" {
		t.Fatal("a nil env must give the zero values")
	}
}

func TestSetTurnToolsMakesTheState(t *testing.T) {
	e := &Env{}
	sets := map[string]bool{"file": true}
	names := map[string]bool{"read_file": true}
	SetTurnTools(e, sets, names)
	if e.Session == nil || e.Turn == nil {
		t.Fatal("SetTurnTools must make the session state and the turn state")
	}
	gs, gn := TurnTools(e)
	if !gs["file"] || !gn["read_file"] || len(gs) != 1 || len(gn) != 1 {
		t.Fatalf("TurnTools = %v, %v", gs, gn)
	}
}

func delegateTool(r ChildRunner) DelegateTool {
	return DelegateTool{Runner: r, MaxConcurrent: 5, MaxDepth: 1, MaxIterations: 50, TimeoutS: 600}
}

// delegateOut is the result JSON of a foreground call.
type delegateOut struct {
	Results []struct {
		Task      int     `json:"task"`
		Status    string  `json:"status"`
		Summary   string  `json:"summary"`
		ToolCalls int     `json:"tool_calls"`
		DurationS float64 `json:"duration_s"`
		Error     string  `json:"error"`
	} `json:"results"`
}

func parseDelegate(t *testing.T, out string) delegateOut {
	t.Helper()
	var d delegateOut
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	return d
}

func TestBatchOf5RunsInParallel(t *testing.T) {
	r := &slowRunner{d: 200 * time.Millisecond}
	start := time.Now()
	out := runToolEnv(t, delegateTool(r),
		`{"tasks":[{"goal":"a"},{"goal":"b"},{"goal":"c"},{"goal":"d"},{"goal":"e"}]}`, envDepth(0))
	if time.Since(start) > 400*time.Millisecond || strings.Count(out, `"status":"ok"`) != 5 || r.maxActive != 5 {
		t.Fatal(time.Since(start), r.maxActive, out)
	}
	d := parseDelegate(t, out)
	for i, res := range d.Results {
		if res.Task != i+1 || res.Summary != "did "+string(rune('a'+i)) || res.ToolCalls != 2 {
			t.Fatalf("the results keep the task order: %+v", d.Results)
		}
	}
	if s := r.specByGoal("c"); s.Name != "3/5" || s.Depth != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestBatchConcurrencyLimit(t *testing.T) {
	r := &slowRunner{d: 50 * time.Millisecond}
	tool := delegateTool(r)
	tool.MaxConcurrent = 2
	out := runToolEnv(t, tool, `{"tasks":[{"goal":"a"},{"goal":"b"}]}`, envDepth(0))
	if strings.Count(out, `"status":"ok"`) != 2 || r.maxActive > 2 {
		t.Fatal(out)
	}
}

func TestBatchOf6IsErrorStatingLimit(t *testing.T) {
	out := runToolEnvErr(t, DelegateTool{Runner: &slowRunner{}, MaxConcurrent: 5},
		`{"tasks":[{"goal":"1"},{"goal":"2"},{"goal":"3"},{"goal":"4"},{"goal":"5"},{"goal":"6"}]}`, envDepth(0))
	if !strings.Contains(out, "max 5 tasks per call (delegation.max_concurrent_children)") {
		t.Fatal(out)
	}
}

func TestDepthLimit(t *testing.T) {
	r := &slowRunner{}
	out := runToolEnvErr(t, delegateTool(r), `{"goal":"x"}`, envDepth(1))
	if !strings.Contains(out, "Delegation depth limit reached (depth=1, max_spawn_depth=1)") || len(r.specs) != 0 {
		t.Fatal(out)
	}
	tool := delegateTool(r)
	tool.MaxDepth = 2
	runToolEnv(t, tool, `{"goal":"x"}`, envDepth(1))
	if s := r.specByGoal("x"); s.Depth != 1 {
		t.Fatalf("the child gets the depth of the parent run: %+v", s)
	}
}

func TestSingleGoalShape(t *testing.T) {
	r := &slowRunner{}
	env := envDepth(0)
	out := runToolEnv(t, delegateTool(r), `{"goal":"x","context":"ctx","toolsets":["web"],"role":"orchestrator"}`, env)
	d := parseDelegate(t, out)
	if len(d.Results) != 1 || d.Results[0].Task != 1 || d.Results[0].Status != "ok" || d.Results[0].Summary != "did x" {
		t.Fatal(out)
	}
	s := r.specByGoal("x")
	if s.Name != "1/1" || s.Context != "ctx" || !slices.Equal(s.Toolsets, []string{"web"}) || s.Role != "orchestrator" || s.ParentEnv != env {
		t.Fatalf("%+v", s)
	}
}

func TestTaskRoleOverridesTopRole(t *testing.T) {
	r := &slowRunner{}
	runToolEnv(t, delegateTool(r), `{"role":"orchestrator","tasks":[{"goal":"a"},{"goal":"b","role":"leaf"},{"goal":"c","role":"boss"}]}`, envDepth(0))
	if r.specByGoal("a").Role != "orchestrator" || r.specByGoal("b").Role != "leaf" || r.specByGoal("c").Role != "leaf" {
		t.Fatal(r.specs)
	}
}

func TestDelegateBadArguments(t *testing.T) {
	r := &slowRunner{}
	cases := map[string]string{
		`{}`:                                   "Provide either 'goal' (single task) or 'tasks' (batch)",
		`{"goal":"  "}`:                        "Provide either 'goal' (single task) or 'tasks' (batch)",
		`{"tasks":[{"goal":"a"},{"goal":""}]}`: "Task 2 is missing a 'goal'",
	}
	for args, want := range cases {
		if out := runToolEnvErr(t, delegateTool(r), args, envDepth(0)); !strings.Contains(out, want) {
			t.Errorf("%s: %s", args, out)
		}
	}
	if out := runToolEnvErr(t, DelegateTool{}, `{"goal":"x"}`, envDepth(0)); !strings.Contains(out, "not configured") {
		t.Fatal(out)
	}
}

func TestProgressLinesPrefixed(t *testing.T) {
	r := &slowRunner{script: map[string][][2]string{
		"2/3": {{"browser_navigate", "https://example.com"}},
		"3/3": {{"terminal", ""}},
	}}
	env := envDepth(0)
	var mu sync.Mutex
	var lines []string
	env.Progress = func(batch uint64, child, tool, preview string) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf("%d|%s|%s|%s", batch, child, tool, preview))
		mu.Unlock()
	}
	runToolEnv(t, delegateTool(r), `{"tasks":[{"goal":"a"},{"goal":"b"},{"goal":"c"}]}`, env)
	if r.specs[0].Batch == 0 {
		t.Fatal("the batch number must be above 0")
	}
	b := strconv.FormatUint(r.specs[0].Batch, 10)
	slices.Sort(lines)
	want := []string{b + "|2/3|browser_navigate|https://example.com", b + "|3/3|terminal|"}
	if !slices.Equal(lines, want) {
		t.Fatalf("%q", lines)
	}
}

// batchesOf returns the Batch of each spec that r recorded, and clears the record.
func batchesOf(r *slowRunner) []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []uint64
	for _, s := range r.specs {
		out = append(out, s.Batch)
	}
	r.specs = nil
	return out
}

// Two batches in one status bubble both name their children 1/n, 2/n, and so on. The batch
// number keeps their lines apart.
func TestForegroundBatchNumbers(t *testing.T) {
	r := &slowRunner{}
	runToolEnv(t, delegateTool(r), `{"tasks":[{"goal":"a"},{"goal":"b"}]}`, envDepth(0))
	first := batchesOf(r)
	runToolEnv(t, delegateTool(r), `{"tasks":[{"goal":"c"},{"goal":"d"}]}`, envDepth(0))
	second := batchesOf(r)
	if len(first) != 2 || first[0] != first[1] || first[0] == 0 {
		t.Fatalf("all children of one call share one number above 0: %v", first)
	}
	if len(second) != 2 || second[0] != second[1] || second[0] <= first[0] {
		t.Fatalf("the next call takes a higher number: %v, then %v", first, second)
	}
}

// childTimes records the ChildTime calls of an env and the calls of their stops.
type childTimes struct {
	mu      sync.Mutex
	starts  []string // "batch|child|tool" of each call, in start order
	stopped []int    // the index in starts of each stopped call, in stop order
}

func (c *childTimes) fn(batch uint64, child, tool string) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := len(c.starts)
	c.starts = append(c.starts, fmt.Sprintf("%d|%s|%s", batch, child, tool))
	return func() {
		c.mu.Lock()
		c.stopped = append(c.stopped, i)
		c.mu.Unlock()
	}
}

func (c *childTimes) get() ([]string, []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.starts), slices.Clone(c.stopped)
}

// TestForegroundChildToolTime checks that each tool call of a foreground child gets the
// time entry, except a tool with TimerNone, also with no progress function.
func TestForegroundChildToolTime(t *testing.T) {
	r := &slowRunner{script: map[string][][2]string{
		"1/2": {{"terminal", "make"}, {"read_file", "a"}},
		"2/2": {{"web_search", "b"}, {"request_secret", "K"}, {"clarify", "q"}},
	}}
	env := envDepth(0)
	ct := &childTimes{}
	env.ChildTime = ct.fn
	runToolEnv(t, delegateTool(r), `{"tasks":[{"goal":"a"},{"goal":"b"}]}`, env)
	b := strconv.FormatUint(r.specs[0].Batch, 10)
	starts, stopped := ct.get()
	slices.Sort(starts) // the two children run at the same time
	want := []string{b + "|1/2|read_file", b + "|1/2|terminal", b + "|2/2|web_search"}
	if !slices.Equal(starts, want) || len(stopped) != 3 {
		t.Fatalf("starts %q, stopped %v, want %q and 3 stops", starts, stopped, want)
	}
}

// TestForegroundChildOneStopForEachCall checks a parallel round of a child: the end of a
// call stops the oldest running call of that tool only.
func TestForegroundChildOneStopForEachCall(t *testing.T) {
	ct := &childTimes{}
	var batch uint64
	runner := fakeRunnerFunc(func(_ context.Context, spec ChildSpecLite) ChildResultLite {
		batch = spec.Batch
		spec.OnToolStart("web_search", "a")
		spec.OnToolStart("web_search", "b")
		spec.OnToolStart("read_file", "c")
		spec.OnToolEnd("web_search")
		if _, stopped := ct.get(); !slices.Equal(stopped, []int{0}) {
			t.Errorf("stopped %v after the first end, want [0]", stopped)
		}
		spec.OnToolEnd("read_file")
		spec.OnToolEnd("web_search")
		return ChildResultLite{Status: "ok"}
	})
	env := envDepth(0)
	env.ChildTime = ct.fn
	dispatch(t, DelegateTool{Runner: runner, MaxConcurrent: 5, MaxDepth: 1}, `{"goal":"x"}`, env)
	b := strconv.FormatUint(batch, 10)
	starts, stopped := ct.get()
	want := []string{b + "|1/1|web_search", b + "|1/1|web_search", b + "|1/1|read_file"}
	if !slices.Equal(starts, want) || !slices.Equal(stopped, []int{0, 2, 1}) {
		t.Fatalf("starts %q, stopped %v, want %q and [0 2 1]", starts, stopped, want)
	}
}

// TestForegroundChildTimeStopsAtTheEnd checks that a child that ends during two calls
// stops both time entries.
func TestForegroundChildTimeStopsAtTheEnd(t *testing.T) {
	runner := fakeRunnerFunc(func(_ context.Context, spec ChildSpecLite) ChildResultLite {
		spec.OnToolStart("terminal", "make") // the child ends before the end of the calls
		spec.OnToolStart("web_search", "q")
		return ChildResultLite{Status: "cancelled", Error: "the child was cancelled"}
	})
	env := envDepth(0)
	ct := &childTimes{}
	env.ChildTime = ct.fn
	dispatch(t, DelegateTool{Runner: runner, MaxConcurrent: 5, MaxDepth: 1}, `{"goal":"x"}`, env)
	if starts, stopped := ct.get(); len(starts) != 2 || len(stopped) != 2 {
		t.Fatalf("starts %q, stopped %v, want 2 and 2", starts, stopped)
	}
}

func TestBackgroundChildGetsNoTime(t *testing.T) {
	r, bg := &slowRunner{}, &fakeStarter{}
	tool := delegateTool(r)
	tool.Background = bg
	env := envDepth(0)
	ct := &childTimes{}
	env.ChildTime = ct.fn
	runToolEnv(t, tool, `{"tasks":[{"goal":"a"}],"background":true}`, env)
	for _, s := range bg.specs {
		if s.OnToolStart != nil || s.OnToolEnd != nil {
			t.Fatalf("a background child must get no hooks: %+v", s)
		}
	}
	if starts, _ := ct.get(); len(starts) != 0 {
		t.Fatalf("starts %q, want none", starts)
	}
}

func TestStopCancelsEveryChild(t *testing.T) {
	r := &slowRunner{d: time.Minute}
	cctx, cancel := context.WithCancel(ctx)
	time.AfterFunc(50*time.Millisecond, cancel)
	reg := NewRegistry()
	reg.Register(delegateTool(r))
	res := reg.Dispatch(cctx, "delegate_task", json.RawMessage(`{"tasks":[{"goal":"a"},{"goal":"b"}]}`), envDepth(0), vis("delegate_task"))
	if strings.Count(res.Text, `"status":"cancelled"`) != 2 {
		t.Fatal(res.Text)
	}
}

func TestDescriptionStatesLimits(t *testing.T) {
	s := DelegateTool{MaxConcurrent: 5, MaxDepth: 1, MaxIterations: 50, TimeoutS: 600}.Schema()
	for _, want := range []string{"up to 5", "max_spawn_depth=1", "50 tool rounds", "600 s"} {
		if !strings.Contains(s.Description, want) {
			t.Errorf("the description lacks %q: %s", want, s.Description)
		}
	}
	if !json.Valid(s.Parameters) || !strings.Contains(string(s.Parameters), "up to 5") {
		t.Fatal(string(s.Parameters))
	}
	tool := DelegateTool{}
	if tool.Name() != "delegate_task" || tool.Toolset() != SetDelegation || tool.ParallelSafe() {
		t.Fatal("name, toolset, or parallel flag")
	}
}

func TestTurnToolsRoundTrip(t *testing.T) {
	env := &Env{}
	if sets, names := TurnTools(env); sets != nil || names != nil {
		t.Fatal("no turn tools yet")
	}
	SetTurnTools(env, map[string]bool{"web": true}, map[string]bool{"web_fetch": true})
	sets, names := TurnTools(env)
	if !sets["web"] || !names["web_fetch"] {
		t.Fatal(sets, names)
	}
}

// fakeStarter is a BackgroundStarter that records the specs.
type fakeStarter struct {
	env   *Env
	specs []ChildSpecLite
	err   error
}

func (f *fakeStarter) StartBackground(_ context.Context, env *Env, specs []ChildSpecLite) (string, error) {
	f.env, f.specs = env, specs
	return "bg_1", f.err
}

func TestDelegateBackgroundFlagReturnsBatchID(t *testing.T) {
	r, bg := &slowRunner{}, &fakeStarter{}
	tool := delegateTool(r)
	tool.Background = bg
	env := envDepth(0)
	out := runToolEnv(t, tool, `{"tasks":[{"goal":"a"},{"goal":"b"},{"goal":"c"}],"background":true}`, env)
	if out != `{"batch_id":"bg_1","children":["1/3","2/3","3/3"]}` {
		t.Fatal(out)
	}
	if len(r.specs) != 0 || bg.env != env || len(bg.specs) != 3 || bg.specs[1].Goal != "b" {
		t.Fatal("the starter runs the children, not the foreground runner")
	}
	out = runToolEnv(t, tool, `{"goal":"x","background":true}`, env)
	if out != `{"batch_id":"bg_1","children":["1/1"]}` {
		t.Fatal(out)
	}
}

func TestDelegateBackgroundErrors(t *testing.T) {
	tool := delegateTool(&slowRunner{})
	if out := runToolEnvErr(t, tool, `{"goal":"x","background":true}`, envDepth(0)); !strings.Contains(out, "not available") {
		t.Fatal(out)
	}
	tool.Background = &fakeStarter{}
	if out := runToolEnvErr(t, tool, `{"goal":"x","background":true}`, &Env{}); !strings.Contains(out, "needs a session key") {
		t.Fatal(out)
	}
	cronEnv := envDepth(0)
	cronEnv.Kind = "cron"
	if out := runToolEnvErr(t, tool, `{"goal":"x","background":true}`, cronEnv); !strings.Contains(out, "not available in a cron job") {
		t.Fatal(out)
	}
	// An orchestrator child of a cron run also ends before a background batch.
	cronChild := envDepth(0)
	cronChild.Kind, cronChild.RootKind = "subagent", "cron"
	if out := runToolEnvErr(t, tool, `{"goal":"x","background":true}`, cronChild); !strings.Contains(out, "not available in a cron job") {
		t.Fatal(out)
	}
	tool.Background = &fakeStarter{err: errors.New("db closed")}
	if out := runToolEnvErr(t, tool, `{"goal":"x","background":true}`, envDepth(0)); !strings.Contains(out, "db closed") {
		t.Fatal(out)
	}
	if out := runToolEnvErr(t, tool, `{"tasks":[{"goal":"1"},{"goal":"2"},{"goal":"3"},{"goal":"4"},{"goal":"5"},{"goal":"6"}],"background":true}`, envDepth(0)); !strings.Contains(out, "max 5 tasks") {
		t.Fatal("background batches have the same limit:", out)
	}
}

func TestDelegateTextNamesACPDelegate(t *testing.T) {
	want := "- Subagents CANNOT call: delegate_task (unless role='orchestrator'), clarify, memory, " +
		"execute_code, cronjob, acp_delegate, request_secret.\n"
	if d := (DelegateTool{}).Schema().Description; !strings.Contains(d, want) {
		t.Fatal(d)
	}
}

type fakeRunnerFunc func(context.Context, ChildSpecLite) ChildResultLite

func (f fakeRunnerFunc) RunChild(ctx context.Context, spec ChildSpecLite) ChildResultLite {
	return f(ctx, spec)
}

func TestDelegateToolTextNamesTheResultFile(t *testing.T) {
	desc := DelegateTool{}.Schema().Description
	for _, want := range []string{
		"a message '[Background delegation <batch_id> finished]' with the results arrives as a new user turn.",
		"A second line 'Result file (kept <n> days): <path>' names a file with the same results as indented JSON.",
		"read_file cuts a line at 2000 characters, so it can cut a long summary.",
		"When the file is gone, use the JSON of this message, or run the tasks again. Do not read state.db.",
		"/stop cancels the running background children.",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("the tool text has no %q", want)
		}
	}
}

func TestDelegateAddsChildSources(t *testing.T) {
	runner := fakeRunnerFunc(func(context.Context, ChildSpecLite) ChildResultLite {
		return ChildResultLite{Status: "ok", Summary: "s", Outside: OutsideFacts{Sources: []string{"web_fetch"}, Hosts: []string{"x.io"}}}
	})
	tool := DelegateTool{Runner: runner}
	env := &Env{SessionID: "p", SessionKey: "cli:t"}
	out, err := tool.Run(context.Background(), json.RawMessage(`{"goal":"x"}`), env)
	if err != nil || strings.Contains(out, "Outside") || strings.Contains(out, "web_fetch") {
		t.Fatalf("%q %v", out, err)
	}
	if f := Outside(env); !reflect.DeepEqual(f.Sources, []string{"web_fetch"}) || !reflect.DeepEqual(f.Hosts, []string{"x.io"}) {
		t.Fatalf("%+v", f)
	}
}
