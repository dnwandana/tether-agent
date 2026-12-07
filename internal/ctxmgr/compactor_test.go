package ctxmgr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

var ctx = context.Background()

// fakeSummarizer is a provider that replies with reply, or fails with err. It records
// each request.
type fakeSummarizer struct {
	mu       sync.Mutex
	reply    string
	err      error
	usage    provider.Usage // the usage of the EventDone
	midErr   error          // when set, the stream sends an EventError in place of EventDone
	requests []provider.Request
}

func (f *fakeSummarizer) Name() string  { return "primary" }
func (f *fakeSummarizer) Model() string { return "test-model" }

func (f *fakeSummarizer) Stream(_ context.Context, req provider.Request) (<-chan provider.Event, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	reply, err, u, midErr := f.reply, f.err, f.usage, f.midErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	ch := make(chan provider.Event, 2)
	ch <- provider.Event{Type: provider.EventText, Delta: reply}
	if midErr != nil {
		ch <- provider.Event{Type: provider.EventError, Err: midErr}
	} else {
		ch <- provider.Event{Type: provider.EventDone, FinishReason: "stop", Usage: &u}
	}
	close(ch)
	return ch, nil
}

func (f *fakeSummarizer) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// appendPlain appends n messages that alternate user and assistant, each with about 60
// characters.
func appendPlain(t *testing.T, st *sessions.Store, sessID string, from, n int) []int64 {
	t.Helper()
	ids := make([]int64, n)
	for i := range n {
		role := provider.RoleUser
		if (from+i)%2 == 1 {
			role = provider.RoleAssistant
		}
		id, err := st.Append(ctx, sessID, provider.Message{Role: role, Content: fmt.Sprintf("message %03d %s", from+i, strings.Repeat("z", 48))}, sessions.MessageMeta{})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}
	return ids
}

