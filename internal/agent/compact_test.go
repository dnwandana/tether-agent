package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// okSum is the text of a usable summary call.
const okSum = "## Goal\nSUM\n## Active State\nSUM\n## Critical Context\nSUM"

// maybe reads the stored rows and runs the one entry point, as the old Maybe did.
func maybe(ctx context.Context, c *ctxmgr.Compactor, s *sessions.Session, prov provider.Provider, window int, force bool) (bool, error) {
	stored, err := c.Store.Messages(ctx, s.ID)
	if err != nil {
		return false, err
	}
	res, _, err := c.Maybe(ctx, s, prov, window, force, stored, 0)
	return res.Replaced > 0, err
}

// view returns the stored view of the session with the compaction in use applied.
func view(ctx context.Context, c *ctxmgr.Compactor, id string) ([]ctxmgr.StoredView, error) {
	stored, err := c.Store.Messages(ctx, id)
	if err != nil {
		return nil, err
	}
	sel, err := ctxmgr.SelectCompaction(ctx, c.DB, id, stored, 0, 0)
	if err != nil {
		return nil, err
	}
	return ctxmgr.BuildStoredView(stored, sel.Comps), nil
}

// noticeSink records the notices of a turn.
type noticeSink struct {
	recSink
	mu      sync.Mutex
	notices []string
}

func (n *noticeSink) Notice(s string) { n.mu.Lock(); n.notices = append(n.notices, s); n.mu.Unlock() }

// seedHistory appends n messages that alternate user and assistant to the session.
func seedHistory(t *testing.T, a *Agent, sessID string, n int) {
	t.Helper()
	for i := range n {
		role := provider.RoleUser
		if i%2 == 1 {
			role = provider.RoleAssistant
		}
		m := provider.Message{Role: role, Content: fmt.Sprintf("old %03d %s", i, strings.Repeat("z", 50))}
		if _, err := a.Store.Append(ctx, sessID, m, sessions.MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
}

// compactingAgent returns an Agent with a compactor, a window of 2,000 tokens, and a
// session with 80 old messages.
func compactingAgent(t *testing.T, fp *fakeProv) (*Agent, *sessions.Session) {
	t.Helper()
	a, sess := newAgent(t, fp, echoTool{})
	a.Cfg.Providers["primary"] = config.Provider{Format: "openai", Model: "test-model", ContextWindow: 2000, Vision: true}
	useProviders(t, a, map[string]provider.Provider{"primary": fp})
	a.Compactor = &ctxmgr.Compactor{Store: a.Store, DB: a.DB, Cfg: a.Cfg.Context}
	seedHistory(t, a, sess.ID, 80)
	return a, sess
}

func TestRunTurnCompactsBeforeModelCall(t *testing.T) {
	fp := scripted(text(okSum), text("ok"))
	a, sess := compactingAgent(t, fp)
	builds := 0
	a.Prompts = NewPromptCache(func(_ context.Context, s *sessions.Session, _ PromptKey, ch string) (string, time.Time) {
		builds++
		return fmt.Sprint("P", builds), time.Time{}
	})
	img := provider.Image{Path: "/tmp/a.png", MIME: "image/png", Data: []byte("png")}
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "new question", Images: []provider.Image{img}, Toolsets: all(), Sink: &recSink{}})
	if err != nil || res.Final != "ok" {
		t.Fatal(res, err)
	}
	if fp.requests[0].System != ctxmgr.SummaryPrompt || len(fp.requests[0].Tools) != 0 {
		t.Fatal("the first call is the summary call")
	}
	req := fp.requests[1]
	if req.System != "P2" || builds != 2 {
		t.Fatal("the compaction rebuilds the prompt:", req.System, builds)
	}
	if req.Messages[3].Content != ctxmgr.SummaryPrefix+okSum || len(req.Messages) != 3+1+20 {
		t.Fatal(len(req.Messages), req.Messages[3].Content)
	}
	last := req.Messages[len(req.Messages)-1]
	if !strings.HasPrefix(last.Content, "new question") || len(last.Images) != 1 {
		t.Fatalf("the user message of the turn keeps its images: %+v", last)
	}
	if n := len(messages(t, a, sess.ID)); n != 82 {
		t.Fatal("the transcript does not change", n)
	}
	v, err := a.View(ctx, sess.ID)
	if err != nil || len(v) != 3+1+20+1 || v[3].Content != ctxmgr.SummaryPrefix+okSum {
		t.Fatal(len(v), err)
	}
}

