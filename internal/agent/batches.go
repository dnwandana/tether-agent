package agent

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// The values of delegation_batches.status.
const (
	BatchRunning   = "running"
	BatchDone      = "done"
	BatchCancelled = "cancelled"
	BatchLost      = "lost"
)

// The schedule of the status message of a background batch.
const (
	batchStatusFirst     = 3 * time.Minute  // the first status
	batchStatusEvery     = time.Minute      // each later update
	batchStatusCallLimit = 10 * time.Second // one running status call

	batchStatusEndLimit  = 70 * time.Second // the end call: one group window of the Telegram pace and a margin
	batchStatusStopLimit = 5 * time.Second  // the end call when the gateway stops
)

// Batches runs the background batches of delegate_task. A batch row is in
// delegation_batches. When every child of a batch is done, Enqueue puts a synthetic user
// turn with the results on the parent session key.
type Batches struct {
	DB *db.DB
	// Enqueue puts a synthetic user turn on a session key. The gateway sets it
	// (Gateway.EnqueueAs). owner is the flag of the turn that started the batch. outside is
	// the union of the outside facts of the children, and the turn starts with them. When the
	// key is busy, the turn waits in the queue.
	Enqueue func(ctx context.Context, sessionKey, text string, owner bool, outside tools.OutsideFacts) error
	// Owns reports whether this process handles the batches of a session key in
	// RecoverLost. Nil handles every key. The gateway and a chat process share state.db, so
	// each process must recover only the keys of its own channels.
	Owns func(sessionKey string) bool
	Log  *slog.Logger
	// Ctx is the base context of the batches. Its end stops every running child at a
	// process stop, and Start then refuses new batches. A batch that stops in this way
	// writes no end state and enqueues no turn. Its row stays "running", so RecoverLost
	// reports it at the next start. Nil uses context.Background().
	Ctx context.Context
	// ShowStatus shows the status message of a running batch in the chat of s.Key, and
	// returns the ref of the message. The app sets it in the gateway role. Nil shows
	// nothing.
	ShowStatus func(ctx context.Context, s BatchStatus) (ref string, err error)
	// Now and After are the clock of the status message. Nil uses time.Now and time.After.
	Now   func() time.Time
	After func(time.Duration) <-chan time.Time
	// SpillDir is the folder of the result files, <data dir>/cache/spill. Empty writes no file.
	SpillDir string
	// SpillDays is the number of days that the cleanup keeps a result file. The message shows it.
	SpillDays int
	// Redact cleans the summary and the error of each result, for the result file and for the
	// turn text. Nil keeps the text as it is.
	Redact func(string) string

	mu sync.Mutex
	// wg counts the batch goroutines, for Wait.
	wg sync.WaitGroup
	// running holds the cancel function of each running batch, by session key and batch id.
	running map[string]map[string]context.CancelFunc
}

// batchWatch is the status state of one background batch. The children add to done and
// failed. Only the goroutine of the batch reads and writes the other fields.
type batchWatch struct {
	key, id  string
	total    int
	start    time.Time
	done     atomic.Int32 // children that ended with a status other than ChildCancelled
	failed   atomic.Int32 // children that ended with ChildError or ChildTimeout
	ref      string       // the ref of the status message, "" before the first send
	off      bool         // the timer stopped; the batch makes no later status call
	sendErrs int          // failed first sends
	errs     int          // failed calls, for the log level
}

// count adds the result of one child to the counts.
func (w *batchWatch) count(r ChildResult) {
	switch r.Status {
	case ChildCancelled:
	case ChildError, ChildTimeout:
		w.done.Add(1)
		w.failed.Add(1)
	default:
		w.done.Add(1)
	}
}

// watch runs the status timer of the batch until ended closes.
func (b *Batches) watch(w *batchWatch, ended <-chan struct{}) {
	wait := batchStatusFirst
	for {
		if b.ShowStatus == nil || w.off {
			<-ended
			return
		}
		select {
		case <-ended:
			return
		case <-b.after(wait):
		}
		select { // the end wins over a timer event at the same moment
		case <-ended:
			return
		default:
		}
		b.showRunning(w)
		wait = batchStatusEvery
	}
}

