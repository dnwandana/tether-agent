package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// specs returns n child specs with the goals g1 to gn.
func specs(n int) []ChildSpec {
	out := make([]ChildSpec, n)
	for i := range out {
		out[i] = ChildSpec{Goal: fmt.Sprintf("g%d", i+1), Name: fmt.Sprintf("%d/%d", i+1, n)}
	}
	return out
}

// slowRun returns a child run that takes d, or ends with ChildCancelled when ctx ends.
func slowRun(d time.Duration) func(context.Context, ChildSpec) ChildResult {
	return func(c context.Context, s ChildSpec) ChildResult {
		select {
		case <-time.After(d):
			return ChildResult{Status: ChildOK, Summary: "did " + s.Goal, ToolCalls: 1, DurationS: d.Seconds()}
		case <-c.Done():
			return ChildResult{Status: ChildCancelled, Error: "the child was cancelled"}
		}
	}
}

// sessionsFor returns a session row for key. The source is the part before the first colon.
func sessionsFor(key string) sessions.Session {
	src, _, _ := strings.Cut(key, ":")
	return sessions.Session{Key: key, Source: src}
}

// insertRunningBatch writes a background batch row with status running.
func insertRunningBatch(t *testing.T, d *db.DB, id, key string) {
	t.Helper()
	_, err := d.ExecContext(ctx, `INSERT INTO delegation_batches (id, parent_session_key, parent_session_id, background, status, tasks, created_at)
		VALUES (?, ?, 's0', 1, 'running', '[]', 1)`, id, key)
	if err != nil {
		t.Fatal(err)
	}
}

// batchRow returns the status and the results of a batch row.
func batchRow(t *testing.T, d *db.DB, id string) (status, results string) {
	t.Helper()
	var res *string
	if err := d.QueryRowContext(ctx, `SELECT status, results FROM delegation_batches WHERE id = ?`, id).Scan(&status, &res); err != nil {
		t.Fatal(err)
	}
	if res != nil {
		results = *res
	}
	return status, results
}

// enqueued records the Enqueue calls of a Batches.
type enqueued struct {
	mu     sync.Mutex
	got    []string
	owners []bool
	facts  []tools.OutsideFacts
}

func (e *enqueued) fn(_ context.Context, k, txt string, owner bool, outside tools.OutsideFacts) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.got = append(e.got, k+"|"+txt)
	e.owners = append(e.owners, owner)
	e.facts = append(e.facts, outside)
	return nil
}

func (e *enqueued) factList() []tools.OutsideFacts {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]tools.OutsideFacts(nil), e.facts...)
}

func (e *enqueued) ownerList() []bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]bool(nil), e.owners...)
}

func (e *enqueued) list() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.got...)
}

func TestBackgroundReturnsImmediatelyThenEnqueues(t *testing.T) {
	d := openTestDB(t)
	q := &enqueued{}
	b := &Batches{DB: d, Enqueue: q.fn}
	id, err := b.Start(ctx, "telegram:dm:1", "s1", specs(3), slowRun(100*time.Millisecond))
	if err != nil || id == "" || len(q.list()) != 0 {
		t.Fatal("must return before children finish", id, err)
	}
	if st, _ := batchRow(t, d, id); st != "running" {
		t.Fatal("the row is written before the children start:", st)
	}
	waitUntil(t, func() bool { return len(q.list()) == 1 })
	key, txt, _ := strings.Cut(q.list()[0], "|")
	if key != "telegram:dm:1" || !strings.HasPrefix(txt, "[Background delegation "+id+" finished]\n") {
		t.Fatal(key, txt)
	}
	if strings.Count(txt, `"status":"ok"`) != 3 || !strings.Contains(txt, `"summary":"did g2"`) {
		t.Fatal(txt)
	}
	st, results := batchRow(t, d, id)
	if st != "done" || !json.Valid([]byte(results)) || !strings.Contains(results, "did g3") {
		t.Fatal(st, results)
	}
}