// compactorWithSession returns a Compactor, a session with n messages, and a summarizer
// that replies "S".
func compactorWithSession(t *testing.T, n int) (*Compactor, *sessions.Session, *fakeSummarizer) {
	t.Helper()
	d := dbtest.Open(t)
	st := sessions.New(d)
	sess, err := st.Create(ctx, sessions.Session{Key: "cli:test", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	appendPlain(t, st, sess.ID, 0, n)
	c := &Compactor{Store: st, DB: d, Cfg: config.Default().Context}
	return c, sess, &fakeSummarizer{reply: "S"}
}

// usageCall is one call of a provider.RecordUsage function.
type usageCall struct {
	sessionID, task string
	prov            provider.Provider
	out             provider.Result
}

// recordTo returns a provider.RecordUsage that appends each call to calls.
func recordTo(calls *[]usageCall) provider.RecordUsage {
	return func(_ context.Context, sessionID, task string, prov provider.Provider, out provider.Result) {
		*calls = append(*calls, usageCall{sessionID, task, prov, out})
	}
}

func TestCompactionRecordsTheSummaryCall(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.usage = provider.Usage{InputTokens: 1200, CacheReadTokens: 300, OutputTokens: 40}
	var got []usageCall
	c.Record = recordTo(&got)
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal(did, err)
	}
	if len(got) != 1 || got[0].sessionID != sess.ID || got[0].task != "compaction" || got[0].prov != fp ||
		got[0].out.Text != "S" || got[0].out.Usage.InputTokens != 1200 ||
		got[0].out.Usage.CacheReadTokens != 300 || got[0].out.Usage.OutputTokens != 40 {
		t.Fatalf("%+v", got)
	}
}

// A billed compaction call with an empty answer is recorded.
func TestCompactionRecordsAnEmptySummary(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.reply = "  "
	fp.usage = provider.Usage{InputTokens: 1200, OutputTokens: 1}
	var got []usageCall
	c.Record = recordTo(&got)
	if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil {
		t.Fatal(did, err)
	}
	if comps, _ := LoadCompactions(ctx, c.DB, sess.ID); len(comps) != 0 {
		t.Fatal("an empty summary must not be stored")
	}
	if len(got) != 1 || got[0].sessionID != sess.ID || got[0].task != "compaction" ||
		got[0].out.Usage.InputTokens != 1200 {
		t.Fatalf("%+v", got)
	}
}

func TestCompactionFailedCallRecordsNothing(t *testing.T) {
	for name, set := range map[string]func(*fakeSummarizer){
		"stream":  func(f *fakeSummarizer) { f.err = errors.New("summary down") },
		"collect": func(f *fakeSummarizer) { f.midErr = errors.New("stream cut") },
	} {
		t.Run(name, func(t *testing.T) {
			c, sess, fp := compactorWithSession(t, 80)
			set(fp)
			var got []usageCall
			c.Record = recordTo(&got)
			if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil {
				t.Fatal(did, err)
			}
			if len(got) != 0 {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// A nil Record records nothing, and the compaction still runs.
func TestCompactionNilRecord(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.reply = "  "
	if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil {
		t.Fatal(did, err)
	}
	fp.reply = "S"
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal(did, err)
	}
}

// viewOf returns the model view of the session.
func viewOf(t *testing.T, c *Compactor, sess *sessions.Session) []provider.Message {
	t.Helper()
	v, err := view(ctx, c, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]provider.Message, len(v))
	for i, sv := range v {
		out[i] = sv.Msg
	}
	return out
}

func summaries(view []provider.Message) int {
	n := 0
	for _, m := range view {
		if strings.HasPrefix(m.Content, SummaryPrefix) {
			n++
		}
	}
	return n
}

func TestCompactsAbove50PercentKeepsHeadTail(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80) // 80 messages, fake summarizer replies "S"
	did, err := maybe(ctx, c, sess, fp, 2000 /* small window */, false)
	if err != nil || !did {
		t.Fatal(did, err)
	}
	view := viewOf(t, c, sess)
	if view[3].Content != "[conversation summary]\nS" || len(view) != 3+1+20 {
		t.Fatal(len(view))
	}
	if !strings.HasPrefix(view[2].Content, "message 002") || !strings.HasPrefix(view[4].Content, "message 060") {
		t.Fatal(view[2].Content, view[4].Content)
	}
	stored, _ := c.Store.Messages(ctx, sess.ID)
	if len(stored) != 80 {
		t.Fatal("transcript unchanged")
	}
	comps, err := LoadCompactions(ctx, c.DB, sess.ID)
	if err != nil || len(comps) != 1 || comps[0].FromMessageID != stored[3].ID || comps[0].UptoMessageID != stored[59].ID {
		t.Fatalf("%+v %v", comps, err)
	}
	// The summary call sends the range only, with the summary prompt and no tools.
	req := fp.requests[0]
	if req.System != SummaryPrompt || len(req.Tools) != 0 || len(req.Messages) != 1 || req.MaxTokens <= 0 {
		t.Fatalf("%+v", req)
	}
	body := req.Messages[0].Content
	if !strings.Contains(body, "message 003") || !strings.Contains(body, "message 059") ||
		strings.Contains(body, "message 002") || strings.Contains(body, "message 060") {
		t.Fatal(body)
	}
}

func TestBelowThresholdNoop(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	did, err := maybe(ctx, c, sess, fp, 1_000_000, false)
	if err != nil || did || fp.calls() != 0 {
		t.Fatal(did, err, fp.calls())
	}
}

func TestForceCompacts(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	did, err := maybe(ctx, c, sess, fp, 1_000_000, true)
	if err != nil || !did || summaries(viewOf(t, c, sess)) != 1 {
		t.Fatal(did, err)
	}
}

func TestTooFewMessagesNoop(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 22)
	did, err := maybe(ctx, c, sess, fp, 100, true)
	if err != nil || did || fp.calls() != 0 {
		t.Fatal(did, err)
	}
}

func TestFailureThreeTimesTellsUser(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.err = errors.New("summary down")
	for i := 1; i <= 2; i++ {
		did, err := maybe(ctx, c, sess, fp, 2000, false)
		if did || err != nil {
			t.Fatal(i, did, err)
		}
	}
	did, err := maybe(ctx, c, sess, fp, 2000, false)
	if did || err == nil || !strings.Contains(err.Error(), "compaction failed 3 times") || !errors.Is(err, ErrCompactionFailed) {
		t.Fatal(did, err)
	}
	// A success resets the count.
	fp.err = nil
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal(did, err)
	}
	if summaries(viewOf(t, c, sess)) != 1 {
		t.Fatal("one summary")
	}
}

func TestEmptySummaryIsFailure(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.reply = "  "
	if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil {
		t.Fatal(did, err)
	}
	if comps, _ := LoadCompactions(ctx, c.DB, sess.ID); len(comps) != 0 {
		t.Fatal("an empty summary must not be stored")
	}
}

func TestOnCompactHookCalledWithFullView(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	type call struct {
		view       []provider.Message
		start, end int
	}
	got := make(chan call, 1)
	c.OnCompact = func(_ context.Context, s *sessions.Session, view []provider.Message, start, end int, _ []string) {
		got <- call{view, start, end}
	}
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal(did, err)
	}
	select {
	case g := <-got:
		if len(g.view) != 80 || g.start != 3 || g.end != 60 || !strings.HasPrefix(g.view[79].Content, "message 079") {
			t.Fatal(len(g.view), g.start, g.end)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnCompact was not called")
	}
}

func TestOutsideIn(t *testing.T) {
	row := func(id int64, src ...string) sessions.StoredMessage {
		return sessions.StoredMessage{ID: id, Meta: sessions.MessageMeta{Outside: src}}
	}
	stored := []sessions.StoredMessage{row(1), row(2, "web_fetch"), row(3, "mcp_github_search", "web_fetch"), row(4), row(5, "terminal:curl")}
	if got := OutsideIn(stored, 2, 4); !reflect.DeepEqual(got, []string{"mcp_github_search", "web_fetch"}) {
		t.Fatal(got)
	}
	if got := OutsideIn(stored, 1, 1); got != nil {
		t.Fatal(got)
	}
	if got := OutsideIn(stored, 1, 5); !reflect.DeepEqual(got, []string{"mcp_github_search", "terminal:curl", "web_fetch"}) {
		t.Fatal(got)
	}
}

func TestOnCompactGetsOutsideUnion(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	if _, err := c.DB.ExecContext(ctx, `UPDATE messages SET outside = 'web_fetch' WHERE id = 10`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DB.ExecContext(ctx, `UPDATE messages SET outside = 'mcp_x' WHERE id = 80`); err != nil {
		t.Fatal(err)
	}
	var got []string
	c.OnCompact = func(_ context.Context, _ *sessions.Session, _ []provider.Message, _, _ int, outside []string) {
		got = outside
	}
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal(did, err)
	}
	if !reflect.DeepEqual(got, []string{"web_fetch"}) {
		t.Fatal(got)
	}
}

func TestOnCompactRunsAfterTheSummaryIsSaved(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	saved := -1
	c.OnCompact = func(context.Context, *sessions.Session, []provider.Message, int, int, []string) {
		comps, err := LoadCompactions(ctx, c.DB, sess.ID)
		if err != nil {
			t.Error(err)
		}
		saved = len(comps)
	}
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal(did, err)
	}
	if saved != 1 {
		t.Fatal("OnCompact must run after the save and before Maybe returns:", saved)
	}
}

