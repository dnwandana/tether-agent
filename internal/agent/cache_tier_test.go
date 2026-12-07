package agent

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// tierBase is the start time of the tier clock in the tests.
var tierBase = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

// setTierNow makes tierNow return *now until the test ends. The test moves the clock
// through the returned pointer.
func setTierNow(t *testing.T, start time.Time) *time.Time {
	t.Helper()
	now := start
	tierNow = func() time.Time { return now }
	t.Cleanup(func() { tierNow = time.Now })
	return &now
}

func TestCacheTiersGap(t *testing.T) {
	if cacheTierGap != 300*time.Second || cacheTierLimit != 256 {
		t.Fatal(cacheTierGap, cacheTierLimit)
	}
	now := setTierNow(t, tierBase)
	var c cacheTiers
	if got := c.TTL("s1", 1); got != "" {
		t.Fatalf("the first call of a session: %q", got)
	}
	*now = now.Add(299 * time.Second)
	if got := c.TTL("s1", 1); got != "" {
		t.Fatalf("a gap of 299 s keeps 5m: %q", got)
	}
	*now = now.Add(cacheTierGap)
	if got := c.TTL("s1", 1); got != provider.TTL1h {
		t.Fatalf("a gap of 300 s at round 1 moves to 1h: %q", got)
	}
	*now = now.Add(time.Second)
	if got := c.TTL("s1", 2); got != provider.TTL1h {
		t.Fatalf("the flag stays: %q", got)
	}
	if got := c.Peek("s1"); got != provider.TTL1h {
		t.Fatalf("Peek: %q", got)
	}
}

func TestCacheTiersGapOnlyAtRoundOne(t *testing.T) {
	now := setTierNow(t, tierBase)
	var c cacheTiers
	c.TTL("s1", 1)
	*now = now.Add(10 * time.Minute)
	if got := c.TTL("s1", 2); got != "" {
		t.Fatalf("a long tool round inside a turn must not move the session: %q", got)
	}
	*now = now.Add(time.Second)
	if got := c.TTL("s1", 1); got != "" {
		t.Fatalf("round 2 stored its call time, so the gap is 1 s: %q", got)
	}
}

func TestCacheTiersPeekStoresNothing(t *testing.T) {
	now := setTierNow(t, tierBase)
	var c cacheTiers
	if got := c.Peek("p"); got != "" {
		t.Fatalf("Peek of an unknown session: %q", got)
	}
	*now = now.Add(time.Hour)
	if got := c.TTL("p", 1); got != "" {
		t.Fatalf("Peek must not store a call time: %q", got)
	}
}

func TestCacheTiersBounded(t *testing.T) {
	now := setTierNow(t, tierBase)
	var c cacheTiers
	c.TTL("old", 1)
	*now = now.Add(cacheTierGap)
	if c.TTL("old", 1) != provider.TTL1h {
		t.Fatal("setup: old must be on 1h")
	}
	for i := range cacheTierLimit {
		*now = now.Add(time.Second)
		c.TTL(fmt.Sprintf("s%d", i), 1)
	}
	if got := c.Peek("old"); got != "" {
		t.Fatalf("the entry with the oldest call time goes out first: %q", got)
	}
	*now = now.Add(time.Second)
	c.TTL("new", 1)
	*now = now.Add(cacheTierGap)
	if got := c.TTL("new", 1); got != provider.TTL1h {
		t.Fatalf("a new session in a full table: %q", got)
	}
	if len(c.entries) != cacheTierLimit {
		t.Fatalf("%d entries, want %d", len(c.entries), cacheTierLimit)
	}
}

// cacheTTLs returns the CacheTTL of each recorded request.
func cacheTTLs(fp *fakeProv) []string {
	out := make([]string, len(fp.requests))
	for i, r := range fp.requests {
		out[i] = r.CacheTTL
	}
	return out
}