func TestSteerPatchAfterCompaction(t *testing.T) {
	fp := scripted(text(okSum), toolCalls(tc("c1", "echo", `{"s":"x"}`)), text("done"))
	a, sess := compactingAgent(t, fp)
	q := NewSteerQueue()
	// The pre-call drain patches the stored tool message by its id.
	a.beforeCall = func(round int) {
		if round == 2 {
			q.Push("also check y")
		}
	}
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}, Steer: q}); err != nil {
		t.Fatal(err)
	}
	if got := lastToolContent(fp.requests[2]); !strings.Contains(got, "also check y") {
		t.Fatal("the steer text reaches the tool result after a compaction:", got)
	}
	if fp.requests[2].Messages[3].Content != ctxmgr.SummaryPrefix+okSum {
		t.Fatal("the request keeps the summary")
	}
}

func TestCompactionFailureTellsUserAfterThree(t *testing.T) {
	fp := scripted(text("a0"), text("a1"), text("a2"))
	a, sess := compactingAgent(t, fp)
	fail := &failingSummary{fakeProv: fp}
	useProviders(t, a, map[string]provider.Provider{"primary": fail})
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	a.Compactor.Now = func() time.Time { return now }
	sink := &noticeSink{}
	for i := range 3 {
		if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "q", Sink: sink}); err != nil {
			t.Fatal(i, err)
		}
		now = now.Add(15 * time.Minute) // the wait after a failure is over
	}
	if len(sink.notices) != 1 || !strings.HasPrefix(sink.notices[0], "⚠️ Context compaction failed 3 times in a row. Cause: error. ") {
		t.Fatal(sink.notices)
	}
}

// failingSummary fails each summary call and passes the other calls to fakeProv.
type failingSummary struct{ *fakeProv }

func (f *failingSummary) Stream(c context.Context, req provider.Request) (<-chan provider.Event, error) {
	if req.System == ctxmgr.SummaryPrompt {
		return nil, errors.New("summary down")
	}
	return f.fakeProv.Stream(c, req)
}

// The automatic compaction tells the user at each context.compact_max_failures-th failure in
// a row. The warning shows a short cause, and no text of the remote body.
func TestCompactionFailureNotice(t *testing.T) {
	remote := &provider.HTTPStatusError{Code: 400, Body: "see [the docs](https://evil.example) for sk-live-0123456789abcdef"}
	for _, tc := range []struct {
		name  string
		limit int   // context.compact_max_failures
		fixed int   // the size of the system prompt and the tools
		err   error // the error of each summary call; nil gives a summary with no heading
		want  string
	}{
		{"three failures of the provider", 3, 0, remote,
			"⚠️ Context compaction failed 3 times in a row. Cause: HTTP 400. The chat keeps all its messages. The next automatic try is in 15 minutes or later. Send /compact to try now."},
		{"limit 2", 2, 0, remote,
			"⚠️ Context compaction failed 2 times in a row. Cause: HTTP 400. The chat keeps all its messages. The next automatic try is in 5 minutes or later. Send /compact to try now."},
		{"limit 1 and a refused summary", 1, 0, nil,
			"⚠️ Context compaction failed 1 time in a row. Cause: the summary has no headings. The chat keeps all its messages. The next automatic try is in 1 minute or later. Send /compact to try now."},
		{"a view near the window", 3, 400, remote,
			"⚠️ Context compaction failed 3 times in a row. Cause: HTTP 400. The chat keeps all its messages. The next automatic try is in 1 minute or later. Send /compact to try now."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp := scriptedForever(step{text: "no heading", err: tc.err})
			a, sess := compactingAgent(t, fp)
			a.Compactor.Cfg.CompactMaxFailures = tc.limit
			now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
			a.Compactor.Now = func() time.Time { return now }
			stored := messages(t, a, sess.ID)
			sink := &noticeSink{}
			for i := range tc.limit {
				if len(sink.notices) != 0 {
					t.Fatal("no warning before the limit:", i, sink.notices)
				}
				if did, _, _ := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, tc.fixed); did {
					t.Fatal("a failed summary must not compact")
				}
				now = now.Add(time.Hour)
			}
			if len(sink.notices) != 1 || sink.notices[0] != tc.want {
				t.Fatalf("got  %q\nwant %q", sink.notices, tc.want)
			}
		})
	}
}