// showRunning makes one running status call and applies the error rules.
func (b *Batches) showRunning(w *batchWatch) {
	ctx, cancel := context.WithTimeout(b.base(), batchStatusCallLimit)
	defer cancel()
	text := FormatBatchRunning(b.now().Sub(w.start), int(w.done.Load()), w.total)
	ref, err := b.ShowStatus(ctx, BatchStatus{Key: w.key, Ref: w.ref, Text: text})
	switch {
	case err == nil:
		if w.ref == "" {
			w.ref = ref
		}
		return
	case errors.Is(err, ErrStatusOff):
		w.off = true
		return
	case errors.Is(err, ErrStatusHeld):
		return
	}
	w.errs++
	if w.errs == 1 {
		b.logger().Warn("agent: cannot show the status of a background delegation", "batch", w.id, "key", w.key, "err", err.Error())
	} else {
		b.logger().Debug("agent: cannot show the status of a background delegation", "batch", w.id, "key", w.key, "err", err.Error())
	}
	if w.ref == "" {
		w.sendErrs++
		// A send that timed out can still arrive, so a new send can make a second message.
		if w.sendErrs >= 2 || errors.Is(err, context.DeadlineExceeded) {
			w.off = true
		}
	}
}

// showEnd makes the end call of the batch in ctx. It does nothing when the batch has no
// ref or when ErrStatusOff stopped its status.
func (b *Batches) showEnd(ctx context.Context, w *batchWatch, end BatchEnd) {
	if b.ShowStatus == nil || w.ref == "" || w.off {
		return
	}
	text := FormatBatchEnd(b.now().Sub(w.start), int(w.done.Load()), w.total, int(w.failed.Load()), end)
	_, err := b.ShowStatus(ctx, BatchStatus{Key: w.key, Ref: w.ref, Text: text, End: end})
	if err != nil && !errors.Is(err, ErrStatusOff) && !errors.Is(err, ErrStatusHeld) {
		b.logger().Warn("agent: cannot show the end of a background delegation", "batch", w.id, "key", w.key, "err", err.Error())
	}
}

// endKind returns the end kind of a batch whose children all ended. stopped is true
// when CancelKey ended the batch.
func (w *batchWatch) endKind(stopped bool) BatchEnd {
	switch {
	case stopped:
		return BatchEndStopped
	case w.failed.Load() > 0:
		return BatchEndFailed
	}
	return BatchEndDone
}

// now and after return the clock of the status message.
func (b *Batches) now() time.Time {
	if b.Now == nil {
		return time.Now()
	}
	return b.Now()
}

func (b *Batches) after(d time.Duration) <-chan time.Time {
	if b.After == nil {
		return time.After(d)
	}
	return b.After(d)
}

// batchTask is one task in the tasks column.
type batchTask struct {
	Name     string   `json:"name"`
	Goal     string   `json:"goal"`
	Context  string   `json:"context,omitempty"`
	Role     string   `json:"role,omitempty"`
	Toolsets []string `json:"toolsets,omitempty"`
}