func TestBackgroundSurvivesTheEndOfTheTurn(t *testing.T) {
	q := &enqueued{}
	b := &Batches{DB: openTestDB(t), Enqueue: q.fn}
	turnCtx, endTurn := context.WithCancel(ctx)
	if _, err := b.Start(turnCtx, "k", "s1", specs(1), slowRun(100*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	endTurn()
	waitUntil(t, func() bool { return len(q.list()) == 1 })
	if !strings.Contains(q.list()[0], `"status":"ok"`) {
		t.Fatal(q.list())
	}
}

func TestCancelKeyStopsBackgroundChildren(t *testing.T) {
	d := openTestDB(t)
	q := &enqueued{}
	b := &Batches{DB: d, Enqueue: q.fn}
	id, err := b.Start(ctx, "telegram:dm:1", "s1", specs(2), slowRun(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := b.Start(ctx, "telegram:dm:2", "s2", specs(1), slowRun(300*time.Millisecond))
	b.CancelKey("telegram:dm:1")
	waitUntil(t, func() bool { return len(q.list()) == 2 })
	got := q.list()
	if !strings.HasPrefix(got[0], "telegram:dm:1|[Background delegation "+id+" finished]") || strings.Count(got[0], `"status":"cancelled"`) != 2 {
		t.Fatal("the turn is still enqueued with the cancelled results:", got)
	}
	if !strings.Contains(got[1], other) || !strings.Contains(got[1], `"status":"ok"`) {
		t.Fatal("another key is not cancelled:", got)
	}
	if st, _ := batchRow(t, d, id); st != "cancelled" {
		t.Fatal(st)
	}
}

func TestRecoverLostAfterRestart(t *testing.T) {
	d := openTestDB(t)
	insertRunningBatch(t, d, "b1", "telegram:dm:1")
	q := &enqueued{}
	b := &Batches{DB: d, Enqueue: q.fn}
	if err := b.RecoverLost(ctx); err != nil {
		t.Fatal(err)
	}
	got := q.list()
	if len(got) != 1 || got[0] != "telegram:dm:1|[Background delegation b1 was lost in a restart]" {
		t.Fatal(got)
	}
	if st, _ := batchRow(t, d, "b1"); st != "lost" {
		t.Fatal(st)
	}
	b.RecoverLost(ctx)
	if len(q.list()) != 1 {
		t.Fatal("a lost batch is reported one time")
	}
}

func TestRecoverLostKeepsOwnAndForeignBatches(t *testing.T) {
	d := openTestDB(t)
	insertRunningBatch(t, d, "cli1", "cli:user")
	q := &enqueued{}
	b := &Batches{DB: d, Enqueue: q.fn, Owns: func(key string) bool { return !strings.HasPrefix(key, "cli:") }}
	live, _ := b.Start(ctx, "telegram:dm:1", "s1", specs(1), slowRun(time.Minute))
	defer b.CancelKey("telegram:dm:1")
	if err := b.RecoverLost(ctx); err != nil {
		t.Fatal(err)
	}
	if len(q.list()) != 0 {
		t.Fatal(q.list())
	}
	if st, _ := batchRow(t, d, "cli1"); st != "running" {
		t.Fatal("a batch of another process stays running:", st)
	}
	if st, _ := batchRow(t, d, live); st != "running" {
		t.Fatal("a batch of this process is not lost:", st)
	}
}

// delegatorAgent returns an agent with delegate_task over a Delegator, and a parent session.
func delegatorAgent(t *testing.T, fp *fakeProv, ts ...tools.Tool) (*Agent, *Delegator) {
	t.Helper()
	a, _ := newAgent(t, fp, ts...)
	dl := &Delegator{Agent: a, Batches: &Batches{DB: a.DB}}
	a.Tools.Register(tools.DelegateTool{Runner: dl, Background: dl})
	return a, dl
}

func TestDelegatorRunsChildWithTurnToolsets(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "web_x", `{"q":"go"}`)), text("child done"))
	a, dl := delegatorAgent(t, fp, echoTool{}, newNamed("web_x", tools.SetWeb))
	parent, _ := a.Store.Create(ctx, sessionsFor("telegram:dm:1"))
	env := &tools.Env{SessionID: parent.ID, SessionKey: parent.Key}
	tools.SetTurnTools(env, tools.Resolve([]string{tools.SetWeb}, nil, nil), nil)
	var starts []string
	r := dl.RunChild(ctx, tools.ChildSpecLite{Goal: "x", Name: "1/1", ParentEnv: env,
		OnToolStart: func(name, preview string) { starts = append(starts, name+":"+preview) }})
	if r.Status != "ok" || r.Summary != "child done" || r.ToolCalls != 1 {
		t.Fatalf("%+v", r)
	}
	if names := schemaNames(fp.requests[0]); names["echo"] || !names["web_x"] || names["delegate_task"] {
		t.Fatal("the child gets the toolsets of the parent turn:", names)
	}
	if len(starts) != 1 || starts[0] != "web_x:go" {
		t.Fatal(starts)
	}
}

func TestDelegatorChildToolEnd(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "web_x", `{"q":"go"}`)), text("child done"))
	a, dl := delegatorAgent(t, fp, echoTool{}, newNamed("web_x", tools.SetWeb))
	parent, _ := a.Store.Create(ctx, sessionsFor("telegram:dm:1"))
	env := &tools.Env{SessionID: parent.ID, SessionKey: parent.Key}
	tools.SetTurnTools(env, tools.Resolve([]string{tools.SetWeb}, nil, nil), nil)
	var ends []string
	r := dl.RunChild(ctx, tools.ChildSpecLite{Goal: "x", Name: "1/1", ParentEnv: env,
		OnToolEnd: func(name string) { ends = append(ends, name) }})
	if r.Status != "ok" || !slices.Equal(ends, []string{"web_x"}) {
		t.Fatalf("%+v, ends %q", r, ends)
	}
}

func TestStartBackgroundClearsChildTime(t *testing.T) {
	a, dl := delegatorAgent(t, scripted())
	var mu sync.Mutex
	var got []ChildSpec
	dl.runChild = func(_ context.Context, s ChildSpec) ChildResult {
		mu.Lock()
		got = append(got, s)
		mu.Unlock()
		return ChildResult{Status: ChildOK, Summary: "ok"}
	}
	q := &enqueued{}
	dl.Batches.Enqueue = q.fn
	parent, _ := a.Store.Create(ctx, sessionsFor("telegram:dm:1"))
	env := &tools.Env{SessionID: parent.ID, SessionKey: parent.Key,
		ChildTime: func(uint64, string, string) func() { t.Error("no child time after the turn"); return func() {} }}
	tools.SetTurnTools(env, all(), nil)
	spec := tools.ChildSpecLite{Goal: "x", Name: "1/1", ParentEnv: env,
		OnToolStart: func(string, string) {}, OnToolEnd: func(string) {}}
	if _, err := dl.StartBackground(ctx, env, []tools.ChildSpecLite{spec}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return len(q.list()) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0].Sink != nil || got[0].ParentEnv.ChildTime != nil || got[0].ParentEnv.Progress != nil {
		t.Fatalf("a background child must get no sink, no progress, and no child time: %+v", got)
	}
}

func TestDelegatorNoParentSession(t *testing.T) {
	a, dl := delegatorAgent(t, scripted())
	_ = a
	r := dl.RunChild(ctx, tools.ChildSpecLite{Goal: "x", ParentEnv: &tools.Env{SessionID: "missing"}})
	if r.Status != ChildError || !strings.Contains(r.Error, "parent session") {
		t.Fatalf("%+v", r)
	}
}

func TestDelegateTaskEndToEnd(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "delegate_task", `{"goal":"find x"}`)), text("child found x"), text("final"))
	a, _ := delegatorAgent(t, fp, echoTool{})
	sess, _ := a.Store.Create(ctx, sessionsFor("cli:user"))
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}, System: "SYS"})
	if err != nil || res.Final != "final" {
		t.Fatal(res, err)
	}
	out := lastToolContent(fp.requests[2])
	if !strings.Contains(out, `"summary":"child found x"`) || !strings.Contains(out, `"status":"ok"`) {
		t.Fatal(out)
	}
	if fp.requests[1].Messages[0].Content != "find x" || schemaNames(fp.requests[1])["delegate_task"] {
		t.Fatal("the child has a fresh conversation without delegate_task")
	}
}

func TestDelegatorBackgroundEnqueuesResults(t *testing.T) {
	fp := scripted(text("child done"))
	a, dl := delegatorAgent(t, fp, echoTool{})
	q := &enqueued{}
	dl.Batches.Enqueue = q.fn
	parent, _ := a.Store.Create(ctx, sessionsFor("telegram:dm:1"))
	env := &tools.Env{SessionID: parent.ID, SessionKey: parent.Key, Progress: func(uint64, string, string, string) { t.Error("no progress after the turn") }}
	tools.SetTurnTools(env, all(), nil)
	id, err := dl.StartBackground(ctx, env, []tools.ChildSpecLite{{Goal: "x", Name: "1/1", ParentEnv: env}})
	if err != nil || id == "" {
		t.Fatal(id, err)
	}
	waitUntil(t, func() bool { return len(q.list()) == 1 })
	if got := q.list()[0]; !strings.HasPrefix(got, "telegram:dm:1|[Background delegation "+id+" finished]") || !strings.Contains(got, "child done") {
		t.Fatal(got)
	}
}