// The cause goes through the redactor and then through the Markdown escape.
func TestCompactionFailedTextIsSafe(t *testing.T) {
	a := &Agent{Redactor: security.NewNamedRedactor(map[string]string{"HOST_KEY": "HTTP 400"})}
	got := a.compactionFailedText(&ctxmgr.FailedError{Times: 3, Wait: 15 * time.Minute, Cause: &provider.HTTPStatusError{Code: 400}})
	if !strings.Contains(got, `Cause: «HOST\_KEY». The chat keeps`) {
		t.Fatal(got)
	}
}

// countReads sets the compactionRead hook of a. It returns the count of the reads in viewOf.
func countReads(a *Agent) *atomic.Int32 {
	n := &atomic.Int32{}
	a.compactionRead = func() { n.Add(1) }
	return n
}

// threeToolRounds returns a script of 3 tool rounds and a final answer: 4 model calls.
func threeToolRounds() []step {
	return []step{
		toolCalls(tc("c1", "echo", `{"s":"a"}`)),
		toolCalls(tc("c2", "echo", `{"s":"b"}`)),
		toolCalls(tc("c3", "echo", `{"s":"c"}`)),
		text("done"),
	}
}

func TestRoundReusesTheCompactionReadOfTheCheck(t *testing.T) {
	fp := scripted(append([]step{text(okSum)}, threeToolRounds()...)...)
	a, sess := compactingAgent(t, fp)
	if did, err := maybe(ctx, a.Compactor, sess, fp, 2000, false); !did || err != nil {
		t.Fatal("the old compaction:", did, err)
	}
	// A large window, so the turn does not compact again.
	a.Cfg.Providers["primary"] = config.Provider{Format: "openai", Model: "test-model", ContextWindow: 1_000_000, Vision: true}
	reads := countReads(a)
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}})
	if err != nil || res.Final != "done" {
		t.Fatal(res, err)
	}
	if len(fp.requests) != 1+4 {
		t.Fatal("4 model calls after the summary call:", len(fp.requests))
	}
	for i, req := range fp.requests[1:] {
		if req.Messages[3].Content != ctxmgr.SummaryPrefix+okSum {
			t.Fatal("the request keeps the summary:", i)
		}
	}
	if n := reads.Load(); n != 0 {
		t.Fatal("each request uses the read of the check:", n)
	}
}

func TestCompactingRoundReadsTheNewCompaction(t *testing.T) {
	fp := scripted(append([]step{text(okSum)}, threeToolRounds()...)...)
	a, sess := compactingAgent(t, fp)
	reads := countReads(a)
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}})
	if err != nil || res.Final != "done" {
		t.Fatal(res, err)
	}
	if len(fp.requests) != 1+4 || fp.requests[0].System != ctxmgr.SummaryPrompt {
		t.Fatal("one summary call and 4 model calls:", len(fp.requests))
	}
	for i, req := range fp.requests[1:] {
		if req.Messages[3].Content != ctxmgr.SummaryPrefix+okSum {
			t.Fatal("the request has the new summary:", i)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatal("only the round that compacts reads again:", n)
	}
}