// Start writes the batch row and starts the children with run. It returns at once. The
// children keep the values of ctx, but not its end, so they survive the end of the parent
// turn. CancelKey(parentKey) and the end of Batches.Ctx stop them.
func (b *Batches) Start(ctx context.Context, parentKey, parentSessionID string, tasks []ChildSpec,
	run func(context.Context, ChildSpec) ChildResult) (batchID string, err error) {
	if len(tasks) == 0 {
		return "", errors.New("agent: the background batch has no tasks")
	}
	if b.DB == nil {
		return "", errors.New("agent: background delegation needs state.db")
	}
	base := b.base()
	if base.Err() != nil {
		return "", errors.New("agent: the process stops, so it starts no background batch")
	}
	id, err := newBatchID()
	if err != nil {
		return "", err
	}
	rows := make([]batchTask, len(tasks))
	for i, s := range tasks {
		rows[i] = batchTask{Name: s.Name, Goal: s.Goal, Context: s.Context, Role: s.Role, Toolsets: s.Toolsets}
	}
	tj, _ := json.Marshal(rows)
	owner := batchOwner(tasks)
	ownerInt := 0
	if owner {
		ownerInt = 1
	}
	dbCtx := context.WithoutCancel(ctx)
	if _, err := b.DB.ExecContext(dbCtx, `INSERT INTO delegation_batches
		(id, parent_session_key, parent_session_id, background, status, tasks, created_at, owner) VALUES (?, ?, ?, 1, ?, ?, ?, ?)`,
		id, parentKey, parentSessionID, BatchRunning, string(tj), time.Now().UnixMilli(), ownerInt); err != nil {
		return "", fmt.Errorf("agent: write the batch row: %w", err)
	}

	bctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopAfter := context.AfterFunc(base, cancel)
	b.mu.Lock()
	// Check the end again under the lock, so that wg.Add never runs after Wait starts.
	if base.Err() != nil {
		b.mu.Unlock()
		stopAfter()
		cancel()
		// The model does not get the id, so delete the row. Else RecoverLost reports it.
		if _, err := b.DB.ExecContext(dbCtx, `DELETE FROM delegation_batches WHERE id = ?`, id); err != nil {
			b.logger().Error("agent: cannot delete the row of a refused batch", "batch", id, "err", err.Error())
		}
		return "", errors.New("agent: the process stops, so it starts no background batch")
	}
	b.wg.Add(1)
	if b.running == nil {
		b.running = map[string]map[string]context.CancelFunc{}
	}
	if b.running[parentKey] == nil {
		b.running[parentKey] = map[string]context.CancelFunc{}
	}
	b.running[parentKey][id] = cancel
	b.mu.Unlock()

	w := &batchWatch{key: parentKey, id: id, total: len(tasks), start: b.now()}
	go func() {
		defer b.wg.Done()
		defer stopAfter()
		defer cancel()
		results := make([]ChildResult, len(tasks))
		var wg sync.WaitGroup
		for i := range tasks {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i] = run(bctx, tasks[i])
				w.count(results[i])
			}()
		}
		ended := make(chan struct{})
		go func() {
			wg.Wait()
			close(ended)
		}()
		b.watch(w, ended)
		status := BatchDone
		if bctx.Err() != nil {
			status = BatchCancelled
		}
		b.mu.Lock()
		delete(b.running[parentKey], id)
		if len(b.running[parentKey]) == 0 {
			delete(b.running, parentKey)
		}
		b.mu.Unlock()
		if base.Err() != nil {
			b.logger().Info("agent: the process stops, so the background delegation stopped; the next start reports it as lost",
				"batch", id, "key", parentKey)
			sctx, scancel := context.WithTimeout(context.WithoutCancel(base), batchStatusStopLimit)
			defer scancel()
			b.showEnd(sctx, w, BatchEndGatewayStop)
			return
		}
		b.finish(id, status, results)
		// The end call runs after the result turn is queued, in its own goroutine. So the
		// channel never delays the turn, and Wait still waits for the call.
		defer func() {
			if w.ref == "" || w.off {
				return
			}
			// status holds the stop check, so a stop after it does not change the end text.
			kind := w.endKind(status == BatchCancelled)
			b.wg.Go(func() {
				ectx, ecancel := context.WithTimeout(base, batchStatusEndLimit)
				defer ecancel()
				b.showEnd(ectx, w, kind)
			})
		}()
		if b.Enqueue == nil {
			b.logger().Warn("agent: background delegation finished, but no channel can receive the results", "batch", id, "key", parentKey)
			return
		}
		lite := b.redactedResults(results)
		file := b.writeResultFile(id, lite)
		if err := b.Enqueue(base, parentKey, FormatBatchDone(id, file, b.SpillDays, lite), owner, batchOutside(results)); err != nil {
			b.logger().Error("agent: cannot deliver the results of a background delegation", "batch", id, "key", parentKey, "err", err.Error())
		}
	}()
	return id, nil
}

// batchOwner returns false when a task runs for a member turn. A task with no ParentEnv
// counts as an owner task.
func batchOwner(tasks []ChildSpec) bool {
	for _, t := range tasks {
		if t.ParentEnv != nil && t.ParentEnv.Member {
			return false
		}
	}
	return true
}

// finish writes the end state of a batch row.
func (b *Batches) finish(id, status string, results []ChildResult) {
	rj, _ := json.Marshal(liteResults(results))
	if _, err := b.DB.ExecContext(context.Background(), `UPDATE delegation_batches SET status = ?, results = ?, finished_at = ? WHERE id = ?`,
		status, string(rj), time.Now().UnixMilli(), id); err != nil {
		b.logger().Error("agent: cannot update the batch row", "batch", id, "err", err.Error())
	}
}

// Wait waits until every batch goroutine returns, or until timeout. It returns false at
// the timeout. Cancel Batches.Ctx first, else the running children go on.
func (b *Batches) Wait(timeout time.Duration) bool {
	// A Start that passed its check under the lock has called wg.Add before this point,
	// so the wait starts after that wg.Add.
	b.mu.Lock()
	//lint:ignore SA2001 The empty section orders the wait after each Add.
	b.mu.Unlock()
	return waitTimeout(&b.wg, timeout)
}