// runTurns runs one turn for each text in s.
func runTurns(t *testing.T, a *Agent, s *sessions.Session, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if _, err := a.RunTurn(ctx, Turn{Session: s, UserText: text, Toolsets: all(), Sink: &recSink{}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRoundCacheTTLAuto(t *testing.T) {
	now := setTierNow(t, tierBase)
	fp := scripted(text("1"), text("2"), toolCalls(tc("c1", "echo", `{"s":"x"}`)), text("3"), text("4"))
	a, sess := newAgent(t, fp, echoTool{})
	runTurns(t, a, sess, "one")
	*now = now.Add(299 * time.Second)
	runTurns(t, a, sess, "two")
	*now = now.Add(cacheTierGap)
	runTurns(t, a, sess, "three", "four")
	want := []string{"", "", provider.TTL1h, provider.TTL1h, provider.TTL1h}
	if got := cacheTTLs(fp); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRoundCacheTTLToolRoundGap(t *testing.T) {
	now := setTierNow(t, tierBase)
	fp := scripted(text("1"), toolCalls(tc("c1", "echo", `{"s":"x"}`)), text("2"), text("3"))
	a, sess := newAgent(t, fp, echoTool{})
	runTurns(t, a, sess, "one")
	// A long tool step: the clock moves 10 minutes between round 1 and round 2.
	fp.onRequest = func(i int) {
		if i == 1 {
			*now = now.Add(10 * time.Minute)
		}
	}
	runTurns(t, a, sess, "two")
	fp.onRequest = nil
	runTurns(t, a, sess, "three")
	want := []string{"", "", "", ""}
	if got := cacheTTLs(fp); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRoundCacheTTLMachineSession(t *testing.T) {
	now := setTierNow(t, tierBase)
	fp := scriptedForever(text("ok"))
	a, _ := newAgent(t, fp)
	cron, err := a.Store.Create(ctx, sessions.Session{Key: "cron:job", Source: "cron", Kind: "cron"})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		runTurns(t, a, cron, "run the job")
		*now = now.Add(10 * time.Minute)
	}
	a.Cfg.Provider.CacheTTL = "1h"
	runTurns(t, a, cron, "run the job")
	for i, ttl := range cacheTTLs(fp) {
		if ttl != "" {
			t.Fatalf("request %d of a cron session: %q, want 5m", i, ttl)
		}
	}
}

func TestRoundCacheTTLConfig(t *testing.T) {
	cases := []struct {
		value string
		want  []string
	}{
		{"1h", []string{provider.TTL1h, provider.TTL1h}},
		{"5m", []string{"", ""}},
		{"off", []string{"", ""}},
		{"", []string{"", provider.TTL1h}},
		{"auto", []string{"", provider.TTL1h}},
	}
	for _, c := range cases {
		now := setTierNow(t, tierBase)
		fp := scriptedForever(text("ok"))
		a, sess := newAgent(t, fp)
		a.Cfg.Provider.CacheTTL = c.value
		runTurns(t, a, sess, "one")
		*now = now.Add(cacheTierGap)
		runTurns(t, a, sess, "two")
		if got := cacheTTLs(fp); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("cache_ttl %q: got %q, want %q", c.value, got, c.want)
		}
	}
}

func TestReviewSendsParentCacheTTL(t *testing.T) {
	now := setTierNow(t, tierBase)
	a, sess, parentReq, _ := agentAfterTurn(t)
	fp := a.Chains.Raw["primary"].(*fakeProv)
	review := func() string {
		t.Helper()
		fp.script = []step{text("done")}
		if _, err := a.RunReview(ctx, ReviewRequest{Session: sess, View: reviewView(t, a, sess), System: parentReq.System,
			Tools: parentReq.Tools, Memory: true, Notify: func(string) {}}); err != nil {
			t.Fatal(err)
		}
		return fp.requests[len(fp.requests)-1].CacheTTL
	}
	if got := review(); got != "" {
		t.Fatalf("a review of a parent on 5m: %q", got)
	}
	*now = now.Add(cacheTierGap)
	if a.Tiers.TTL(sess.ID, 1) != provider.TTL1h {
		t.Fatal("setup: the parent must be on 1h")
	}
	if got := review(); got != provider.TTL1h {
		t.Fatalf("a review of a parent on 1h: %q", got)
	}
	// With cache_ttl 1h the parent sends 1h, so its review sends 1h too.
	b, bsess, bReq, _ := agentAfterTurn(t)
	b.Cfg.Provider.CacheTTL = "1h"
	bfp := b.Chains.Raw["primary"].(*fakeProv)
	bfp.script = []step{text("done")}
	if _, err := b.RunReview(ctx, ReviewRequest{Session: bsess, View: reviewView(t, b, bsess), System: bReq.System,
		Tools: bReq.Tools, Memory: true, Notify: func(string) {}}); err != nil {
		t.Fatal(err)
	}
	if got := bfp.requests[len(bfp.requests)-1].CacheTTL; got != provider.TTL1h {
		t.Fatalf("a review with cache_ttl 1h: %q", got)
	}
}

// TestCacheTiersParallelSessions runs turns of two sessions at the same time. Run it with
// -race.
func TestCacheTiersParallelSessions(t *testing.T) {
	fp := scriptedForever(text("ok"))
	a, s1 := newAgent(t, fp)
	s2, err := a.Store.Create(ctx, sessions.Session{Key: "cli:other", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, s := range []*sessions.Session{s1, s2} {
		wg.Go(func() {
			for range 20 {
				if _, err := a.RunTurn(ctx, Turn{Session: s, UserText: "hi", Sink: &recSink{}}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for range 4 {
		wg.Go(func() {
			for i := range 200 {
				a.Tiers.TTL(fmt.Sprintf("x%d", i%300), 1+i%2)
				a.Tiers.Peek(s1.ID)
			}
		})
	}
	wg.Wait()
	if len(fp.requests) != 40 {
		t.Fatalf("%d requests, want 40", len(fp.requests))
	}
}