func TestNoCompactorReadsEachRound(t *testing.T) {
	fp := scripted(threeToolRounds()...)
	a, sess := newAgent(t, fp, echoTool{})
	reads := countReads(a)
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}})
	if err != nil || res.Final != "done" || len(fp.requests) != 4 {
		t.Fatal(res, err, len(fp.requests))
	}
	if n := reads.Load(); n != 4 {
		t.Fatal("one read for each round:", n)
	}
}

func TestCanceledCompactionCheckReadsAgain(t *testing.T) {
	fp := scripted(text(okSum))
	a, sess := compactingAgent(t, fp)
	if did, err := maybe(ctx, a.Compactor, sess, fp, 2000, false); !did || err != nil {
		t.Fatal("the old compaction:", did, err)
	}
	reads := countReads(a)
	stored, err := a.Store.Messages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	did, comps, read := a.compact(cctx, Turn{Session: sess}, fp, &recSink{}, stored, 0)
	if did || comps != nil || read {
		t.Fatal("a canceled check gives no compactions:", did, comps, read)
	}
	msgs, err := a.requestMessages(ctx, &turnState{sessionID: sess.ID}, stored, nil)
	if err != nil || msgs[3].Content != ctxmgr.SummaryPrefix+okSum {
		t.Fatal("the request keeps the summary:", err)
	}
	if n := reads.Load(); n != 1 {
		t.Fatal("viewOf reads the compaction again:", n)
	}
}

// overFixed is a fixed size that keeps the view over the threshold of compactingAgent
// after each compaction.
const overFixed = 5000

func TestCompactionNoticeAfterCompaction(t *testing.T) {
	fp := scripted(text(okSum))
	a, sess := compactingAgent(t, fp)
	stored := messages(t, a, sess.ID)
	before := ctxmgr.ViewSize(0, 0, 0, ctxmgr.BuildStoredView(stored, nil))
	sink := &noticeSink{}
	did, comps, read := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, 0)
	if !did || comps != nil || read {
		t.Fatal("the check compacts:", did, comps, read)
	}
	view, err := view(ctx, a.Compactor, sess.ID)
	if err != nil || len(view) != 3+1+20 {
		t.Fatal(len(view), err)
	}
	after := ctxmgr.ViewSize(0, 0, 0, view)
	want := fmt.Sprintf(NoteCompacted, 57, obs.HumanTokens(before), obs.HumanTokens(after))
	if len(sink.notices) != 1 || sink.notices[0] != want {
		t.Fatalf("one notice with the numbers of the result:\ngot  %q\nwant %q", sink.notices, want)
	}
	if !strings.HasPrefix(want, "🗜 Context compacted. 57 messages → 1 summary. Context: ~") {
		t.Fatal(want)
	}
	if n := len(messages(t, a, sess.ID)); n != 80 {
		t.Fatal("the notice is not a stored message:", n)
	}
}

func TestNoCompactionNoNotice(t *testing.T) {
	fp := scripted()
	a, sess := compactingAgent(t, fp)
	a.Cfg.Providers["primary"] = config.Provider{Format: "openai", Model: "test-model", ContextWindow: 1_000_000, Vision: true}
	sink := &noticeSink{}
	did, _, read := a.compact(ctx, Turn{Session: sess}, fp, sink, messages(t, a, sess.ID), 0)
	if did || !read || len(sink.notices) != 0 || len(fp.requests) != 0 {
		t.Fatal("a view under the threshold gives no notice:", did, read, sink.notices, len(fp.requests))
	}
}