// waitTimeout waits until wg is done, or until timeout. It returns false at the timeout.
func waitTimeout(wg *sync.WaitGroup, timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	return waitClosed(done, timeout)
}

// waitClosed waits until done is closed, or until timeout. It returns false at the timeout.
func waitClosed(done <-chan struct{}, timeout time.Duration) bool {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// base returns Batches.Ctx, or context.Background() when it is nil.
func (b *Batches) base() context.Context {
	if b.Ctx == nil {
		return context.Background()
	}
	return b.Ctx
}

// CancelKey cancels the running background children of sessionKey. Each batch still
// enqueues its turn, with status "cancelled" for the stopped children. /stop, /new, and
// /reset call it.
func (b *Batches) CancelKey(sessionKey string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, cancel := range b.running[sessionKey] {
		cancel()
	}
}

// Running returns the number of running background batches of the session key. The goal
// judge reads it, and a timed wait on batches lifts when it goes down. A nil b has none.
func (b *Batches) Running(key string) int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.running[key])
}

// RunningAny returns the number of running background batches of all session keys.
// /rollback refuses a restore while it is above 0. A nil b has none.
func (b *Batches) RunningAny() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, m := range b.running {
		n += len(m)
	}
	return n
}

// BatchInfo is one background batch row, for the System page of the dashboard.
type BatchInfo struct {
	ID, Key, Status string
	// Tasks and Results are the JSON columns as stored. A NULL column is nil.
	Tasks, Results json.RawMessage
	Created        time.Time
}