func TestDelegatorSharesTheLimit(t *testing.T) {
	a, dl := delegatorAgent(t, scripted())
	a.Cfg.Delegation.MaxConcurrentChildren = 2
	var mu sync.Mutex
	active, peak := 0, 0
	dl.runChild = func(c context.Context, s ChildSpec) ChildResult {
		mu.Lock()
		active++
		peak = max(peak, active)
		mu.Unlock()
		defer func() { mu.Lock(); active--; mu.Unlock() }()
		return slowRun(100*time.Millisecond)(c, s)
	}
	q := &enqueued{}
	dl.Batches.Enqueue = q.fn
	parent, _ := a.Store.Create(ctx, sessionsFor("telegram:dm:1"))
	env := &tools.Env{SessionID: parent.ID, SessionKey: parent.Key}
	bg := []tools.ChildSpecLite{{Goal: "a", ParentEnv: env}, {Goal: "b", ParentEnv: env}, {Goal: "c", ParentEnv: env}}
	if _, err := dl.StartBackground(ctx, env, bg); err != nil {
		t.Fatal(err)
	}
	if r := dl.RunChild(ctx, tools.ChildSpecLite{Goal: "d", ParentEnv: env}); r.Status != ChildOK {
		t.Fatalf("%+v", r)
	}
	waitUntil(t, func() bool { return len(q.list()) == 1 })
	if peak != 2 {
		t.Fatal("background and foreground children share max_concurrent_children:", peak)
	}
}

func TestHiddenInChildren(t *testing.T) {
	if !slices.Contains(ChildBlockedTools, tools.ExecuteCodeTool{}.Name()) || !slices.Contains(ChildBlockedTools, tools.DelegateTool{}.Name()) {
		t.Fatal("a child never sees execute_code, and a leaf never sees delegate_task")
	}
}

func TestBatchesCtxEndStopsBatchesForRecoverLost(t *testing.T) {
	d := openTestDB(t)
	q := &enqueued{}
	base, shutdown := context.WithCancel(ctx)
	b := &Batches{DB: d, Enqueue: q.fn, Ctx: base}
	type key struct{}
	turnCtx := context.WithValue(ctx, key{}, "v")
	var (
		mu    sync.Mutex
		value any
	)
	id, err := b.Start(turnCtx, "telegram:dm:1", "s1", specs(2), func(c context.Context, s ChildSpec) ChildResult {
		mu.Lock()
		value = c.Value(key{})
		mu.Unlock()
		return slowRun(time.Minute)(c, s)
	})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return b.isRunning("telegram:dm:1", id) })
	shutdown()
	if !b.Wait(5 * time.Second) {
		t.Fatal("the children did not stop at the end of Batches.Ctx")
	}
	mu.Lock()
	defer mu.Unlock()
	if value != "v" {
		t.Fatal("the children lost the values of the turn context:", value)
	}
	if got := q.list(); len(got) != 0 {
		t.Fatal("a stopped process must not start a result turn:", got)
	}
	if st, _ := batchRow(t, d, id); st != BatchRunning {
		t.Fatal("the row must stay running, so that the next start reports it as lost:", st)
	}
	if _, err := b.Start(ctx, "k", "s1", specs(1), slowRun(0)); err == nil {
		t.Fatal("Start must refuse a batch after the end of Batches.Ctx")
	}
	next := &Batches{DB: d, Enqueue: q.fn}
	if err := next.RecoverLost(ctx); err != nil {
		t.Fatal(err)
	}
	if got := q.list(); len(got) != 1 || !strings.Contains(got[0], id+" was lost in a restart") {
		t.Fatal(got)
	}
}

// endsAfterFirstErr is a context whose Err is nil at the first call and
// context.Canceled after that. It ends between the two checks of Start.
type endsAfterFirstErr struct {
	context.Context
	calls atomic.Int32
}

func (c *endsAfterFirstErr) Err() error {
	if c.calls.Add(1) == 1 {
		return nil
	}
	return context.Canceled
}

func TestStartThatStopsLeavesNoBatchRow(t *testing.T) {
	d := openTestDB(t)
	q := &enqueued{}
	b := &Batches{DB: d, Enqueue: q.fn, Ctx: &endsAfterFirstErr{Context: ctx}}
	if id, err := b.Start(ctx, "telegram:dm:1", "s1", specs(1), slowRun(0)); err == nil {
		t.Fatal("Start must refuse a batch when Batches.Ctx ends during Start:", id)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM delegation_batches`).Scan(&n); err != nil || n != 0 {
		t.Fatal("a refused batch must leave no row:", n, err)
	}
	next := &Batches{DB: d, Enqueue: q.fn}
	if err := next.RecoverLost(ctx); err != nil {
		t.Fatal(err)
	}
	if got := q.list(); len(got) != 0 {
		t.Fatal("a refused batch must not be reported as lost:", got)
	}
}

func TestBatchesWaitHasABound(t *testing.T) {
	b := &Batches{DB: openTestDB(t), Enqueue: (&enqueued{}).fn}
	release := make(chan struct{})
	if _, err := b.Start(ctx, "k", "s1", specs(1), func(context.Context, ChildSpec) ChildResult {
		<-release
		return ChildResult{Status: ChildOK}
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if b.Wait(50 * time.Millisecond) {
		t.Fatal("Wait must return false while a child runs")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("Wait did not keep its bound")
	}
	close(release)
	if !b.Wait(5 * time.Second) {
		t.Fatal("Wait must return true after the children end")
	}
}

func TestBatchKeepsTheOwnerFlag(t *testing.T) {
	d := openTestDB(t)
	q := &enqueued{}
	b := &Batches{DB: d, Enqueue: q.fn}
	member := specs(1)
	member[0].ParentEnv = &tools.Env{Member: true}
	mid, err := b.Start(ctx, "telegram:group:-100:7", "s1", member, slowRun(0))
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return len(q.list()) == 1 })
	oid, err := b.Start(ctx, "telegram:dm:1", "s2", specs(1), slowRun(0))
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return len(q.list()) == 2 })
	if got := q.ownerList(); !slices.Equal(got, []bool{false, true}) {
		t.Fatal("the result of a member batch is a member turn:", got)
	}
	for id, want := range map[string]int{mid: 0, oid: 1} {
		var owner int
		if err := d.QueryRowContext(ctx, `SELECT owner FROM delegation_batches WHERE id = ?`, id).Scan(&owner); err != nil || owner != want {
			t.Fatal(id, owner, err)
		}
	}
}

func TestRecoverLostKeepsTheOwnerFlag(t *testing.T) {
	d := openTestDB(t)
	insertRunningBatch(t, d, "b1", "telegram:dm:1")
	insertRunningBatch(t, d, "b2", "telegram:group:-100:7")
	if _, err := d.ExecContext(ctx, `UPDATE delegation_batches SET owner = 0 WHERE id = 'b2'`); err != nil {
		t.Fatal(err)
	}
	q := &enqueued{}
	b := &Batches{DB: d, Enqueue: q.fn}
	if err := b.RecoverLost(ctx); err != nil {
		t.Fatal(err)
	}
	// The two rows have the same created_at, so the order is not fixed.
	got := map[string]bool{}
	owners := q.ownerList()
	for i, s := range q.list() {
		k, _, _ := strings.Cut(s, "|")
		got[k] = owners[i]
	}
	if len(got) != 2 || !got["telegram:dm:1"] || got["telegram:group:-100:7"] {
		t.Fatal("the lost note keeps the owner flag of the batch:", got)
	}
}

// List gives the background batches, newest first, with the raw JSON columns.
func TestBatchesList(t *testing.T) {
	d := openTestDB(t)
	insertRunningBatch(t, d, "b1", "dashboard:owner")
	if _, err := d.ExecContext(ctx, `INSERT INTO delegation_batches
		(id, parent_session_key, parent_session_id, background, status, tasks, results, created_at) VALUES
		('b2', 'telegram:dm:1', 's1', 1, 'done', '[{"name":"1/1","goal":"g1"}]', '[{"Status":"ok","Summary":"did g1"}]', 1763629200000),
		('f1', 'cli:local', 's2', 0, 'done', '[]', NULL, 5)`); err != nil {
		t.Fatal(err)
	}
	b := &Batches{DB: d}
	got, err := b.List(ctx, 10)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if got[0].ID != "b2" || got[0].Key != "telegram:dm:1" || got[0].Status != BatchDone ||
		string(got[0].Tasks) != `[{"name":"1/1","goal":"g1"}]` ||
		string(got[0].Results) != `[{"Status":"ok","Summary":"did g1"}]` ||
		!got[0].Created.Equal(time.UnixMilli(1763629200000)) {
		t.Fatalf("%+v", got[0])
	}
	if got[1].ID != "b1" || got[1].Status != BatchRunning || string(got[1].Tasks) != `[]` || got[1].Results != nil {
		t.Fatalf("%+v", got[1])
	}
	// The rows are closed: a second read and a write do not wait for the connection.
	if one, err := b.List(ctx, 1); err != nil || len(one) != 1 || one[0].ID != "b2" {
		t.Fatal(one, err)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM delegation_batches WHERE id = 'f1'`); err != nil {
		t.Fatal(err)
	}
	var none *Batches
	if l, err := none.List(ctx, 10); l != nil || err != nil {
		t.Fatal(l, err)
	}
}