func TestOnCompactRunsOnceForTheSavedRange(t *testing.T) {
	// One failure keeps the failure count. maxFailures failures reset it.
	for _, failures := range []int{1, maxFailures} {
		t.Run(fmt.Sprint(failures), func(t *testing.T) { onCompactAfterFailures(t, failures) })
	}
}

// onCompactAfterFailures fails the summary n times, adds 20 messages, and then compacts.
// It checks that OnCompact ran one time, for the range of the saved compaction.
func onCompactAfterFailures(t *testing.T, n int) {
	c, sess, fp := compactorWithSession(t, 80)
	type call struct {
		view       []provider.Message
		start, end int
	}
	var (
		mu    sync.Mutex
		calls []call
	)
	c.OnCompact = func(_ context.Context, _ *sessions.Session, view []provider.Message, start, end int, _ []string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, call{view, start, end})
	}
	fp.err = errors.New("summary down")
	for i := 1; i <= n; i++ {
		if did, _ := maybe(ctx, c, sess, fp, 2000, false); did {
			t.Fatal(i, "a failed summary must not compact")
		}
	}
	// The session grows before the next attempt, so the range moves.
	appendPlain(t, c.Store, sess.ID, 80, 20)
	fp.err = nil
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal(did, err)
	}
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatal("one review for each compaction that is saved:", len(calls))
	}
	stored, _ := c.Store.Messages(ctx, sess.ID)
	comps, err := LoadCompactions(ctx, c.DB, sess.ID)
	if err != nil || len(comps) != 1 {
		t.Fatalf("%+v %v", comps, err)
	}
	content := map[int64]string{}
	for _, m := range stored {
		content[m.ID] = m.Msg.Content
	}
	g := calls[0]
	if len(g.view) != 100 || g.view[g.start].Content != content[comps[0].FromMessageID] ||
		g.view[g.end-1].Content != content[comps[0].UptoMessageID] {
		t.Fatal("the review must cover the saved range:", len(g.view), g.start, g.end, comps[0].FromMessageID, comps[0].UptoMessageID)
	}
}

func TestSecondCompactionSummarizesPreviousSummary(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	if did, _ := maybe(ctx, c, sess, fp, 2000, false); !did {
		t.Fatal("first")
	}
	first, _ := LoadCompactions(ctx, c.DB, sess.ID)
	appendPlain(t, c.Store, sess.ID, 80, 40)
	fp.reply = "S2"
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal("second", err)
	}
	view := viewOf(t, c, sess)
	if summaries(view) != 1 || view[3].Content != SummaryPrefix+"S2" || len(view) != 3+1+20 {
		t.Fatal(len(view), summaries(view))
	}
	if body := fp.requests[1].Messages[0].Content; !strings.Contains(body, "PREVIOUS SUMMARY") || !strings.Contains(body, "\nS\n") {
		t.Fatal(body)
	}
	all, _ := LoadCompactions(ctx, c.DB, sess.ID)
	if len(all) != 2 || all[1].FromMessageID != first[0].FromMessageID {
		t.Fatalf("%+v", all)
	}
}

func TestLatestCompactionGivesOnlyTheNewest(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	if latest, err := LatestCompaction(ctx, c.DB, sess.ID); err != nil || len(latest) != 0 {
		t.Fatal(latest, err)
	}
	if did, _ := maybe(ctx, c, sess, fp, 2000, false); !did {
		t.Fatal("first")
	}
	appendPlain(t, c.Store, sess.ID, 80, 40)
	fp.reply = "S2"
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal("second", err)
	}
	all, _ := LoadCompactions(ctx, c.DB, sess.ID)
	latest, err := LatestCompaction(ctx, c.DB, sess.ID)
	if err != nil || len(all) != 2 || len(latest) != 1 || latest[0] != all[1] || latest[0].Summary != "S2" {
		t.Fatalf("%+v %+v %v", latest, all, err)
	}
}