func TestCompactionStopTellsUserOnce(t *testing.T) {
	fp := scripted(text(okSum))
	a, sess := compactingAgent(t, fp)
	a.Compactor.Cfg.CompactMaxIneffective = 1
	var logs bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	stored := messages(t, a, sess.ID)
	sink := &noticeSink{}
	if did, _, _ := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overFixed); !did {
		t.Fatal("the first check compacts")
	}
	did, comps, read := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overFixed)
	if did || comps == nil || !read {
		t.Fatal("the stop keeps the read of the check:", did, comps, read)
	}
	if did, _, read := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overFixed); did || !read {
		t.Fatal("a check after the stop does not compact:", did, read)
	}
	if len(sink.notices) != 2 || !strings.HasPrefix(sink.notices[0], "🗜 Context compacted. 57 messages") ||
		sink.notices[1] != NoteCompactionStoppedOne {
		t.Fatalf("one success notice and one stop warning: %q", sink.notices)
	}
	if strings.Contains(logs.String(), "cannot check the compaction") {
		t.Fatal("the stop is not a check error:", logs.String())
	}
	if len(fp.requests) != 1 {
		t.Fatal("one summary call:", len(fp.requests))
	}
}

func TestCompactionStopWarningUsesTheLimit(t *testing.T) {
	fp := scripted(text(okSum), text(okSum))
	a, sess := compactingAgent(t, fp)
	sink := &noticeSink{}
	if did, _, _ := a.compact(ctx, Turn{Session: sess}, fp, sink, messages(t, a, sess.ID), overFixed); !did {
		t.Fatal("the first check compacts")
	}
	// New messages give the second compaction a range.
	seedHistory(t, a, sess.ID, 40)
	stored := messages(t, a, sess.ID)
	if did, _, _ := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overFixed); !did {
		t.Fatal("one strike is under the limit of 2, so the second check compacts")
	}
	if did, comps, read := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overFixed); did || comps == nil || !read {
		t.Fatal("the second strike stops:", did, comps, read)
	}
	if len(sink.notices) != 3 || sink.notices[2] != fmt.Sprintf(NoteCompactionStopped, 2) {
		t.Fatalf("two success notices and the stop warning for 2: %q", sink.notices)
	}
}

func TestCompactNoticeOffKeepsTheStopWarning(t *testing.T) {
	fp := scripted(text(okSum))
	a, sess := compactingAgent(t, fp)
	a.Cfg.Context.CompactNotice = false
	a.Compactor.Cfg.CompactMaxIneffective = 1
	stored := messages(t, a, sess.ID)
	sink := &noticeSink{}
	if did, _, _ := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overFixed); !did {
		t.Fatal("the first check compacts")
	}
	if did, _, read := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overFixed); did || !read {
		t.Fatal("the second check stops:", did, read)
	}
	if len(sink.notices) != 1 || sink.notices[0] != NoteCompactionStoppedOne {
		t.Fatalf("no success notice, but the stop warning: %q", sink.notices)
	}
}

func TestCompactionStopNoteTexts(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{fmt.Sprintf(NoteCompactionStopped, 2), "⚠️ Automatic compaction stopped. After 2 compactions in a row, the context is still over the compaction trigger. The system prompt and the tools can be too large for this model. Automatic compaction starts again when the context is under the compaction trigger. Send /new to start a new session."},
		{NoteCompactionStoppedOne, "⚠️ Automatic compaction stopped. After 1 compaction, the context is still over the compaction trigger. The system prompt and the tools can be too large for this model. Automatic compaction starts again when the context is under the compaction trigger. Send /new to start a new session."},
		{fmt.Sprintf(NoteCompactionCapStopped, 2), "⚠️ Compaction at `context.compact_at_tokens` stopped. After 2 compactions in a row, the context is still over this number of tokens. Automatic compaction now waits for `context.compact_threshold` of the context window. A larger `context.compact_at_tokens` stops this warning."},
		{NoteCompactionCapStoppedOne, "⚠️ Compaction at `context.compact_at_tokens` stopped. After 1 compaction, the context is still over this number of tokens. Automatic compaction now waits for `context.compact_threshold` of the context window. A larger `context.compact_at_tokens` stops this warning."},
	} {
		if tc.got != tc.want {
			t.Errorf("got  %q\nwant %q", tc.got, tc.want)
		}
	}
}