// List returns at most limit background batches, newest first. A nil b has none.
func (b *Batches) List(ctx context.Context, limit int) ([]BatchInfo, error) {
	if b == nil || b.DB == nil {
		return nil, nil
	}
	rows, err := b.DB.QueryContext(ctx, `SELECT id, parent_session_key, status, tasks, results, created_at
		FROM delegation_batches WHERE background = 1 ORDER BY created_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("agent: read the batches: %w", err)
	}
	defer rows.Close()
	var out []BatchInfo
	for rows.Next() {
		var bi BatchInfo
		var tasks, results sql.NullString
		var created int64
		if err := rows.Scan(&bi.ID, &bi.Key, &bi.Status, &tasks, &results, &created); err != nil {
			return nil, fmt.Errorf("agent: read the batches: %w", err)
		}
		if tasks.Valid {
			bi.Tasks = json.RawMessage(tasks.String)
		}
		if results.Valid {
			bi.Results = json.RawMessage(results.String)
		}
		bi.Created = time.UnixMilli(created)
		out = append(out, bi)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent: read the batches: %w", err)
	}
	return out, nil
}

// RecoverLost runs at startup. A restart loses the running background children, so for each
// background batch that is still "running", it enqueues "[Background delegation <id> was lost
// in a restart]" on the key of the batch and marks the row "lost". It skips the batches that
// this process runs and the keys that Owns refuses. The note runs with the owner flag of
// the batch.
func (b *Batches) RecoverLost(ctx context.Context) error {
	if b.DB == nil {
		return nil
	}
	type lost struct {
		id, key string
		owner   bool
	}
	var found []lost
	rows, err := b.DB.QueryContext(ctx, `SELECT id, parent_session_key, owner FROM delegation_batches
		WHERE status = ? AND background = 1 ORDER BY created_at`, BatchRunning)
	if err != nil {
		return fmt.Errorf("agent: read the running batches: %w", err)
	}
	for rows.Next() {
		var l lost
		var owner int
		if err := rows.Scan(&l.id, &l.key, &owner); err != nil {
			rows.Close()
			return fmt.Errorf("agent: read the running batches: %w", err)
		}
		l.owner = owner != 0
		found = append(found, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("agent: read the running batches: %w", err)
	}
	var errs []error
	for _, l := range found {
		if b.isRunning(l.key, l.id) || (b.Owns != nil && !b.Owns(l.key)) {
			continue
		}
		// The row is marked first, so a failed delivery is not repeated at each start.
		if _, err := b.DB.ExecContext(ctx, `UPDATE delegation_batches SET status = ?, finished_at = ? WHERE id = ? AND status = ?`,
			BatchLost, time.Now().UnixMilli(), l.id, BatchRunning); err != nil {
			errs = append(errs, fmt.Errorf("agent: mark batch %s lost: %w", l.id, err))
			continue
		}
		if b.Enqueue == nil {
			continue
		}
		if err := b.Enqueue(ctx, l.key, FormatBatchLost(l.id), l.owner, tools.OutsideFacts{}); err != nil {
			errs = append(errs, fmt.Errorf("agent: report the lost batch %s on %s: %w", l.id, l.key, err))
		}
	}
	return errors.Join(errs...)
}

func (b *Batches) isRunning(key, id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.running[key][id]
	return ok
}

func (b *Batches) logger() *slog.Logger {
	if b.Log == nil {
		return slog.Default()
	}
	return b.Log
}

// redactedResults returns a redacted copy of results for the result file and for the turn text.
// Each field is clean before the encode. A pattern can take a quote or span two fields, and then
// the JSON is not valid. A nil Redact changes nothing.
func (b *Batches) redactedResults(results []ChildResult) []tools.ChildResultLite {
	lite := liteResults(results) // a copy, so the redaction does not change results
	if b.Redact != nil {
		for i := range lite {
			lite[i].Summary, lite[i].Error = b.Redact(lite[i].Summary), b.Redact(lite[i].Error)
		}
	}
	return lite
}

// batchOutside returns the union of the outside facts of results.
func batchOutside(results []ChildResult) tools.OutsideFacts {
	env := &tools.Env{}
	for _, r := range results {
		tools.AddOutside(env, r.Outside)
	}
	return tools.Outside(env)
}

// writeResultFile writes the results of the batch id to a new file in SpillDir and returns
// its path. It returns "" when SpillDir is empty and when the write fails. A failed write
// logs a warning with the batch id.
func (b *Batches) writeResultFile(id string, results []tools.ChildResultLite) string {
	if b.SpillDir == "" {
		return ""
	}
	content := tools.FormatDelegateResultsIndent(results)
	source := tools.DelegateSpillSource
	for _, r := range results {
		if len(r.Outside.Sources) > 0 {
			source = tools.DelegateOutsideSpillSource
			break
		}
	}
	path, err := ctxmgr.WriteSpill(b.SpillDir, source, content)
	if err != nil {
		b.logger().Warn("agent: cannot write the result file of a background delegation", "batch", id, "err", err.Error())
		return ""
	}
	return path
}

// FormatBatchDone returns the synthetic user turn of a finished batch:
// "[Background delegation <id> finished]\n<results JSON>". When resultFile is not empty, the
// line "Result file (kept <days> days): <resultFile>" goes between the two.
func FormatBatchDone(id, resultFile string, days int, results []tools.ChildResultLite) string {
	head := "[Background delegation " + id + " finished]\n"
	if resultFile != "" {
		head += fmt.Sprintf("Result file (kept %d days): %s\n", days, resultFile)
	}
	return head + tools.FormatDelegateResults(results)
}

// FormatBatchLost returns the synthetic user turn of a batch that a restart lost.
func FormatBatchLost(id string) string {
	return "[Background delegation " + id + " was lost in a restart]"
}

// ResumeNote is the synthetic user turn that continues a turn that a gateway restart cut.
// The model must not run the old tool calls again, because they can have side effects.
const ResumeNote = "[System note: A gateway restart cut your previous turn in this session. The conversation history is intact. Do not run the old tool calls again. If the history has tool results that you did not answer, summarize them first. Then tell the user that the session continues, say where you stopped, and ask how to continue.]"

func newBatchID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("agent: make a batch id: %w", err)
	}
	return "bg_" + hex.EncodeToString(b[:]), nil
}

func liteResult(r ChildResult) tools.ChildResultLite {
	return tools.ChildResultLite{Status: r.Status, Summary: r.Summary, ToolCalls: r.ToolCalls, DurationS: r.DurationS, Error: r.Error, Outside: r.Outside}
}

func liteResults(rs []ChildResult) []tools.ChildResultLite {
	out := make([]tools.ChildResultLite, len(rs))
	for i, r := range rs {
		out[i] = liteResult(r)
	}
	return out
}

// Delegator connects delegate_task to the agent. It implements tools.ChildRunner and
// tools.BackgroundStarter. The children of top-level runs, foreground and background, share
// one limit of delegation.max_concurrent_children per process. The children of a child
// (an orchestrator) do not take from that limit, because the parent child holds a slot
// while it waits for them.
type Delegator struct {
	Agent *Agent
	// Batches runs the background batches. Nil turns background mode off.
	Batches *Batches

	semOnce sync.Once
	sem     chan struct{}
	// runChild is a test hook. Nil uses Agent.RunChild.
	runChild func(context.Context, ChildSpec) ChildResult
}

// RunChild runs one child and waits for it.
func (d *Delegator) RunChild(ctx context.Context, spec tools.ChildSpecLite) tools.ChildResultLite {
	cs, err := d.childSpec(ctx, spec.ParentEnv, spec)
	if err != nil {
		return tools.ChildResultLite{Status: ChildError, Error: err.Error()}
	}
	return liteResult(d.run(ctx, cs))
}

// StartBackground starts the children as one background batch on the session key of env.
// The children report no progress lines, because the status message of the turn is closed
// before they end.
func (d *Delegator) StartBackground(ctx context.Context, env *tools.Env, specs []tools.ChildSpecLite) (string, error) {
	if d.Batches == nil {
		return "", errors.New("background delegation is not configured")
	}
	if env == nil || env.SessionKey == "" {
		return "", errors.New("background delegation needs a session key")
	}
	quiet := *env
	quiet.Progress = nil
	// A background child runs after the end of the parent turn, so it begins its own
	// checkpoint turn.
	quiet.CheckpointTurn = ""
	// A background batch shows one status message for the batch, so its children show no
	// time for each tool call.
	quiet.ChildTime = nil
	tasks := make([]ChildSpec, len(specs))
	for i, s := range specs {
		s.OnToolStart, s.OnToolEnd = nil, nil
		cs, err := d.childSpec(ctx, &quiet, s)
		if err != nil {
			return "", err
		}
		tasks[i] = cs
	}
	return d.Batches.Start(ctx, env.SessionKey, env.SessionID, tasks, d.run)
}

// childSpec builds a ChildSpec from a tools.ChildSpecLite. The parent session and the parent
// toolsets come from parentEnv.
func (d *Delegator) childSpec(ctx context.Context, parentEnv *tools.Env, spec tools.ChildSpecLite) (ChildSpec, error) {
	if d.Agent == nil || d.Agent.Store == nil {
		return ChildSpec{}, errors.New("delegation is not configured")
	}
	if parentEnv == nil || parentEnv.SessionID == "" {
		return ChildSpec{}, errors.New("the child has no parent session")
	}
	parent, err := d.Agent.Store.Get(context.WithoutCancel(ctx), parentEnv.SessionID)
	if err != nil {
		return ChildSpec{}, fmt.Errorf("cannot read the parent session %s: %w", parentEnv.SessionID, err)
	}
	sets, _ := tools.TurnTools(parentEnv)
	cs := ChildSpec{
		Goal:           spec.Goal,
		Context:        spec.Context,
		Role:           spec.Role,
		Toolsets:       spec.Toolsets,
		ParentSession:  parent,
		ParentToolsets: sets,
		Depth:          spec.Depth,
		Name:           spec.Name,
		ParentEnv:      parentEnv,
	}
	if spec.OnToolStart != nil || spec.OnToolEnd != nil {
		cs.Sink = progressSink{onStart: spec.OnToolStart, onEnd: spec.OnToolEnd}
	}
	return cs, nil
}

// run runs one child under the process limit.
func (d *Delegator) run(ctx context.Context, spec ChildSpec) ChildResult {
	if spec.Depth == 0 {
		sem := d.limit()
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return ChildResult{Status: ChildCancelled, Error: "the child was cancelled before it started"}
		}
		defer func() { <-sem }()
	}
	if d.runChild != nil {
		return d.runChild(ctx, spec)
	}
	return d.Agent.RunChild(ctx, spec)
}

func (d *Delegator) limit() chan struct{} {
	d.semOnce.Do(func() {
		n := d.Agent.config().Delegation.MaxConcurrentChildren
		if n <= 0 {
			n = config.Default().Delegation.MaxConcurrentChildren
		}
		d.sem = make(chan struct{}, n)
	})
	return d.sem
}

// progressSink sends the tool starts and the tool ends of a child to its hooks and drops
// the rest. A nil hook does nothing.
type progressSink struct {
	nopSink
	onStart func(name, preview string)
	onEnd   func(name string)
}

func (p progressSink) ToolStart(name, preview string) {
	if p.onStart != nil {
		p.onStart(name, preview)
	}
}

func (p progressSink) ToolEnd(name string, _ bool) {
	if p.onEnd != nil {
		p.onEnd(name)
	}
}