func TestBatchesRunningAny(t *testing.T) {
	var none *Batches
	if n := none.RunningAny(); n != 0 {
		t.Fatalf("a nil Batches has %d running batches", n)
	}
	d := openTestDB(t)
	base, stop := context.WithCancel(ctx)
	defer stop()
	b := &Batches{DB: d, Enqueue: (&enqueued{}).fn, Ctx: base}
	if n := b.RunningAny(); n != 0 {
		t.Fatalf("got %d, want 0", n)
	}
	id1, err := b.Start(ctx, "telegram:dm:1", "s1", specs(1), slowRun(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	id2, err := b.Start(ctx, "telegram:dm:2", "s2", specs(1), slowRun(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return b.isRunning("telegram:dm:1", id1) && b.isRunning("telegram:dm:2", id2) })
	if n := b.RunningAny(); n != 2 {
		t.Fatalf("got %d running batches, want 2", n)
	}
	stop()
	waitUntil(t, func() bool { return b.RunningAny() == 0 })
}

func TestWaitTimeout(t *testing.T) {
	var wg sync.WaitGroup
	if !waitTimeout(&wg, time.Millisecond) {
		t.Fatal("an empty group returns true at once")
	}
	wg.Add(1)
	if waitTimeout(&wg, 10*time.Millisecond) {
		t.Fatal("a running member gives false at the timeout")
	}
	go func() { time.Sleep(5 * time.Millisecond); wg.Done() }()
	if !waitTimeout(&wg, time.Second) {
		t.Fatal("the end of the last member gives true")
	}
}

const statusKey = "telegram:dm:1"

// statusClock is a fake clock for the status timer of a batch. After records each wait.
// advance moves the time and ends the open waits.
type statusClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []statusWait
}

// statusWait is one open wait of After.
type statusWait struct {
	d  time.Duration
	ch chan time.Time
}

func newStatusClock() *statusClock {
	return &statusClock{now: time.Date(2026, 12, 15, 23, 47, 9, 0, time.UTC)}
}

func (c *statusClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *statusClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.waits = append(c.waits, statusWait{d: d, ch: ch})
	return ch
}

// open returns the number of open waits.
func (c *statusClock) open() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waits)
}

// advance waits until n waits are open, checks that each one waits d, moves the time by d,
// and ends the n waits.
func (c *statusClock) advance(t *testing.T, d time.Duration, n int) {
	t.Helper()
	waitUntil(t, func() bool { return c.open() >= n })
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.waits) != n {
		t.Fatalf("%d open waits, want %d", len(c.waits), n)
	}
	c.now = c.now.Add(d)
	for _, w := range c.waits {
		if w.d != d {
			t.Fatalf("a wait of %v, want %v", w.d, d)
		}
		w.ch <- c.now
	}
	c.waits = nil
}

// statusCalls records the ShowStatus calls of a Batches. Call i returns errs[i], or nil past
// the end of errs. A first send with no error gets the ref "m1", then "m2", and so on.
type statusCalls struct {
	mu    sync.Mutex
	errs  []error
	got   []BatchStatus
	left  []time.Duration // the time from the call to the deadline of its context
	sends int
}

func (s *statusCalls) fn(ctx context.Context, st BatchStatus) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := len(s.got)
	s.got = append(s.got, st)
	dl, _ := ctx.Deadline()
	s.left = append(s.left, time.Until(dl))
	if i < len(s.errs) && s.errs[i] != nil {
		return "", s.errs[i]
	}
	if st.Ref != "" {
		return st.Ref, nil
	}
	s.sends++
	return fmt.Sprintf("m%d", s.sends), nil
}

func (s *statusCalls) list() []BatchStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]BatchStatus(nil), s.got...)
}

func (s *statusCalls) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.got)
}

func (s *statusCalls) limit(i int) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.left[i]
}

// gatedRun returns a child run that ends with the next result on ch, or with
// ChildCancelled when ctx ends.
func gatedRun(ch <-chan ChildResult) func(context.Context, ChildSpec) ChildResult {
	return func(c context.Context, _ ChildSpec) ChildResult {
		select {
		case r := <-ch:
			return r
		case <-c.Done():
			return ChildResult{Status: ChildCancelled, Error: "the child was cancelled"}
		}
	}
}