func TestStaleProviderCountIgnoredAfterCompaction(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 79)
	// The last response reports a prompt over the threshold.
	if _, err := c.Store.Append(ctx, sess.ID, provider.Message{Role: provider.RoleAssistant, Content: "big"},
		sessions.MessageMeta{Usage: provider.Usage{InputTokens: 1400, CacheReadTokens: 100}}); err != nil {
		t.Fatal(err)
	}
	if did, _ := maybe(ctx, c, sess, fp, 2000, false); !did {
		t.Fatal("the provider count is over the threshold")
	}
	// The count is from before the compaction, so the next check estimates the view.
	if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil {
		t.Fatal("no loop of compactions", did, err)
	}
}

// maybe reads the stored rows and runs the one entry point, as the old Maybe did.
func maybe(ctx context.Context, c *Compactor, s *sessions.Session, prov provider.Provider, window int, force bool) (bool, error) {
	stored, err := c.Store.Messages(ctx, s.ID)
	if err != nil {
		return false, err
	}
	res, _, err := c.Maybe(ctx, s, prov, window, force, stored, 0)
	return res.Replaced > 0, err
}

// view returns the stored view of the session with the latest compaction applied.
func view(ctx context.Context, c *Compactor, id string) ([]StoredView, error) {
	stored, err := c.Store.Messages(ctx, id)
	if err != nil {
		return nil, err
	}
	comps, err := LatestCompaction(ctx, c.DB, id)
	if err != nil {
		return nil, err
	}
	return BuildStoredView(stored, comps), nil
}

func TestMaybeCountsFixedPartsWithNoProviderCount(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 79)
	stored, err := c.Store.Messages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The messages alone are about 1500 tokens, below the threshold of 2000.
	if res, _, err := c.Maybe(ctx, sess, fp, 4000, false, stored, 0); res.Replaced > 0 || err != nil {
		t.Fatal("the messages alone must not compact", res, err)
	}
	// A large system prompt and large tool schemas move the request over the threshold.
	if res, _, err := c.Maybe(ctx, sess, fp, 4000, false, stored, 1000); res.Replaced == 0 || err != nil {
		t.Fatal("the system prompt and the schemas count", res, err)
	}
}

func TestMaybeReturnsTheCompactionsThatItRead(t *testing.T) {
	cases := []struct {
		name        string
		prior       bool  // compact one time before the check
		more        int   // messages to add after the prior compaction
		protectTail bool  // protect the last 21 messages, so the old summary is in the tail
		sumErr      error // the error of each summary call
		before      int   // failed checks before the check under test
		cancel      bool  // cancel the context of the check
		window      int
		force       bool
		wantDid     bool
		wantErr     bool
		wantLen     int // -1: comps must be nil
	}{
		{name: "no compaction, below the threshold", window: 1_000_000, wantLen: 0},
		{name: "old compaction, below the threshold", prior: true, window: 1_000_000, wantLen: 1},
		{name: "old compaction, no range to compact", prior: true, window: 2000, force: true, wantLen: 1},
		{name: "old summary in the protected tail", prior: true, protectTail: true, window: 2000, force: true, wantLen: 1},
		{name: "summary call fails", prior: true, more: 40, sumErr: errors.New("summary down"), window: 2000, wantLen: 1},
		{name: "third failure in a row", prior: true, more: 40, sumErr: errors.New("summary down"), before: 2, window: 2000, wantErr: true, wantLen: 1},
		{name: "compaction done", window: 2000, wantDid: true, wantLen: -1},
		{name: "read fails", prior: true, cancel: true, window: 2000, wantErr: true, wantLen: -1},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			c, sess, fp := compactorWithSession(t, 80)
			if tt.prior {
				if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
					t.Fatal("the prior compaction:", did, err)
				}
				appendPlain(t, c.Store, sess.ID, 80, tt.more)
			}
			if tt.protectTail {
				c.Cfg.ProtectFirstN, c.Cfg.ProtectLastN = 0, 21
			}
			fp.err = tt.sumErr
			stored, err := c.Store.Messages(ctx, sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			for range tt.before {
				if res, _, err := c.Maybe(ctx, sess, fp, tt.window, tt.force, stored, 0); res != (Result{}) || err != nil {
					t.Fatal("a failure before the limit:", res, err)
				}
			}
			cctx := ctx
			if tt.cancel {
				var cancel context.CancelFunc
				cctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			res, comps, err := c.Maybe(cctx, sess, fp, tt.window, tt.force, stored, 0)
			if did := res.Replaced > 0; did != tt.wantDid || (err != nil) != tt.wantErr {
				t.Fatal(res, err)
			}
			if !tt.wantDid && res != (Result{}) {
				t.Fatalf("no compaction must give the zero result: %+v", res)
			}
			if tt.wantErr && !tt.cancel && !errors.Is(err, ErrCompactionFailed) {
				t.Fatal(err)
			}
			if tt.wantLen < 0 {
				if comps != nil {
					t.Fatalf("comps must be nil: %+v", comps)
				}
				return
			}
			want, err := LatestCompaction(ctx, c.DB, sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(comps) != tt.wantLen || !reflect.DeepEqual(comps, want) {
				t.Fatalf("got %+v, want %+v", comps, want)
			}
		})
	}
}

