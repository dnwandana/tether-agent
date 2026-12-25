package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// failing returns a provider that fails before the first byte with HTTP code.
type failing struct {
	name  string
	code  int
	calls atomic.Int32
}

func (f *failing) Name() string  { return f.name }
func (f *failing) Model() string { return f.name + "-model" }
func (f *failing) Stream(context.Context, Request) (<-chan Event, error) {
	f.calls.Add(1)
	return nil, fmt.Errorf("provider %s: %w: %w", f.name, ErrBeforeFirstByte, &HTTPStatusError{Code: f.code})
}

// plain400 is a provider that fails with a plain HTTP 400, which is not a
// fallback trigger.
type plain400 struct{}

func (plain400) Name() string  { return "primary" }
func (plain400) Model() string { return "primary-model" }
func (plain400) Stream(context.Context, Request) (<-chan Event, error) {
	return nil, fmt.Errorf("provider primary: %w", &HTTPStatusError{Code: 400})
}

// clock is a fake time source for Health.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// chainOf returns a chain of ps with no pins and a quiet log.
func chainOf(h *Health, ps ...Provider) *Chain {
	var es []ChainEntry
	for _, p := range ps {
		es = append(es, ChainEntry{Name: p.Name(), P: p})
	}
	return NewChain(es, h, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// mustCollect streams req through p and fails the test on an error.
func mustCollect(t *testing.T, p Provider, req Request) Result {
	t.Helper()
	ch, err := p.Stream(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Collect(ch, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestChainMovesOnAndWaits(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h, _ := retryHealth(clk.now)
	a, b := &failing{name: "primary", code: 503}, &failing{name: "deepseek", code: 429}
	c := &stub{name: "openrouter"}
	ch := chainOf(h, a, b, c)
	r := mustCollect(t, ch, Request{})
	eq(t, r.Provider, "openrouter")
	st := ch.FallbackStatus()
	if !st.Active || st.FirstName != "primary" || st.FallbackName != "openrouter" || st.Cause != "HTTP 503" ||
		st.PrimaryModel != "primary-model" || st.FallbackModel != "stub-model" || !st.FailedAt.Equal(time.Unix(1000, 0)) {
		t.Fatalf("%+v", st)
	}
	clk.add(30 * time.Second)
	mustCollect(t, ch, Request{})
	if a.calls.Load() != 3 || b.calls.Load() != 3 {
		t.Fatal("an entry in its wait time got a call")
	}
	clk.add(31 * time.Second)
	mustCollect(t, ch, Request{})
	if a.calls.Load() != 6 {
		t.Fatal("after 60 s the first entry must get the call")
	}
}

func TestChainSuccessClearsFailure(t *testing.T) {
	clk := &clock{t: time.Unix(0, 0)}
	h, _ := retryHealth(clk.now)
	chainOf(h, &failing{name: "primary", code: 503}, &stub{name: "b"}).Stream(ctx, Request{})
	ok := chainOf(h, &stub{name: "primary"}, &stub{name: "b"})
	ok.entries[0].Model = "primary-model"
	if !ok.FallbackStatus().Active {
		t.Fatal("the failure must show before the wait time ends")
	}
	clk.add(61 * time.Second)
	mustCollect(t, ok, Request{})
	if st := ok.FallbackStatus(); st.Active || st.FallbackName != "primary" {
		t.Fatalf("%+v", st)
	}
}

func TestChainStopsOnPlainErrorAndCancel(t *testing.T) {
	h := NewHealth(nil)
	bad := &failing{name: "primary", code: 400}
	next := &stub{name: "fallback"}
	_, err := chainOf(h, plain400{}, next).Stream(ctx, Request{})
	if err == nil || next.calls.Load() != 0 {
		t.Fatal("a plain 400 must not move on")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := chainOf(h, bad, next).Stream(cctx, Request{}); err == nil || next.calls.Load() != 0 {
		t.Fatal("a cancel must not move on")
	}
	if chainOf(h, bad, next).FallbackStatus().Active {
		t.Fatal("a cancel must not mark a failure")
	}
}

func TestChainAllFailJoinsAndAllWaitingStillTries(t *testing.T) {
	clk := &clock{t: time.Unix(0, 0)}
	h, _ := retryHealth(clk.now)
	a, b := &failing{name: "a", code: 503}, &failing{name: "b", code: 502}
	_, err := chainOf(h, a, b).Stream(ctx, Request{})
	if err == nil || !strings.Contains(err.Error(), "provider a") || !strings.Contains(err.Error(), "provider b") {
		t.Fatal(err)
	}
	clk.add(5 * time.Second) // the hold of the first call ends
	_, _ = chainOf(h, a, b).Stream(ctx, Request{})
	if a.calls.Load() != 6 || b.calls.Load() != 6 {
		t.Fatal("all entries wait: the chain must still try them")
	}
}

func TestChainDownWhenAllEntriesWait(t *testing.T) {
	clk := &clock{t: time.Unix(0, 0)}
	h, _ := retryHealth(clk.now)
	a, b := &failing{name: "a", code: 503}, &failing{name: "b", code: 502}
	if chainOf(h, a, b).Down() {
		t.Fatal("a chain with no failure is not down")
	}
	_, _ = chainOf(h, a, &stub{name: "b"}).Stream(ctx, Request{})
	if chainOf(h, a, b).Down() {
		t.Fatal("one entry works, so the chain is not down")
	}
	_, _ = chainOf(h, a, b).Stream(ctx, Request{})
	if !chainOf(h, a, b).Down() {
		t.Fatal("all entries wait, so the chain is down")
	}
	clk.add(61 * time.Second)
	if chainOf(h, a, b).Down() {
		t.Fatal("after the wait time the chain is not down")
	}
}

func TestChainStartAtAndPin(t *testing.T) {
	h := NewHealth(nil)
	var gotModel []string
	rec := func(name string) Provider { return &recorder{name: name, models: &gotModel} }
	es := []ChainEntry{{Name: "deepseek", P: rec("deepseek"), Model: "deepseek-reasoner"}, {Name: "primary", P: rec("primary")}, {Name: "openrouter", P: rec("openrouter")}}
	ch := NewChain(es, h, nil)
	r := mustCollect(t, ch, Request{StartAt: "openrouter"})
	eq(t, r.Provider, "openrouter")
	mustCollect(t, ch, Request{Model: "ignored"})
	eq(t, strings.Join(gotModel, ","), ",deepseek-reasoner") // a fallback entry sends no model; the pin goes only to the first
	eq(t, ch.Name(), "deepseek")
	eq(t, ch.Model(), "deepseek-reasoner")
}

func TestChainStartAtWrapsAround(t *testing.T) {
	h, _ := retryHealth(nil)
	a, b := &stub{name: "a"}, &failing{name: "b", code: 503}
	c := &failing{name: "c", code: 503}
	r := mustCollect(t, chainOf(h, a, b, c), Request{StartAt: "b"})
	eq(t, r.Provider, "a")
	if b.calls.Load() != 3 || c.calls.Load() != 3 {
		t.Fatal("the chain must try the start entry, then the entries after it")
	}
}

func TestHealthIsPerEntryAndModel(t *testing.T) {
	h := NewHealth(nil)
	pinned := NewChain([]ChainEntry{{Name: "primary", P: &failing{name: "primary", code: 403}, Model: "glm-5"}, {Name: "openrouter", P: &stub{name: "openrouter"}}}, h, slog.New(slog.DiscardHandler))
	mustCollect(t, pinned, Request{})
	if !pinned.FallbackStatus().Active {
		t.Fatal("the pinned chain must report its failure")
	}
	def := NewChain([]ChainEntry{{Name: "primary", P: &stub{name: "primary"}}}, h, nil)
	if st := def.FallbackStatus(); st.Active {
		t.Fatal("a 403 for primary:glm-5 marked primary with its own model")
	}
}

func TestHealthParallel(t *testing.T) {
	h, _ := retryHealth(nil)
	ch := chainOf(h, &failing{name: "a", code: 503}, &stub{name: "b"})
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() { defer wg.Done(); mustCollect(t, ch, Request{}); _ = ch.FallbackStatus() }()
	}
	wg.Wait()
}

// effortProv records req.Effort and the image count, and answers HTTP 400
// "unknown parameter: reasoning_effort" while reject is true and the effort
// is not empty.
type effortProv struct {
	name    string
	reject  bool
	efforts []string
	images  []int
}

func (p *effortProv) Name() string  { return p.name }
func (p *effortProv) Model() string { return p.name + "-model" }
func (p *effortProv) Stream(_ context.Context, req Request) (<-chan Event, error) {
	p.efforts = append(p.efforts, req.Effort)
	n := 0
	for _, m := range req.Messages {
		n += len(m.Images)
	}
	p.images = append(p.images, n)
	if p.reject && req.Effort != "" {
		return nil, fmt.Errorf("provider %s: %w: unknown parameter", p.name, &HTTPStatusError{Code: 400, Body: "unknown parameter: reasoning_effort"})
	}
	return (&stub{name: p.name}).Stream(ctx, req)
}

// always400 answers HTTP 400 with the effort body for every effort.
type always400 struct{ *effortProv }

func (a *always400) Stream(_ context.Context, req Request) (<-chan Event, error) {
	a.efforts = append(a.efforts, req.Effort)
	return nil, fmt.Errorf("provider %s: %w: unknown parameter", a.name, &HTTPStatusError{Code: 400, Body: "unknown parameter: reasoning_effort"})
}

func TestChainEffortFill(t *testing.T) {
	b := &effortProv{name: "openrouter"}
	h, _ := retryHealth(nil)
	ch := NewChain([]ChainEntry{{Name: "primary", P: &failing{name: "primary", code: 503}, Effort: "high"}, {Name: "openrouter", P: b, Effort: "low"}}, h, slog.New(slog.DiscardHandler))
	mustCollect(t, ch, Request{})
	mustCollect(t, ch, Request{Effort: "max"})
	eq(t, strings.Join(b.efforts, ","), "low,max") // the config value of the serving entry, then the session value
	eq(t, ch.First().Effort, "high")
}

func TestChainEffortSafetyNet(t *testing.T) {
	var logBuf bytes.Buffer
	h := NewHealth(nil)
	p := &effortProv{name: "primary", reject: true}
	ch := NewChain([]ChainEntry{{Name: "primary", P: p}}, h, slog.New(slog.NewTextHandler(&logBuf, nil)))
	r := mustCollect(t, ch, Request{Effort: "none"})
	eq(t, r.Provider, "primary")
	eq(t, strings.Join(p.efforts, ","), "none,")
	if !strings.Contains(logBuf.String(), `model primary-model rejects the effort \"none\". The provider default applies`) ||
		!h.RejectsEffort("primary", "primary-model") || ch.FallbackStatus().Active {
		t.Fatal(logBuf.String())
	}
	mustCollect(t, ch, Request{Effort: "none"})
	eq(t, strings.Join(p.efforts, ","), "none,,") // the next call sends no effort
}

func TestChainSecond400IsNormalError(t *testing.T) {
	p := &effortProv{name: "primary", reject: true}
	// The provider rejects the call also with no effort. The chain returns
	// that error and does not try again.
	always := &always400{effortProv: p}
	if _, err := NewChain([]ChainEntry{{Name: "primary", P: always}}, NewHealth(nil), slog.New(slog.DiscardHandler)).Stream(ctx, Request{Effort: "low"}); err == nil {
		t.Fatal("want the second 400")
	}
	eq(t, len(p.efforts), 2)
}

func TestChainNoSafetyNetWithoutEffort(t *testing.T) {
	p := &effortProv{name: "primary"}
	always := &always400{effortProv: p}
	if _, err := NewChain([]ChainEntry{{Name: "primary", P: always}}, NewHealth(nil), nil).Stream(ctx, Request{}); err == nil {
		t.Fatal("want the 400")
	}
	eq(t, len(p.efforts), 1)
}

func TestChainStripsImagesForNoVisionEntry(t *testing.T) {
	b := &effortProv{name: "openrouter"}
	a := &effortProv{name: "primary"}
	h, _ := retryHealth(nil)
	ch := NewChain([]ChainEntry{{Name: "primary", P: &failing{name: "primary", code: 503}, Vision: true}, {Name: "openrouter", P: b}}, h, slog.New(slog.DiscardHandler))
	img := Message{Role: RoleUser, Content: "look [image: /tmp/a.png]", Images: []Image{{Path: "/tmp/a.png", MIME: "image/png", Data: []byte{1}}}}
	msgs := []Message{img}
	mustCollect(t, ch, Request{Messages: msgs})
	eq(t, b.images[0], 0)
	eq(t, len(msgs[0].Images), 1) // the slice of the caller does not change
	mustCollect(t, NewChain([]ChainEntry{{Name: "primary", P: a, Vision: true}}, NewHealth(nil), nil), Request{Messages: msgs})
	eq(t, a.images[0], 1)
}

func TestChainVisionCallSkipsNoVisionEntry(t *testing.T) {
	text := &effortProv{name: "openrouter"}
	see := &effortProv{name: "vision"}
	img := Message{Role: RoleUser, Content: "what is in it", Images: []Image{{MIME: "image/png", Data: []byte{1}}}}
	rh, _ := retryHealth(nil)
	ch := NewChain([]ChainEntry{
		{Name: "primary", P: &failing{name: "primary", code: 503}, Vision: true},
		{Name: "openrouter", P: text},
		{Name: "vision", P: see, Vision: true},
	}, rh, nil)
	r := mustCollect(t, ch, Request{Messages: []Message{img}, NeedVision: true})
	eq(t, r.Provider, "vision")
	eq(t, len(text.efforts), 0) // the entry with no vision got no call
	eq(t, see.images[0], 1)

	none := NewChain([]ChainEntry{{Name: "primary", P: text}}, NewHealth(nil), nil)
	if _, err := none.Stream(ctx, Request{Messages: []Message{img}, NeedVision: true}); !errors.Is(err, ErrBeforeFirstByte) {
		t.Fatal(err)
	}
}

func TestChainEffortNotRecordedWhenRetryFails(t *testing.T) {
	h := NewHealth(nil)
	always := &always400{effortProv: &effortProv{name: "primary"}}
	_, _ = NewChain([]ChainEntry{{Name: "primary", P: always}}, h, nil).Stream(ctx, Request{Effort: "low"})
	if h.RejectsEffort("primary", "primary-model") {
		t.Fatal("a 400 with another cause must not turn off the effort")
	}
}

func TestHealthSkipFromField(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h, _ := retryHealth(clk.now)
	h.Skip = 10 * time.Second
	a := &failing{name: "primary", code: 503}
	ch := chainOf(h, a, &stub{name: "fallback"})
	mustCollect(t, ch, Request{})
	clk.add(9 * time.Second)
	mustCollect(t, ch, Request{})
	if a.calls.Load() != 3 {
		t.Fatal("an entry in its skip time got a call")
	}
	clk.add(2 * time.Second)
	mustCollect(t, ch, Request{})
	if a.calls.Load() != 6 {
		t.Fatal("after the skip time the first entry must get the call")
	}
	// A zero Skip keeps 60 s.
	h0, _ := retryHealth(clk.now)
	b := &failing{name: "primary", code: 503}
	ch0 := chainOf(h0, b, &stub{name: "fallback"})
	mustCollect(t, ch0, Request{})
	clk.add(59 * time.Second)
	mustCollect(t, ch0, Request{})
	if b.calls.Load() != 3 {
		t.Fatal("a zero Skip must keep 60 s")
	}
}

func TestHealthSnapshot(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := NewHealth(clk.now)
	if got := h.Snapshot(clk.now()); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	h.fail("primary", "glm-5", fmt.Errorf("provider primary: %w: %w", ErrBeforeFirstByte, &HTTPStatusError{Code: 503}), time.Time{})
	clk.mu.Lock()
	clk.t = time.Unix(1010, 0)
	clk.mu.Unlock()
	h.fail("openrouter", "z-ai/glm-4.7", fmt.Errorf("dial: %w", ErrBeforeFirstByte), time.Time{})
	got := h.Snapshot(time.Unix(1065, 0))
	want := []HealthRow{
		{Entry: "openrouter", Model: "z-ai/glm-4.7", Cause: "no connection", FailedAt: time.Unix(1010, 0), SkipUntil: time.Unix(1070, 0)},
		// The skip of primary ended at 1060.
		{Entry: "primary", Model: "glm-5", Cause: "HTTP 503", FailedAt: time.Unix(1000, 0)},
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got[i].Entry != want[i].Entry || got[i].Model != want[i].Model || got[i].Cause != want[i].Cause ||
			!got[i].FailedAt.Equal(want[i].FailedAt) || !got[i].SkipUntil.Equal(want[i].SkipUntil) {
			t.Fatalf("%d: %+v, want %+v", i, got[i], want[i])
		}
	}
	h.clear("openrouter", "z-ai/glm-4.7", time.Unix(1065, 0))
	if got := h.Snapshot(time.Unix(1065, 0)); len(got) != 1 || got[0].Entry != "primary" {
		t.Fatalf("a success clears the row: %+v", got)
	}
}

// reject422 records req.Effort and answers HTTP 422 with no effort word while the effort is
// not empty. With always, it answers 422 also with no effort.
type reject422 struct {
	name    string
	always  bool
	efforts []string
}

func (p *reject422) Name() string  { return p.name }
func (p *reject422) Model() string { return p.name + "-model" }
func (p *reject422) Stream(_ context.Context, req Request) (<-chan Event, error) {
	p.efforts = append(p.efforts, req.Effort)
	if p.always || req.Effort != "" {
		return nil, fmt.Errorf("provider %s: %w: invalid request", p.name,
			&HTTPStatusError{Code: 422, Body: `{"error":{"message":"Invalid value for parameter"}}`})
	}
	return (&stub{name: p.name}).Stream(ctx, req)
}

func TestEffortResendRouted(t *testing.T) {
	// A routed entry: a 422 with no effort word gets one resend with no effort. The resend
	// works, so the entry sends no effort for the model from now on.
	h := NewHealth(nil)
	p := &reject422{name: "primary"}
	ch := NewChain([]ChainEntry{{Name: "primary", P: p, AnyEffortReject: true}}, h, slog.New(slog.DiscardHandler))
	r := mustCollect(t, ch, Request{Effort: "medium"})
	eq(t, r.Provider, "primary")
	eq(t, strings.Join(p.efforts, ","), "medium,")
	if !h.RejectsEffort("primary", "primary-model") {
		t.Fatal("a resend that works must record the rejection")
	}

	// The resend fails too: the chain returns that error and records nothing.
	h2 := NewHealth(nil)
	a := &reject422{name: "primary", always: true}
	if _, err := NewChain([]ChainEntry{{Name: "primary", P: a, AnyEffortReject: true}}, h2, nil).Stream(ctx, Request{Effort: "medium"}); err == nil {
		t.Fatal("want the second 422")
	}
	eq(t, strings.Join(a.efforts, ","), "medium,")
	if h2.RejectsEffort("primary", "primary-model") {
		t.Fatal("a 422 with another cause must not turn off the effort")
	}

	// An entry with no routes: the same 422 gets no resend.
	h3 := NewHealth(nil)
	n := &reject422{name: "primary"}
	if _, err := NewChain([]ChainEntry{{Name: "primary", P: n}}, h3, nil).Stream(ctx, Request{Effort: "medium"}); err == nil {
		t.Fatal("want the 422")
	}
	eq(t, strings.Join(n.efforts, ","), "medium")
}

// capProv records the effort and the cap of each call as "<effort>/<cap>". While fail is not
// nil, it answers a call that has an effort or a cap with fail.
type capProv struct {
	fail *HTTPStatusError
	got  []string
}

func (p *capProv) Name() string  { return "primary" }
func (p *capProv) Model() string { return "primary-model" }
func (p *capProv) Stream(_ context.Context, req Request) (<-chan Event, error) {
	p.got = append(p.got, req.Effort+"/"+req.MaxEffort)
	if p.fail != nil && req.Effort+req.MaxEffort != "" {
		return nil, fmt.Errorf("provider primary: %w", p.fail)
	}
	return (&stub{name: "primary"}).Stream(ctx, req)
}

func TestChainMaxEffort(t *testing.T) {
	for _, c := range []struct{ entry, effort, limit, want string }{
		{"", "", "low", "/low"}, // the adapter selects the level
		{"", "max", "low", "low/low"},
		{"", "medium", "low", "low/low"},
		{"", "low", "low", "low/low"},
		{"", "minimal", "low", "minimal/low"},
		{"", "none", "low", "none/low"},
		{"high", "", "low", "low/low"}, // the level of the entry
		{"none", "", "low", "none/low"},
		{"", "turbo", "low", "turbo/low"}, // an unknown level stays
		{"high", "", "", "high/"},         // no cap
		{"", "max", "", "max/"},
	} {
		p := &capProv{}
		ch := NewChain([]ChainEntry{{Name: "primary", P: p, Effort: c.entry}}, NewHealth(nil), slog.New(slog.DiscardHandler))
		mustCollect(t, ch, Request{Effort: c.effort, MaxEffort: c.limit})
		if got := strings.Join(p.got, ","); got != c.want {
			t.Errorf("entry %q, effort %q, cap %q: %s, want %s", c.entry, c.effort, c.limit, got, c.want)
		}
	}
}

func TestChainMaxEffortRejected(t *testing.T) {
	named := &HTTPStatusError{Code: 400, Body: "unknown parameter: reasoning_effort"}
	other := &HTTPStatusError{Code: 422, Body: "invalid request"} // no effort word
	for _, c := range []struct {
		effort    string
		anyReject bool
		fail      *HTTPStatusError
		want      string
	}{
		{"", false, named, "/low,/"},
		{"high", false, named, "low/low,/"},
		{"", true, other, "/low,/"},
	} {
		var logBuf bytes.Buffer
		h := NewHealth(nil)
		p := &capProv{fail: c.fail}
		ch := NewChain([]ChainEntry{{Name: "primary", P: p, AnyEffortReject: c.anyReject}}, h, slog.New(slog.NewTextHandler(&logBuf, nil)))
		mustCollect(t, ch, Request{Effort: c.effort, MaxEffort: "low"})
		eq(t, strings.Join(p.got, ","), c.want)
		if h.RejectsEffort("primary", "primary-model") || strings.Contains(logBuf.String(), "rejects the effort") {
			t.Fatalf("a rejected cap must not turn off the effort of the chat: %s", logBuf.String())
		}
		// The next call of the chat keeps its own effort.
		p.fail = nil
		mustCollect(t, ch, Request{Effort: "high"})
		eq(t, p.got[len(p.got)-1], "high/")
	}

	// With no effort word and no routes, the error goes back with no second call.
	p := &capProv{fail: other}
	if _, err := NewChain([]ChainEntry{{Name: "primary", P: p}}, NewHealth(nil), nil).Stream(ctx, Request{MaxEffort: "low"}); err == nil {
		t.Fatal("want the 422")
	}
	eq(t, strings.Join(p.got, ","), "/low")
}

func TestChainMaxEffortKnownReject(t *testing.T) {
	h := NewHealth(nil)
	h.rejectEffort("primary", "primary-model")
	p := &capProv{}
	ch := NewChain([]ChainEntry{{Name: "primary", P: p, Effort: "high"}}, h, slog.New(slog.DiscardHandler))
	mustCollect(t, ch, Request{MaxEffort: "low"})
	eq(t, strings.Join(p.got, ","), "/")
}