// statusBatches returns a Batches with a fake clock and a fake ShowStatus. At the end of
// the test, it cancels the batches of statusKey and waits for them.
func statusBatches(t *testing.T, errs ...error) (*Batches, *statusClock, *statusCalls, *enqueued) {
	t.Helper()
	clk, sc, q := newStatusClock(), &statusCalls{errs: errs}, &enqueued{}
	b := &Batches{DB: openTestDB(t), Enqueue: q.fn, ShowStatus: sc.fn, Now: clk.Now, After: clk.After}
	t.Cleanup(func() {
		b.CancelKey(statusKey)
		b.Wait(5 * time.Second)
	})
	return b, clk, sc, q
}

// statusUntil advances the clock one minute at a time until the newest status text holds
// want, at most 5 times. A child counts just after its run returns, so one minute can
// still show the old count.
func statusUntil(t *testing.T, clk *statusClock, sc *statusCalls, want string) {
	t.Helper()
	for range 5 {
		waitUntil(t, func() bool { return clk.open() == 1 })
		n := sc.count()
		clk.advance(t, batchStatusEvery, 1)
		waitUntil(t, func() bool { return sc.count() == n+1 })
		if strings.Contains(sc.list()[n].Text, want) {
			return
		}
	}
	t.Fatalf("no status text holds %q: %+v", want, sc.list())
}

func TestBatchStatusNotBeforeThreeMinutes(t *testing.T) {
	b, clk, sc, q := statusBatches(t)
	ch := make(chan ChildResult)
	if _, err := b.Start(ctx, statusKey, "s1", specs(2), gatedRun(ch)); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return clk.open() == 1 })
	clk.mu.Lock()
	first := clk.waits[0].d
	clk.mu.Unlock()
	if first != 3*time.Minute || batchStatusFirst != 3*time.Minute {
		t.Fatalf("the first status waits %v, want 3 min", first)
	}
	ch <- ChildResult{Status: ChildOK}
	ch <- ChildResult{Status: ChildOK}
	waitUntil(t, func() bool { return len(q.list()) == 1 })
	if n := sc.count(); n != 0 {
		t.Fatalf("a batch that ends before 3 min shows no status: %d calls", n)
	}
}

func TestBatchStatusEachMinute(t *testing.T) {
	b, clk, sc, _ := statusBatches(t)
	ch := make(chan ChildResult)
	if _, err := b.Start(ctx, statusKey, "s1", specs(4), gatedRun(ch)); err != nil {
		t.Fatal(err)
	}
	clk.advance(t, batchStatusFirst, 1)
	waitUntil(t, func() bool { return sc.count() == 1 })
	want := BatchStatus{Key: statusKey, Text: "⏳ Background delegation still runs · 3 min · 0 of 4 tasks done"}
	if got := sc.list()[0]; got != want {
		t.Fatalf("%+v, want %+v", got, want)
	}
	if l := sc.limit(0); l <= 9*time.Second || l > 10*time.Second || batchStatusCallLimit != 10*time.Second {
		t.Fatalf("a running call has a limit of 10 s: %v", l)
	}
	for range 3 {
		clk.advance(t, batchStatusEvery, 1)
	}
	waitUntil(t, func() bool { return sc.count() == 4 })
	got := sc.list()
	for _, st := range got[1:4] {
		if st.Ref != "m1" || st.End != BatchEndNone || st.Key != statusKey {
			t.Fatalf("each later minute edits the first message: %+v", got)
		}
	}
	if got[3].Text != "⏳ Background delegation still runs · 6 min · 0 of 4 tasks done" || batchStatusEvery != time.Minute {
		t.Fatalf("%q", got[3].Text)
	}
}

func TestBatchStatusCounts(t *testing.T) {
	b, clk, sc, _ := statusBatches(t)
	ch := make(chan ChildResult)
	if _, err := b.Start(ctx, statusKey, "s1", specs(4), gatedRun(ch)); err != nil {
		t.Fatal(err)
	}
	clk.advance(t, batchStatusFirst, 1)
	ch <- ChildResult{Status: ChildOK}
	statusUntil(t, clk, sc, "· 1 of 4 tasks done")
	ch <- ChildResult{Status: ChildTimeout}
	statusUntil(t, clk, sc, "· 2 of 4 tasks done")
	ch <- ChildResult{Status: ChildError}
	statusUntil(t, clk, sc, "· 3 of 4 tasks done")
}

func TestBatchStatusErrors(t *testing.T) {
	netErr := errors.New("network down")
	for _, tc := range []struct {
		name    string
		errs    []error
		minutes int      // the minute events after the first event at 3 min
		refs    []string // the Ref of each call
		stopped bool     // the timer stops after the last call
	}{
		{"off stops the timer", []error{fmt.Errorf("telegram: %w", ErrStatusOff)}, 0, []string{""}, true},
		{"off on an edit stops the timer", []error{nil, ErrStatusOff}, 1, []string{"", "m1"}, true},
		{"held skips a minute", []error{ErrStatusHeld, nil, fmt.Errorf("pace: %w", ErrStatusHeld), nil}, 3, []string{"", "", "m1", "m1"}, false},
		{"held is not a failure", []error{ErrStatusHeld, netErr, nil}, 2, []string{"", "", ""}, false},
		{"a failed first send gets one retry", []error{netErr, nil, nil}, 2, []string{"", "", "m1"}, false},
		{"a second failed send stops the timer", []error{netErr, netErr}, 1, []string{"", ""}, true},
		{"a timed-out first send stops the timer", []error{fmt.Errorf("send: %w", context.DeadlineExceeded)}, 0, []string{""}, true},
		{"a failed edit keeps the ref", []error{nil, netErr, netErr, nil}, 3, []string{"", "m1", "m1", "m1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, clk, sc, q := statusBatches(t, tc.errs...)
			ch := make(chan ChildResult)
			if _, err := b.Start(ctx, statusKey, "s1", specs(1), gatedRun(ch)); err != nil {
				t.Fatal(err)
			}
			clk.advance(t, batchStatusFirst, 1)
			for range tc.minutes {
				clk.advance(t, batchStatusEvery, 1)
			}
			waitUntil(t, func() bool { return sc.count() == len(tc.refs) })
			if !tc.stopped {
				waitUntil(t, func() bool { return clk.open() == 1 })
			}
			ch <- ChildResult{Status: ChildOK}
			waitUntil(t, func() bool { return len(q.list()) == 1 })
			got := sc.list()
			for i, ref := range tc.refs {
				if got[i].Ref != ref {
					t.Fatalf("call %d has the ref %q, want %q: %+v", i, got[i].Ref, ref, got)
				}
			}
			if tc.stopped && (clk.open() != 0 || len(got) != len(tc.refs)) {
				t.Fatalf("the timer must stop: %d open waits, %d calls", clk.open(), len(got))
			}
		})
	}
}