// The result of a compaction tells the replaced messages and the view size before and after.
// TokensAfter is the size that the next automatic check measures for the new view.
func TestMaybeReturnsTheResult(t *testing.T) {
	for _, tt := range []struct {
		name   string
		prior  bool // compact one time before the check, so the old summary is in the range
		window int
		force  bool
	}{
		{name: "automatic", window: 2000},
		{name: "forced", window: 1_000_000, force: true},
		{name: "automatic after a prior compaction", prior: true, window: 2000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, sess, fp := compactorWithSession(t, 80)
			c.Todo = func(context.Context, string) string { return testSnap }
			if tt.prior {
				if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
					t.Fatal("the prior compaction:", did, err)
				}
				appendPlain(t, c.Store, sess.ID, 80, 40)
			}
			const fixed = 300
			stored, err := c.Store.Messages(ctx, sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			oldComps, err := LatestCompaction(ctx, c.DB, sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			oldView := BuildStoredView(stored, oldComps)
			res, comps, err := c.Maybe(ctx, sess, fp, tt.window, tt.force, stored, fixed)
			if err != nil || comps != nil {
				t.Fatal(res, comps, err)
			}
			newComps, err := LatestCompaction(ctx, c.DB, sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			newView := BuildStoredView(stored, newComps)
			want := Result{
				Replaced:     len(oldView) - len(newView) + 1,
				TokensBefore: ViewSize(0, 0, fixed, oldView),
				TokensAfter:  ViewSize(0, 0, fixed, newView),
			}
			if res != want || res.Replaced < 2 || res.TokensAfter >= res.TokensBefore {
				t.Fatalf("got %+v, want %+v", res, want)
			}
		})
	}
}

func TestMaybeEstimatesFixedFromTheProviderCount(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 79)
	stored, err := c.Store.Messages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	sent := make([]provider.Message, len(stored))
	for i, m := range stored {
		sent[i] = m.Msg
	}
	// The provider count holds the 79 messages and a system prompt and tools of 5000 tokens.
	const fixed = 5000
	last := EstimateChars(sent) + fixed
	if _, err := c.Store.Append(ctx, sess.ID, provider.Message{Role: provider.RoleAssistant, Content: "answer"},
		sessions.MessageMeta{Usage: provider.Usage{InputTokens: last}}); err != nil {
		t.Fatal(err)
	}
	stored, err = c.Store.Messages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	// With no remembered prompt shape, /compact gives fixed 0.
	res, _, err := c.Maybe(ctx, sess, fp, 1_000_000, true, stored, 0)
	if err != nil || res.Replaced == 0 {
		t.Fatal(res, err)
	}
	comps, err := LatestCompaction(ctx, c.DB, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := ViewSize(0, 0, fixed, BuildStoredView(stored, comps)); res.TokensAfter != want {
		t.Fatalf("after = %d, want %d with the estimated system prompt and tools", res.TokensAfter, want)
	}
}

func TestBuildStoredViewWithoutCompactionIsStored(t *testing.T) {
	stored := []sessions.StoredMessage{{ID: 1, Msg: provider.Message{Content: "a"}}, {ID: 2, Msg: provider.Message{Content: "b"}}}
	v := BuildStoredView(stored, nil)
	if len(v) != 2 || v[1].Msg.Content != "b" {
		t.Fatal(v)
	}
	v = BuildStoredView(stored, []Compaction{{ID: 1, FromMessageID: 2, UptoMessageID: 2, Summary: "x"}})
	if len(v) != 2 || v[1].Msg.Content != SummaryPrefix+"x" || v[1].Msg.Role != provider.RoleUser {
		t.Fatal(v)
	}
}

const testSnap = TodoSnapshotHeader + "\n- [ ] 3. Run the cron tests 20 times (pending)"

func TestCompactionAddsOneTodoSnapshot(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	var asked []string
	c.Todo = func(_ context.Context, id string) string { asked = append(asked, id); return testSnap }
	if did, err := maybe(ctx, c, sess, fp, 1_000_000, true); !did || err != nil {
		t.Fatal(did, err)
	}
	comps, _ := LoadCompactions(ctx, c.DB, sess.ID)
	if len(comps) != 1 || comps[0].Summary != "S\n\n"+testSnap || len(asked) != 1 || asked[0] != sess.ID {
		t.Fatalf("%+v %v", comps, asked)
	}
}

func TestCompactionWithNoOpenItemAddsNothing(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	c.Todo = func(context.Context, string) string { return "" }
	if did, _ := maybe(ctx, c, sess, fp, 1_000_000, true); !did {
		t.Fatal("no compaction")
	}
	if comps, _ := LoadCompactions(ctx, c.DB, sess.ID); comps[0].Summary != "S" {
		t.Fatalf("%q", comps[0].Summary)
	}
}

func TestSecondCompactionStripsTheOldSnapshot(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	c.Todo = func(context.Context, string) string { return testSnap }
	if did, _ := maybe(ctx, c, sess, fp, 2000, false); !did {
		t.Fatal("first")
	}
	appendPlain(t, c.Store, sess.ID, 80, 40)
	// The summary model copies the old snapshot into its reply.
	fp.reply = "S2\n\n" + TodoSnapshotHeader + "\n- [ ] 1. old item (pending)"
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal("second", err)
	}
	body := fp.requests[1].Messages[0].Content
	if !strings.Contains(body, "[PREVIOUS SUMMARY]:\nS\n") || strings.Contains(body, TodoSnapshotHeader) {
		t.Fatalf("the old snapshot must not go to the summary model: %q", body)
	}
	view := viewOf(t, c, sess)
	if summaries(view) != 1 {
		t.Fatal(summaries(view))
	}
	for _, m := range view {
		if strings.HasPrefix(m.Content, SummaryPrefix) && (m.Content != SummaryPrefix+"S2\n\n"+testSnap || strings.Count(m.Content, TodoSnapshotHeader) != 1) {
			t.Fatalf("%q", m.Content)
		}
	}
}