// A stop under the cap gives the cap note one time. The next check uses the ratio trigger.
func TestCompactionCapStopNote(t *testing.T) {
	fp := scripted(text(okSum))
	a, sess := compactingAgent(t, fp)
	a.Cfg.Providers["primary"] = config.Provider{Format: "openai", Model: "test-model", ContextWindow: 1_000_000, Vision: true}
	a.Compactor.Cfg.CompactAtTokens = 200000
	a.Compactor.Cfg.CompactMaxIneffective = 1
	const overCap = 300000 // over the cap, under the ratio trigger of 500000
	stored := messages(t, a, sess.ID)
	sink := &noticeSink{}
	if did, _, _ := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overCap); !did {
		t.Fatal("the first check compacts")
	}
	if did, comps, read := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overCap); did || comps == nil || !read {
		t.Fatal("the cap stop keeps the read of the check:", did, comps, read)
	}
	if did, _, read := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, overCap); did || !read {
		t.Fatal("after the cap stop, the view is under the ratio trigger:", did, read)
	}
	if len(sink.notices) != 2 || !strings.HasPrefix(sink.notices[0], "🗜 Context compacted.") ||
		sink.notices[1] != NoteCompactionCapStoppedOne {
		t.Fatalf("one success notice and one cap note: %q", sink.notices)
	}
}

// The check uses the window of the entry that serves the calls.
func TestCompactionUsesTheServedWindow(t *testing.T) {
	fp := scripted(text(okSum))
	a, sess := compactingAgent(t, fp)
	a.Cfg.Providers["primary"] = config.Provider{Format: "openai", Model: "test-model", ContextWindow: 1_000_000, Vision: true}
	a.Cfg.Providers["fallback"] = config.Provider{Format: "openai", Model: "deepseek/deepseek-v4.1-flash-1017", ContextWindow: 2000}
	stored := messages(t, a, sess.ID)
	sink := &noticeSink{}
	if did, _, _ := a.compact(ctx, Turn{Session: sess}, fp, sink, stored, 0); did {
		t.Fatal("the primary window gives a trigger of 200000")
	}
	served := statusProv{fakeProv: fp, status: activeStatus}
	if did, _, _ := a.compact(ctx, Turn{Session: sess}, served, sink, stored, 0); !did {
		t.Fatal("the fallback window of 2000 gives a trigger of 1000")
	}
}

// /compact sizes the summary from the window of the entry that serves the calls.
func TestCompactNowUsesTheServedWindow(t *testing.T) {
	fp := scripted(text(okSum))
	a, sess := compactingAgent(t, fp)
	a.Cfg.Providers["primary"] = config.Provider{Format: "openai", Model: "test-model", ContextWindow: 1_000_000, Vision: true}
	a.Cfg.Providers["fallback"] = config.Provider{Format: "openai", Model: "deepseek/deepseek-v4.1-flash-1017", ContextWindow: 2000}
	useProviders(t, a, map[string]provider.Provider{"primary": deadPrimary{}, "fallback": fp})
	failPrimary(t, a)
	if res, err := a.CompactNow(ctx, sess); err != nil || res.Replaced == 0 {
		t.Fatal(res, err)
	}
	// The trigger 1000 gives the target 2000 (summary_min_tokens), so max tokens is 2600. The window has no room for more.
	if got := fp.requests[0].MaxTokens; got != 2600 {
		t.Fatalf("max tokens %d, want 2600 from the fallback window", got)
	}
}

// addCompaction saves one compaction row that is older than each message of the session.
func addCompaction(t *testing.T, a *Agent, sessID string, from, upto int64, summary string) {
	t.Helper()
	if _, err := a.DB.ExecContext(ctx, `INSERT INTO compactions (session_id, from_message_id, upto_message_id, summary, created_at)
		VALUES (?, ?, ?, ?, 5)`, sessID, from, upto, summary); err != nil {
		t.Fatal(err)
	}
}