func TestBatchStatusLogsTheFirstFailureAtWarn(t *testing.T) {
	b, clk, sc, _ := statusBatches(t, nil, errors.New("network down"), errors.New("network down"))
	var logs bytes.Buffer
	b.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ch := make(chan ChildResult)
	id, err := b.Start(ctx, statusKey, "s1", specs(1), gatedRun(ch))
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(t, batchStatusFirst, 1)
	clk.advance(t, batchStatusEvery, 1)
	clk.advance(t, batchStatusEvery, 1)
	waitUntil(t, func() bool { return sc.count() == 3 })
	ch <- ChildResult{Status: ChildOK}
	if !b.Wait(5 * time.Second) {
		t.Fatal("the batch did not end")
	}
	var levels []string
	for line := range strings.Lines(logs.String()) {
		if !strings.Contains(line, `err="network down"`) {
			continue
		}
		if !strings.Contains(line, "batch="+id) || !strings.Contains(line, "key="+statusKey) {
			t.Fatalf("the log line names the batch and the key: %s", line)
		}
		level, _, _ := strings.Cut(strings.SplitN(line, "level=", 2)[1], " ")
		levels = append(levels, level)
	}
	if !slices.Equal(levels, []string{"WARN", "DEBUG"}) {
		t.Fatalf("the first failure logs at Warn, a later one at Debug: %q\n%s", levels, logs.String())
	}
}

// A batch that ends at the moment of the 3 min timer shows no status. Both channels are
// ready when the goroutine selects, so it must check the end before it calls ShowStatus.
func TestBatchStatusNoFirstSendAfterTheEnd(t *testing.T) {
	d := openTestDB(t)
	for i := range 20 {
		sc, q := &statusCalls{}, &enqueued{}
		ch := make(chan ChildResult, 1)
		b := &Batches{DB: d, Enqueue: q.fn, ShowStatus: sc.fn, Now: time.Now,
			After: func(time.Duration) <-chan time.Time {
				ch <- ChildResult{Status: ChildOK} // the child ends now
				time.Sleep(50 * time.Millisecond)  // the end of the child closes the done channel
				fired := make(chan time.Time, 1)
				fired <- time.Now()
				return fired
			}}
		if _, err := b.Start(ctx, statusKey, "s1", specs(1), gatedRun(ch)); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, func() bool { return len(q.list()) == 1 })
		if !b.Wait(5 * time.Second) {
			t.Fatal("the batch did not end")
		}
		if n := sc.count(); n != 0 {
			t.Fatalf("run %d: %d status calls after the end of the batch", i, n)
		}
	}
}

// Two batches of one key each send their own message and edit it with their own ref.
func TestBatchStatusTwoBatchesOfOneKey(t *testing.T) {
	b, clk, sc, _ := statusBatches(t)
	ch := make(chan ChildResult)
	for range 2 {
		if _, err := b.Start(ctx, statusKey, "s1", specs(1), gatedRun(ch)); err != nil {
			t.Fatal(err)
		}
	}
	clk.advance(t, batchStatusFirst, 2)
	clk.advance(t, batchStatusEvery, 2)
	waitUntil(t, func() bool { return sc.count() == 4 })
	got := sc.list()
	if got[0].Ref != "" || got[1].Ref != "" {
		t.Fatalf("each batch sends its own first message: %+v", got)
	}
	refs := []string{got[2].Ref, got[3].Ref}
	slices.Sort(refs)
	if !slices.Equal(refs, []string{"m1", "m2"}) {
		t.Fatalf("each batch edits its own message: %+v", got)
	}
}

// The end call comes after the result turn, with the end text and a limit of 70 s.
func TestBatchStatusEndAfterEnqueue(t *testing.T) {
	for _, tc := range []struct {
		name string
		last ChildResult
		end  BatchEnd
		text string
	}{
		{"done", ChildResult{Status: ChildOK}, BatchEndDone, "✅ Background delegation done · 10 min · 4 of 4 tasks"},
		{"failed", ChildResult{Status: ChildTimeout}, BatchEndFailed, "✅ Background delegation done · 10 min · 4 of 4 tasks · 1 failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, clk, sc, q := statusBatches(t)
			var mu sync.Mutex
			var seen []string
			b.ShowStatus = func(c context.Context, s BatchStatus) (string, error) {
				mu.Lock()
				seen = append(seen, fmt.Sprintf("end=%d running=%d enqueued=%d", s.End, b.Running(s.Key), len(q.list())))
				mu.Unlock()
				return sc.fn(c, s)
			}
			ch := make(chan ChildResult)
			if _, err := b.Start(ctx, statusKey, "s1", specs(4), gatedRun(ch)); err != nil {
				t.Fatal(err)
			}
			clk.advance(t, batchStatusFirst, 1)
			for range 7 {
				clk.advance(t, batchStatusEvery, 1)
			}
			waitUntil(t, func() bool { return clk.open() == 1 })
			for _, r := range []ChildResult{{Status: ChildOK}, {Status: ChildOK}, {Status: ChildOK}, tc.last} {
				ch <- r
			}
			waitUntil(t, func() bool { return sc.count() == 9 })
			want := BatchStatus{Key: statusKey, Ref: "m1", Text: tc.text, End: tc.end}
			if got := sc.list()[8]; got != want {
				t.Fatalf("%+v, want %+v", got, want)
			}
			if l := sc.limit(8); l <= 65*time.Second || l > 70*time.Second || batchStatusEndLimit != 70*time.Second {
				t.Fatalf("the end call has a limit of 70 s: %v", l)
			}
			mu.Lock()
			defer mu.Unlock()
			if seen[0] != "end=0 running=1 enqueued=0" || seen[8] != fmt.Sprintf("end=%d running=0 enqueued=1", tc.end) {
				t.Fatalf("Running stays 1 until Enqueue, and the end call comes after Enqueue: %q", seen)
			}
		})
	}
}