func TestStripTodoSnapshot(t *testing.T) {
	for in, want := range map[string]string{
		"S\n\n" + testSnap:                 "S",
		"S":                                "S",
		testSnap:                           "",
		"a\n" + TodoSnapshotHeader + "\nb": "a",
	} {
		if got := StripTodoSnapshot(in); got != want {
			t.Errorf("StripTodoSnapshot(%q) = %q, want %q", in, got, want)
		}
	}
}

// A compaction that leaves the view over the threshold counts one strike. At two strikes in
// a row, the automatic check stops, and only that check returns ErrCompactionStopped. A
// forced compaction still runs, and a view under the threshold clears the strikes, so a
// later stop gives a new error.
func TestCompactionStopsAfterTwoIneffectiveCompactions(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	next := 80
	more := func() {
		appendPlain(t, c.Store, sess.ID, next, 40)
		next += 40
	}
	// check reports whether a compaction ran, and whether the check returned the stop error.
	check := func(fixed int, force bool) (did, stopped bool) {
		t.Helper()
		stored, err := c.Store.Messages(ctx, sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		res, comps, err := c.Maybe(ctx, sess, fp, 4000, force, stored, fixed)
		if errors.Is(err, ErrCompactionStopped) {
			want, lerr := LatestCompaction(ctx, c.DB, sess.ID)
			if lerr != nil {
				t.Fatal(lerr)
			}
			if res != (Result{}) || len(comps) != 1 || !reflect.DeepEqual(comps, want) {
				t.Fatalf("the stop must give a zero result and the comps that it read: %+v %+v", res, comps)
			}
			return false, true
		}
		if err != nil {
			t.Fatal(err)
		}
		return res.Replaced > 0, false
	}
	// The fixed part alone (3000 tokens) is over the threshold of 2000, so no compaction
	// can bring the view under it.
	if did, stopped := check(3000, false); !did || stopped {
		t.Fatal("the first compaction must run")
	}
	more()
	if did, stopped := check(3000, false); !did || stopped {
		t.Fatal("one strike must not stop the compaction")
	}
	more()
	if did, stopped := check(3000, false); did || !stopped {
		t.Fatal("two strikes in a row must stop the automatic compaction with ErrCompactionStopped")
	}
	if did, stopped := check(3000, false); did || stopped {
		t.Fatal("the stop must stay, and the check after the stop must return no error")
	}
	if did, stopped := check(3000, true); !did || stopped {
		t.Fatal("a forced compaction must still run")
	}
	if did, stopped := check(0, false); did || stopped {
		t.Fatal("the view is under the threshold")
	}
	more()
	if did, stopped := check(3000, false); !did || stopped {
		t.Fatal("a view under the threshold must clear the strikes")
	}
	more()
	if did, stopped := check(3000, false); !did || stopped {
		t.Fatal("one strike after the clear must not stop the compaction")
	}
	more()
	if did, stopped := check(3000, false); did || !stopped {
		t.Fatal("a later stop must give a new ErrCompactionStopped")
	}
}

// deadlineSummarizer records the deadline of the summary call.
type deadlineSummarizer struct {
	*fakeSummarizer
	deadline time.Time
}

func (d *deadlineSummarizer) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	d.deadline, _ = ctx.Deadline()
	return d.fakeSummarizer.Stream(ctx, req)
}

func TestCompactionSummaryTimeoutFromConfig(t *testing.T) {
	for _, tc := range []struct {
		seconds int
		want    time.Duration
	}{{0, 5 * time.Minute}, {10, 10 * time.Second}} {
		c, sess, fp := compactorWithSession(t, 80)
		c.Cfg.SummaryTimeoutS = tc.seconds
		dp := &deadlineSummarizer{fakeSummarizer: fp}
		start := time.Now()
		if did, err := maybe(ctx, c, sess, dp, 2000, false); !did || err != nil {
			t.Fatal(did, err)
		}
		if got := dp.deadline.Sub(start); got < tc.want-time.Second || got > tc.want+time.Second {
			t.Fatalf("summary_timeout_s %d: the deadline is %v after the start, want %v", tc.seconds, got, tc.want)
		}
	}
}