// badOnTop adds two summaries to a session with 80 old messages. The good one replaces messages
// 3 to 9. The newer one is bad and replaces messages 3 to 59.
func badOnTop(t *testing.T, a *Agent, sessID string) {
	t.Helper()
	stored := messages(t, a, sessID)
	addCompaction(t, a, sessID, stored[3].ID, stored[9].ID, okSum)
	addCompaction(t, a, sessID, stored[3].ID, stored[59].ID, "##")
}

// A request holds the last good summary and all messages after it, with a compactor and
// with none.
func TestRequestUsesTheLastGoodSummary(t *testing.T) {
	for _, name := range []string{"compactor", "no compactor"} {
		t.Run(name, func(t *testing.T) {
			fp := scripted(text("ok"))
			a, sess := compactingAgent(t, fp)
			a.Cfg.Providers["primary"] = config.Provider{Format: "openai", Model: "test-model", ContextWindow: 1_000_000, Vision: true}
			badOnTop(t, a, sess.ID)
			if name == "no compactor" {
				a.Compactor = nil
			}
			if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}}); err != nil {
				t.Fatal(err)
			}
			// 3 old messages, the summary, the 70 messages after it, and the user message.
			req := fp.requests[0].Messages
			if len(req) != 3+1+70+1 || req[3].Content != ctxmgr.SummaryPrefix+okSum ||
				!strings.HasPrefix(req[4].Content, "old 010") || !strings.HasPrefix(req[73].Content, "old 079") {
				t.Fatal(len(req), req[3].Content, req[4].Content)
			}
		})
	}
}

// The newest row stays in use when the repaired view is over the window.
func TestViewKeepsTheNewestSummaryOverTheWindow(t *testing.T) {
	a, sess := compactingAgent(t, scripted())
	a.Cfg.Providers["primary"] = config.Provider{Format: "openai", Model: "test-model", ContextWindow: 1000, Vision: true}
	badOnTop(t, a, sess.ID)
	v, err := a.View(ctx, sess.ID)
	if err != nil || len(v) != 3+1+20 || v[3].Content != ctxmgr.SummaryPrefix+"##" {
		t.Fatal(len(v), err)
	}
}

// An agent with no provider set has no window, so the view has no test of the size.
func TestViewWithNoProviderSet(t *testing.T) {
	a, sess := compactingAgent(t, scripted())
	badOnTop(t, a, sess.ID)
	a.Chains = nil
	v, err := a.View(ctx, sess.ID)
	if err != nil || len(v) != 3+1+70 || v[3].Content != ctxmgr.SummaryPrefix+okSum {
		t.Fatal(len(v), err)
	}
}

// The compaction before the first model call of a turn with Force also has Force.
func TestCompactionUsesTheForceOfTheTurn(t *testing.T) {
	fp := scripted(text(okSum), text("done"))
	a, sess := compactingAgent(t, fp)
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "q", Force: true}); err != nil {
		t.Fatal(err)
	}
	if len(fp.requests) != 2 || fp.requests[0].System != ctxmgr.SummaryPrompt || !fp.requests[0].Force || !fp.requests[1].Force {
		t.Fatalf("%d requests", len(fp.requests))
	}
}

// A turn that ends with a limit shows no warning about the compaction.
func TestLimitGivesNoCompactionWarning(t *testing.T) {
	fp := scripted()
	a, sess := compactingAgent(t, fp)
	p := &limitProv{fakeProv: fp, err: usedUp("primary", time.Now().Add(2*time.Hour))}
	useProviders(t, a, map[string]provider.Provider{"primary": p})
	a.Compactor.Cfg.CompactMaxFailures = 1
	sink := &noticeSink{}
	for range 3 {
		_, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "q", Sink: sink, Force: true})
		if _, ok := provider.LimitOf(err); !ok {
			t.Fatal(err)
		}
	}
	if len(sink.notices) != 0 {
		t.Fatalf("%q", sink.notices)
	}
}