// CancelKey gives the stopped text, and Batches.Wait waits for the end call.
func TestBatchStatusStoppedAfterCancelKey(t *testing.T) {
	b, clk, sc, q := statusBatches(t)
	entered, release := make(chan struct{}), make(chan struct{})
	b.ShowStatus = func(c context.Context, s BatchStatus) (string, error) {
		if s.End != BatchEndNone {
			close(entered)
			<-release
		}
		return sc.fn(c, s)
	}
	ch := make(chan ChildResult)
	if _, err := b.Start(ctx, statusKey, "s1", specs(4), gatedRun(ch)); err != nil {
		t.Fatal(err)
	}
	clk.advance(t, batchStatusFirst, 1)
	ch <- ChildResult{Status: ChildOK}
	ch <- ChildResult{Status: ChildError}
	for range 3 {
		clk.advance(t, batchStatusEvery, 1)
	}
	waitUntil(t, func() bool { return clk.open() == 1 })
	b.CancelKey(statusKey)
	<-entered
	if len(q.list()) != 1 {
		t.Fatal("the result turn does not wait for the end call")
	}
	if b.Wait(50 * time.Millisecond) {
		t.Fatal("Batches.Wait must wait for the end call")
	}
	close(release)
	if !b.Wait(5 * time.Second) {
		t.Fatal("the end call did not end")
	}
	want := BatchStatus{Key: statusKey, Ref: "m1", Text: "⏹ Background delegation stopped · 6 min · 2 of 4 tasks done", End: BatchEndStopped}
	if got := sc.list(); len(got) != 5 || got[4] != want {
		t.Fatalf("%+v, want %+v last", got, want)
	}
}

// When the gateway stops, the batch goroutine makes one end call with a limit of 5 s, and
// enqueues no turn.
func TestBatchStatusGatewayStop(t *testing.T) {
	b, clk, sc, q := statusBatches(t)
	base, shutdown := context.WithCancel(ctx)
	defer shutdown()
	b.Ctx = base
	var endErr error
	b.ShowStatus = func(c context.Context, s BatchStatus) (string, error) {
		if s.End == BatchEndGatewayStop {
			endErr = c.Err()
		}
		return sc.fn(c, s)
	}
	ch := make(chan ChildResult)
	if _, err := b.Start(ctx, statusKey, "s1", specs(4), gatedRun(ch)); err != nil {
		t.Fatal(err)
	}
	clk.advance(t, batchStatusFirst, 1)
	ch <- ChildResult{Status: ChildOK}
	ch <- ChildResult{Status: ChildOK}
	for range 3 {
		clk.advance(t, batchStatusEvery, 1)
	}
	waitUntil(t, func() bool { return clk.open() == 1 })
	shutdown()
	if !b.Wait(5 * time.Second) {
		t.Fatal("the batch did not stop")
	}
	want := BatchStatus{Key: statusKey, Ref: "m1",
		Text: "⏹ Background delegation stopped: the gateway stops · 6 min · 2 of 4 tasks done", End: BatchEndGatewayStop}
	got := sc.list()
	if len(got) != 5 || got[4] != want {
		t.Fatalf("%+v, want %+v last", got, want)
	}
	if l := sc.limit(4); l <= 4*time.Second || l > 5*time.Second || batchStatusStopLimit != 5*time.Second {
		t.Fatalf("the stop call has a limit of 5 s: %v", l)
	}
	if endErr != nil {
		t.Fatal("the stop call must not use the ended base context:", endErr)
	}
	if len(q.list()) != 0 {
		t.Fatal("a stopped process starts no result turn:", q.list())
	}
}

// ErrStatusOff on an edit stops the status of the batch: no end call at any end.
func TestBatchStatusNoEndCallAfterOff(t *testing.T) {
	for _, how := range []string{"done", "cancel", "gateway stop"} {
		t.Run(how, func(t *testing.T) {
			b, clk, sc, _ := statusBatches(t, nil, ErrStatusOff)
			base, shutdown := context.WithCancel(ctx)
			defer shutdown()
			b.Ctx = base
			ch := make(chan ChildResult)
			if _, err := b.Start(ctx, statusKey, "s1", specs(1), gatedRun(ch)); err != nil {
				t.Fatal(err)
			}
			clk.advance(t, batchStatusFirst, 1)
			clk.advance(t, batchStatusEvery, 1)
			waitUntil(t, func() bool { return sc.count() == 2 })
			switch how {
			case "done":
				ch <- ChildResult{Status: ChildOK}
			case "cancel":
				b.CancelKey(statusKey)
			case "gateway stop":
				shutdown()
			}
			if !b.Wait(5 * time.Second) {
				t.Fatal("the batch did not end")
			}
			if n := sc.count(); n != 2 {
				t.Fatalf("no end call after ErrStatusOff: %+v", sc.list())
			}
		})
	}
}

func TestFormatBatchDoneResultFile(t *testing.T) {
	rs := liteResults([]ChildResult{{Status: ChildOK, Summary: "did g1", ToolCalls: 1}})
	js := tools.FormatDelegateResults(rs)
	// An empty file path gives the message with no path line.
	if got, want := FormatBatchDone("bg_04c15f37b175", "", 7, rs), "[Background delegation bg_04c15f37b175 finished]\n"+js; got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	const file = "/home/u/.tether/cache/spill/delegate_task-20261224-160547a1b2c3.txt"
	got := FormatBatchDone("bg_04c15f37b175", file, 7, rs)
	want := "[Background delegation bg_04c15f37b175 finished]\n" +
		"Result file (kept 7 days): " + file + "\n" + js
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	// The row still holds no owner words.
	if w := OwnerWords(got); w != "" {
		t.Fatalf("OwnerWords = %q", w)
	}
}

// batchMessage starts one batch of b and returns its id and the message that Enqueue got.
// inEnqueue runs inside Enqueue, before the message is stored.
func batchMessage(t *testing.T, b *Batches, run func(context.Context, ChildSpec) ChildResult, inEnqueue func(text string)) (id, text string) {
	t.Helper()
	got := make(chan string, 1)
	b.Enqueue = func(_ context.Context, _, text string, _ bool, _ tools.OutsideFacts) error {
		if inEnqueue != nil {
			inEnqueue(text)
		}
		got <- text
		return nil
	}
	id, err := b.Start(ctx, "telegram:dm:1", "s1", specs(2), run)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case text = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no message")
	}
	return id, text
}

func TestBatchWritesTheResultFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache", "spill")
	b := &Batches{DB: openTestDB(t), SpillDir: dir, SpillDays: 7,
		Redact: func(s string) string { return strings.ReplaceAll(s, "hunter2", "[password]") }}
	run := func(_ context.Context, s ChildSpec) ChildResult {
		return ChildResult{Status: ChildOK, Summary: "the key is hunter2 for " + s.Goal, ToolCalls: 1}
	}
	var atEnqueue string
	id, text := batchMessage(t, b, run, func(text string) {
		// The file exists before the enqueue.
		lines := strings.SplitN(text, "\n", 3)
		if len(lines) == 3 {
			data, _ := os.ReadFile(strings.TrimPrefix(lines[1], "Result file (kept 7 days): "))
			atEnqueue = string(data)
		}
	})
	lines := strings.SplitN(text, "\n", 3)
	if len(lines) != 3 || lines[0] != "[Background delegation "+id+" finished]" ||
		!strings.HasPrefix(lines[1], "Result file (kept 7 days): "+dir+string(filepath.Separator)+"delegate_task-") ||
		!strings.HasPrefix(lines[2], `{"results":[`) {
		t.Fatalf("%q", lines)
	}
	want := `{
  "results": [
    {
      "task": 1,
      "status": "ok",
      "summary": "the key is [password] for g1",
      "tool_calls": 1,
      "duration_s": 0
    },
    {
      "task": 2,
      "status": "ok",
      "summary": "the key is [password] for g2",
      "tool_calls": 1,
      "duration_s": 0
    }
  ]
}`
	if atEnqueue != want {
		t.Fatalf("the file at the enqueue:\n%s\nwant:\n%s", atEnqueue, want)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
}

func TestBatchWithOutsideContentNamesTheFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache", "spill")
	b := &Batches{DB: openTestDB(t), SpillDir: dir, SpillDays: 3}
	run := func(_ context.Context, s ChildSpec) ChildResult {
		r := ChildResult{Status: ChildOK, Summary: "did " + s.Goal}
		if s.Goal == "g2" {
			r.Outside = tools.OutsideFacts{Sources: []string{"web_fetch"}}
		}
		return r
	}
	_, text := batchMessage(t, b, run, nil)
	lines := strings.SplitN(text, "\n", 3)
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "Result file (kept 3 days): "+dir+string(filepath.Separator)+"delegate_outside-") {
		t.Fatalf("%q", lines)
	}
	// A nil Redact writes the text as it is.
	data, err := os.ReadFile(strings.TrimPrefix(lines[1], "Result file (kept 3 days): "))
	if err != nil || !strings.Contains(string(data), `"summary": "did g2"`) {
		t.Fatalf("%q %v", data, err)
	}
}

func TestBatchWithNoResultFile(t *testing.T) {
	ok := func(_ context.Context, s ChildSpec) ChildResult {
		return ChildResult{Status: ChildOK, Summary: "did " + s.Goal}
	}
	// An empty SpillDir writes no file.
	id, text := batchMessage(t, &Batches{DB: openTestDB(t)}, ok, nil)
	if strings.Contains(text, "Result file") || !strings.HasPrefix(text, "[Background delegation "+id+" finished]\n{\"results\":[") {
		t.Fatal(text)
	}
	// A failed write logs a warning with the batch id. The message has no path line.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	b := &Batches{DB: openTestDB(t), SpillDir: filepath.Join(blocked, "spill"), SpillDays: 7,
		Log: slog.New(slog.NewTextHandler(&buf, nil))}
	id, text = batchMessage(t, b, ok, nil)
	if strings.Contains(text, "Result file") || !strings.HasPrefix(text, "[Background delegation "+id+" finished]\n{\"results\":[") {
		t.Fatal(text)
	}
	if log := buf.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, "batch="+id) {
		t.Fatal(log)
	}
}

// The redactor cleans each text field, not the encoded JSON. A pattern that takes a quote or
// spans two fields cannot break the file.
func TestBatchResultFileDecodesAfterRedaction(t *testing.T) {
	dir := t.TempDir()
	b := &Batches{SpillDir: dir, Redact: security.NewRedactor(nil).Redact}
	results := []ChildResult{
		{Status: ChildOK, Summary: "header Authorization: Bearer abc123"},
		{Status: ChildError, Summary: "ran it with --token abc", Error: "PASSWORD=hunter2secret"},
		{Status: ChildOK, Summary: "dsn postgres://user:pw"},
		{Status: ChildOK, Summary: "mail a@b.c"},
	}
	before := slices.Clone(results)
	path := b.writeResultFile("bg_1", b.redactedResults(results))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Results []struct{ Status, Summary, Error string }
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("the file does not decode: %v\n%s", err, data)
	}
	if len(got.Results) != len(results) || got.Results[3].Summary != "mail a@b.c" {
		t.Fatalf("%s", data)
	}
	for _, secret := range []string{"abc123", "--token abc", "hunter2secret"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("the file holds %q:\n%s", secret, data)
		}
	}
	if !reflect.DeepEqual(results, before) {
		t.Fatal("the redaction changed the results of the caller")
	}
}

// The batch turn gets the union of the outside facts and the redacted results. The batch row
// keeps the text of the child.
func TestBatchGivesTheUnionOfItsFacts(t *testing.T) {
	d, q := openTestDB(t), &enqueued{}
	b := &Batches{DB: d, Enqueue: q.fn,
		Redact: func(s string) string { return strings.ReplaceAll(s, "hunter2", "[password]") }}
	run := func(_ context.Context, s ChildSpec) ChildResult {
		switch s.Goal {
		case "g1":
			return ChildResult{Status: ChildOK, Summary: "the key is hunter2", Outside: tools.OutsideFacts{
				Sources: []string{"web_search"}, Hosts: []string{"b.example"}, ToolCounts: map[string]int{"web_search": 1}}}
		case "g2":
			return ChildResult{Status: ChildCancelled, Error: "stopped at hunter2", Outside: tools.OutsideFacts{
				Sources: []string{"web_fetch", "web_search"}, Hosts: []string{"a.example"}, ToolCounts: map[string]int{"web_search": 2}}}
		}
		return ChildResult{Status: ChildOK, Summary: "no outside content"}
	}
	id, err := b.Start(ctx, "telegram:dm:1", "s1", specs(3), run)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return len(q.list()) == 1 })
	want := tools.OutsideFacts{Sources: []string{"web_fetch", "web_search"}, Hosts: []string{"a.example", "b.example"},
		ToolCounts: map[string]int{"web_search": 3}}
	if got := q.factList()[0]; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if text := q.list()[0]; strings.Contains(text, "hunter2") || strings.Count(text, "[password]") != 2 {
		t.Fatalf("the turn text is not redacted: %s", text)
	}
	if _, results := batchRow(t, d, id); strings.Count(results, "hunter2") != 2 {
		t.Fatalf("the row changed: %s", results)
	}
}

// A lost batch has no result, so its turn has no outside facts.
func TestLostBatchHasNoFacts(t *testing.T) {
	d, q := openTestDB(t), &enqueued{}
	insertRunningBatch(t, d, "bg_1", "telegram:dm:1")
	if err := (&Batches{DB: d, Enqueue: q.fn}).RecoverLost(ctx); err != nil {
		t.Fatal(err)
	}
	if got := q.factList(); len(got) != 1 || !reflect.DeepEqual(got[0], tools.OutsideFacts{}) {
		t.Fatalf("%+v", got)
	}
}