func TestCompactionSummaryTokensFromConfig(t *testing.T) {
	// Window 2000: the trigger is 1000 tokens, and the ratio 0.2 gives 200 tokens.
	for _, tc := range []struct{ min, max, want int }{
		{0, 0, 2000},
		{100, 150, 150},
		{500, 12000, 500},
	} {
		c, sess, fp := compactorWithSession(t, 80)
		c.Cfg.SummaryMinTokens, c.Cfg.SummaryMaxTokens = tc.min, tc.max
		if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
			t.Fatal(did, err)
		}
		req := fp.requests[0]
		if req.MaxTokens != tc.want*13/10 || !strings.Contains(req.Messages[0].Content, fmt.Sprintf("Target about %d tokens.", tc.want)) {
			t.Fatalf("min %d, max %d: max tokens %d", tc.min, tc.max, req.MaxTokens)
		}
	}
}

func TestCompactionMaxFailuresFromConfig(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.err = errors.New("summary down")
	c.Cfg.CompactMaxFailures = 2
	if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil {
		t.Fatal(did, err)
	}
	did, err := maybe(ctx, c, sess, fp, 2000, false)
	if did || !errors.Is(err, ErrCompactionFailed) || !strings.Contains(err.Error(), "compaction failed 2 times") {
		t.Fatal(did, err)
	}
	c.Cfg.CompactMaxFailures = 0 // the const: 3
	for i := 1; i <= 2; i++ {
		if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil {
			t.Fatal(i, did, err)
		}
	}
	if _, err := maybe(ctx, c, sess, fp, 2000, false); !strings.Contains(fmt.Sprint(err), "compaction failed 3 times") {
		t.Fatal(err)
	}
}

func TestCompactionMaxIneffectiveFromConfig(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	c.Cfg.CompactMaxIneffective = 1
	var logs bytes.Buffer
	c.Log = slog.New(slog.NewTextHandler(&logs, nil))
	check := func() (bool, error) {
		t.Helper()
		stored, err := c.Store.Messages(ctx, sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		res, _, err := c.Maybe(ctx, sess, fp, 4000, false, stored, 3000)
		did := res.Replaced > 0
		if err != nil && !errors.Is(err, ErrCompactionStopped) {
			t.Fatal(err)
		}
		return did, err
	}
	if did, err := check(); !did || err != nil {
		t.Fatal("the first compaction must run", did, err)
	}
	appendPlain(t, c.Store, sess.ID, 80, 40)
	if did, err := check(); did || !errors.Is(err, ErrCompactionStopped) {
		t.Fatal("one strike must stop the automatic compaction with a limit of 1", did, err)
	}
	if !strings.Contains(logs.String(), "under the compaction trigger one time in a row") {
		t.Fatal(logs.String())
	}
	if did, err := check(); did || err != nil {
		t.Fatal("the stop error must come one time", did, err)
	}
}

func TestIneffectiveLimit(t *testing.T) {
	for set, want := range map[int]int{0: 2, 1: 1, 3: 3} {
		c := &Compactor{Cfg: config.ContextConfig{CompactMaxIneffective: set}}
		if got := c.IneffectiveLimit(); got != want {
			t.Errorf("compact_max_ineffective %d: IneffectiveLimit() = %d, want %d", set, got, want)
		}
	}
}

func TestTimesText(t *testing.T) {
	for n, want := range map[int]string{1: "one time", 2: "two times", 3: "3 times", 10: "10 times"} {
		if got := timesText(n); got != want {
			t.Errorf("timesText(%d) = %q, want %q", n, got, want)
		}
	}
}

// checkAt runs one automatic check of the session with a window of 1,000,000 tokens. The
// fixed part makes the view size exactly size tokens.
func checkAt(t *testing.T, c *Compactor, sess *sessions.Session, fp *fakeSummarizer, size int) (did bool, err error) {
	t.Helper()
	stored, err := c.Store.Messages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	comps, err := LatestCompaction(ctx, c.DB, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	fixed := size - StoredSize(stored, comps, 0)
	if fixed < 0 {
		t.Fatalf("the messages alone are over %d tokens", size)
	}
	res, _, err := c.Maybe(ctx, sess, fp, 1_000_000, false, stored, fixed)
	return res.Replaced > 0, err
}

// With a window of 1,000,000 and the threshold 0.5, the ratio trigger is 500000. A lower cap
// moves the trigger. A higher cap and a cap of 0 have no effect.
func TestCompactionCapTrigger(t *testing.T) {
	for _, tc := range []struct {
		name      string
		capTokens int
		at        int // the largest size that does not compact
	}{
		{"cap 200000", 200000, 200000},
		{"cap above the ratio trigger", 600000, 500000},
		{"cap 0", 0, 500000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, sess, fp := compactorWithSession(t, 80)
			c.Cfg.CompactAtTokens = tc.capTokens
			if got := c.TriggerFor(sess.ID, 1_000_000); got != tc.at {
				t.Fatalf("TriggerFor = %d, want %d", got, tc.at)
			}
			if did, err := checkAt(t, c, sess, fp, tc.at); did || err != nil {
				t.Fatal("a view at the trigger must not compact", did, err)
			}
			if did, err := checkAt(t, c, sess, fp, tc.at+1); !did || err != nil {
				t.Fatal("a view just above the trigger must compact", did, err)
			}
		})
	}
}

// The summary target follows the cap. The floor of 50000 applies only in config.Load, so
// the test sets Cfg directly.
func TestCompactionSummaryTargetFollowsTheCap(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	c.Cfg.CompactAtTokens = 20000
	if did, err := checkAt(t, c, sess, fp, 20001); !did || err != nil {
		t.Fatal(did, err)
	}
	req := fp.requests[0]
	if !strings.Contains(req.Messages[0].Content, "Target about 4000 tokens.") || req.MaxTokens != 5200 {
		t.Fatalf("max tokens %d, want 5200 and the target 4000", req.MaxTokens)
	}
}

// A session that is at 490000 tokens on a window of about 1M compacts at the next
// automatic check with the default config.
func TestCompactionDefaultCapCompactsALargeSession(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	if c.Cfg.CompactAtTokens != 200000 {
		t.Fatal("the default cap must be 200000:", c.Cfg.CompactAtTokens)
	}
	if did, err := checkAt(t, c, sess, fp, 490000); !did || err != nil {
		t.Fatal("the next automatic check must compact", did, err)
	}
}

// After the stop under the cap, the session falls back to the ratio trigger with its own
// strike count. A check that finds the view at or under the cap clears the fall back.
func TestCompactionCapStopFallsBackToTheRatio(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	c.Cfg.CompactAtTokens = 200000
	var logs bytes.Buffer
	c.Log = slog.New(slog.NewTextHandler(&logs, nil))
	next := 80
	more := func() {
		appendPlain(t, c.Store, sess.ID, next, 40)
		next += 40
	}
	// 300000 tokens is over the cap and under the ratio trigger of 500000.
	if did, err := checkAt(t, c, sess, fp, 300000); !did || err != nil {
		t.Fatal("the first compaction must run", did, err)
	}
	more()
	if did, err := checkAt(t, c, sess, fp, 300000); !did || err != nil {
		t.Fatal("one strike must not stop the compaction", did, err)
	}
	did, err := checkAt(t, c, sess, fp, 300000)
	if did || !errors.Is(err, ErrCompactionCapStopped) || !errors.Is(err, ErrCompactionStopped) {
		t.Fatal("two strikes under the cap must stop with ErrCompactionCapStopped and ErrCompactionStopped", did, err)
	}
	if !strings.Contains(logs.String(), "automatic compaction now waits for context.compact_threshold of the context window") {
		t.Fatal(logs.String())
	}
	if got := c.TriggerFor(sess.ID, 1_000_000); got != 500000 {
		t.Fatalf("after the cap stop, TriggerFor = %d, want the ratio trigger 500000", got)
	}
	if did, err := checkAt(t, c, sess, fp, 490000); did || err != nil {
		t.Fatal("under the ratio trigger, no compaction", did, err)
	}
	more()
	if did, err := checkAt(t, c, sess, fp, 500001); !did || err != nil {
		t.Fatal("compaction must run again at the ratio trigger", did, err)
	}
	if did, err := checkAt(t, c, sess, fp, 200000); did || err != nil {
		t.Fatal("a view at the cap must not compact", did, err)
	}
	if got := c.TriggerFor(sess.ID, 1_000_000); got != 200000 {
		t.Fatalf("a view at the cap must clear the fall back: TriggerFor = %d, want 200000", got)
	}
}

func TestCompactionSummarySendsTheSessionHeader(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal(did, err)
	}
	req := fp.requests[0]
	// The session id goes only to the OpenCode header. It is not a cache key.
	if req.Session != sess.ID || req.CacheKey != "" {
		t.Fatalf("session %q, cache key %q; want session %q and no cache key", req.Session, req.CacheKey, sess.ID)
	}
}

func TestLastPromptCountsCacheWrites(t *testing.T) {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	asst := func(id int64, u provider.Usage) sessions.StoredMessage {
		return sessions.StoredMessage{ID: id, Msg: provider.Message{Role: provider.RoleAssistant, Content: "a"},
			Meta: sessions.MessageMeta{Usage: u}, At: at}
	}
	cases := []struct {
		name   string
		stored []sessions.StoredMessage
		tokens int
		at     int64
	}{
		{"input, read, and write",
			[]sessions.StoredMessage{asst(5, provider.Usage{InputTokens: 100, CacheReadTokens: 300, CacheWriteTokens: 600})},
			1000, 4},
		// A response with only cache writes is the last prompt. It is not skipped.
		{"writes only",
			[]sessions.StoredMessage{asst(3, provider.Usage{InputTokens: 50}), asst(9, provider.Usage{CacheWriteTokens: 500})},
			500, 8},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tokens, atMsg := lastPrompt(c.stored, nil)
			if tokens != c.tokens || atMsg != c.at {
				t.Fatalf("got %d tokens at %d, want %d at %d", tokens, atMsg, c.tokens, c.at)
			}
		})
	}
}
