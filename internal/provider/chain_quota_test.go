package provider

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
)

// quotaHealth returns a Health with the clock now (nil: time.Now), no jitter, and a sleep
// that returns at once.
func quotaHealth(now func() time.Time) *Health {
	h := NewHealth(now)
	h.Sleep = func(c context.Context, _ time.Duration) error { return c.Err() }
	h.Jitter = func() float64 { return 0 }
	return h
}

// quotaFake is a fake provider that fails each call with err while err is not nil, and
// else answers like stub.
type quotaFake struct {
	name  string
	mu    sync.Mutex
	err   error
	calls atomic.Int32
}

func (q *quotaFake) set(err error) {
	q.mu.Lock()
	q.err = err
	q.mu.Unlock()
}

func (q *quotaFake) Name() string  { return q.name }
func (q *quotaFake) Model() string { return q.name + "-model" }
func (q *quotaFake) Stream(c context.Context, req Request) (<-chan Event, error) {
	q.calls.Add(1)
	q.mu.Lock()
	err := q.err
	q.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return (&stub{name: q.name}).Stream(c, req)
}

// quotaStatus returns the error of postJSON for an HTTP 429 with a Z.AI code, a reset time,
// and a Retry-After value.
func quotaStatus(name, code string, resetAt time.Time, retryAfter time.Duration) error {
	return fmt.Errorf("provider %s: %w: %w", name, ErrBeforeFirstByte,
		&HTTPStatusError{Code: 429, ProviderCode: code, ResetAt: resetAt, RetryAfter: retryAfter})
}

// zaiChain returns the chain [zai with the pin model, next] on h. A nil next gives a chain
// with one entry.
func zaiChain(h *Health, zai Provider, model string, next Provider) *Chain {
	es := []ChainEntry{{Name: "zai", P: zai, Model: model, Vendor: VendorZAI, CodingPlan: true}}
	if next != nil {
		es = append(es, ChainEntry{Name: next.Name(), P: next})
	}
	return NewChain(es, h, slog.New(slog.DiscardHandler))
}

func TestQuotaSkipsEntryUntilReset(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	reset := time.Unix(1000+2*3600, 0)
	zai := &quotaFake{name: "zai", err: quotaStatus("zai", "1308", reset, 0)}
	next := &stub{name: "openrouter"}
	r := mustCollect(t, zaiChain(h, zai, "", next), Request{})
	eq(t, r.Provider, "openrouter")
	eq(t, zai.calls.Load(), int32(1))
	// The next calls skip the entry, for all its models, until the reset time.
	clk.add(2*time.Hour - time.Second)
	mustCollect(t, zaiChain(h, zai, "", next), Request{})
	mustCollect(t, zaiChain(h, zai, "glm-4.7", next), Request{})
	eq(t, zai.calls.Load(), int32(1))
	if st := zaiChain(h, zai, "", next).FallbackStatus(); !st.Active || st.FallbackName != "openrouter" {
		t.Fatalf("%+v", st)
	}
	if rows := h.Snapshot(clk.now()); len(rows) != 1 || !rows[0].SkipUntil.Equal(reset) {
		t.Fatalf("%+v", rows)
	}
	// After the reset time, the entry gets the call again, and the success ends the episode.
	clk.add(2 * time.Second)
	zai.set(nil)
	r = mustCollect(t, zaiChain(h, zai, "", next), Request{})
	eq(t, r.Provider, "zai")
	if h.inQuota("zai", "zai-model") || zaiChain(h, zai, "", next).FallbackStatus().Active {
		t.Fatal("a success must end the quota episode")
	}
}

func TestQuotaUnknownResetBacksOff(t *testing.T) {
	var logBuf bytes.Buffer
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	body := `{"error":{"code":"1308","message":"Usage limit reached. Your limit will reset at soon"}}`
	zai := &quotaFake{name: "zai", err: fmt.Errorf("provider zai: %w: %w", ErrBeforeFirstByte, &HTTPStatusError{Code: 429, ProviderCode: "1308", Body: body})}
	next := &stub{name: "openrouter"}
	ch := NewChain([]ChainEntry{{Name: "zai", P: zai, Vendor: VendorZAI}, {Name: "openrouter", P: next}}, h, slog.New(slog.NewTextHandler(&logBuf, nil)))
	for _, step := range []struct {
		add   time.Duration
		calls int32
	}{
		{0, 1},                 // the first quota skip: 60 s
		{59 * time.Second, 1},  //
		{2 * time.Second, 2},   // the second quota skip in a row: 120 s
		{119 * time.Second, 2}, //
		{2 * time.Second, 3},   //
	} {
		clk.add(step.add)
		mustCollect(t, ch, Request{})
		if got := zai.calls.Load(); got != step.calls {
			t.Fatalf("at %v: %d calls, want %d", clk.now(), got, step.calls)
		}
	}
	// The message with no readable reset time goes to the log one time in the episode.
	if n := strings.Count(logBuf.String(), `level=WARN msg="provider quota reset time not known"`); n != 1 {
		t.Fatal(logBuf.String())
	}
	// The log has the status and the code, and no part of the body.
	if !strings.Contains(logBuf.String(), "status=429 code=1308") || strings.Contains(logBuf.String(), "will reset at soon") {
		t.Fatal(logBuf.String())
	}
}

func TestQuotaAllEntriesWait(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	zai := &quotaFake{name: "zai", err: quotaStatus("zai", "1308", time.Time{}, 0)}
	next := &failing{name: "openrouter", code: 503}
	ch := zaiChain(h, zai, "", next)
	if _, err := ch.Stream(ctx, Request{}); err == nil {
		t.Fatal("want the joined error")
	}
	eq(t, zai.calls.Load(), int32(1))
	eq(t, next.calls.Load(), int32(3))
	// Both entries wait. The chain tries them, but not the entry in a quota skip.
	clk.add(10 * time.Second)
	if _, err := ch.Stream(ctx, Request{}); err == nil {
		t.Fatal("want the 503")
	}
	eq(t, zai.calls.Load(), int32(1))
	eq(t, next.calls.Load(), int32(6))
	// Only an entry in a quota skip is left: the chain returns its quota error and makes no call.
	_, err := zaiChain(h, zai, "", nil).Stream(ctx, Request{})
	if ErrorClass(err) != ClassQuota || !errors.Is(err, ErrBeforeFirstByte) {
		t.Fatal(err)
	}
	eq(t, zai.calls.Load(), int32(1))
}

// A cron run or a review finds the quota first. It has no notify function. The next chat
// call delivers the notice.
func TestQuotaNoticeReachesNextChatCall(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	reset := time.Unix(1000+3600, 0)
	zai := &quotaFake{name: "zai", err: quotaStatus("zai", "1308", reset, 0)}
	next := &stub{name: "openrouter"}
	var got []Notice
	nctx := WithNotify(ctx, func(n Notice) { got = append(got, n) })
	mustCollect(t, zaiChain(h, zai, "", next), Request{})
	eq(t, len(got), 0)
	s, err := zaiChain(h, zai, "", next).Stream(nctx, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(s, nil); err != nil {
		t.Fatal(err)
	}
	want := Notice{Kind: NoticeQuota, Entry: "zai", Model: "zai-model", NextEntry: "openrouter", NextModel: "stub-model", ResetAt: reset}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("%+v", got)
	}
	eq(t, zai.calls.Load(), int32(1))
	// The notice goes one time.
	s, _ = zaiChain(h, zai, "", next).Stream(nctx, Request{})
	_, _ = Collect(s, nil)
	eq(t, len(got), 1)
}

func TestQuotaNoticeOncePerEpisode(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	zai := &quotaFake{name: "zai", err: quotaStatus("zai", "1310", time.Time{}, 0)}
	next := &stub{name: "openrouter"}
	var got []Notice
	nctx := WithNotify(ctx, func(n Notice) { got = append(got, n) })
	call := func() {
		t.Helper()
		s, err := zaiChain(h, zai, "", next).Stream(nctx, Request{})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = Collect(s, nil)
	}
	call()
	if len(got) != 1 || got[0].Kind != NoticeQuota || !got[0].ResetAt.IsZero() {
		t.Fatalf("%+v", got)
	}
	// A new skip in the same episode sends no new notice.
	clk.add(61 * time.Second)
	call()
	eq(t, zai.calls.Load(), int32(2))
	eq(t, len(got), 1)
	// A success ends the episode. The next quota starts a new one, with a new notice.
	clk.add(121 * time.Second)
	zai.set(nil)
	call()
	zai.set(quotaStatus("zai", "1310", time.Time{}, 0))
	clk.add(time.Second)
	call()
	eq(t, zai.calls.Load(), int32(4))
	eq(t, len(got), 2)
	// With no next entry, a used-up quota gives no notice.
	got = nil
	if _, err := zaiChain(quotaHealth(clk.now), zai, "", nil).Stream(nctx, Request{}); err == nil {
		t.Fatal("want the quota error")
	}
	eq(t, len(got), 0)
}

func TestQuotaFromLongRetryAfter(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	a := &quotaFake{name: "primary", err: quotaStatus("primary", "", time.Time{}, 120*time.Second)}
	next := &stub{name: "openrouter"}
	var got []Notice
	nctx := WithNotify(ctx, func(n Notice) { got = append(got, n) })
	s, err := chainOf(h, a, next).Stream(nctx, Request{})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = Collect(s, nil)
	eq(t, a.calls.Load(), int32(1))
	if !h.inQuota("primary", "primary-model") || len(got) != 1 || !got[0].ResetAt.Equal(time.Unix(1120, 0)) {
		t.Fatalf("%+v", got)
	}
	clk.add(119 * time.Second)
	mustCollect(t, chainOf(h, a, next), Request{})
	eq(t, a.calls.Load(), int32(1))
	clk.add(2 * time.Second)
	mustCollect(t, chainOf(h, a, next), Request{})
	eq(t, a.calls.Load(), int32(2))
	// A Retry-After over 4 hours gives a skip of 4 hours.
	h2 := quotaHealth(clk.now)
	b := &quotaFake{name: "primary", err: quotaStatus("primary", "", time.Time{}, 10*time.Hour)}
	mustCollect(t, chainOf(h2, b, next), Request{})
	if rows := h2.Snapshot(clk.now()); len(rows) != 1 || rows[0].SkipUntil.Sub(clk.now()) != 4*time.Hour {
		t.Fatalf("%+v", rows)
	}
}

// The reset of a quota is any Retry-After over 0, or the resetsAt time of the body.
func TestRecordQuotaReset(t *testing.T) {
	clk := &clock{t: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	goBody := `{"type":"error","error":{"type":"GoUsageLimitError","message":"Go usage limit exceeded"},"metadata":{"limitName":"5 hour"}}`
	budgetBody := `{"type":"error","error":{"type":"BudgetLimitError","message":"A budget policy for this model has been reached"},"metadata":{"coverage":"all","resetsAt":"2026-12-05T15:00:00Z"}}`
	cases := []struct {
		name string
		se   *HTTPStatusError
		want time.Time
	}{
		{"retry-after 30 s", &HTTPStatusError{Code: 429, Body: goBody, RetryAfter: 30 * time.Second}, clk.now().Add(30 * time.Second)},
		{"resetsAt", &HTTPStatusError{Code: 429, Body: budgetBody, ResetAt: parseResetAt(budgetBody, clk.now())},
			time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		h := quotaHealth(clk.now)
		a := &quotaFake{name: "primary", err: fmt.Errorf("provider primary: %w: %w", ErrBeforeFirstByte, c.se)}
		var got []Notice
		nctx := WithNotify(ctx, func(n Notice) { got = append(got, n) })
		s, err := chainOf(h, a, &stub{name: "openrouter"}).Stream(nctx, Request{})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		_, _ = Collect(s, nil)
		if !h.inQuota("primary", "primary-model") || len(got) != 1 || !got[0].ResetAt.Equal(c.want) {
			t.Fatalf("%s: %+v", c.name, got)
		}
	}
}

// The quota error of a chain with one entry carries the reset time. The stored error that the
// chain returns during the skip carries it too.
func TestQuotaErrorCarriesReset(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	goBody := `{"type":"error","error":{"type":"GoUsageLimitError","message":"Go usage limit exceeded"},"metadata":{"limitName":"5 hour"}}`
	a := &quotaFake{name: "primary", err: fmt.Errorf("provider primary: %w: %w", ErrBeforeFirstByte,
		&HTTPStatusError{Code: 429, Body: goBody, RetryAfter: 9000 * time.Second})}
	want := time.Unix(1000+9000, 0) // 2.5 hours, under the cap of 4 hours
	_, err := chainOf(h, a).Stream(ctx, Request{})
	if l, ok := LimitOf(err); !ok || l.Entry != "primary" || !l.ResetAt.Equal(want) {
		t.Fatalf("%+v %v: %v", l, ok, err)
	}
	eq(t, a.calls.Load(), int32(1))
	// In the skip, the chain makes no call and returns the stored error with the same reset.
	clk.add(time.Hour)
	_, err = chainOf(h, a).Stream(ctx, Request{})
	if l, ok := LimitOf(err); !ok || l.Entry != "primary" || !l.ResetAt.Equal(want) {
		t.Fatalf("%+v %v: %v", l, ok, err)
	}
	eq(t, a.calls.Load(), int32(1))
	// A quota of one entry and a 503 of a second entry is a limit with no known reset, because
	// the second entry can work again soon.
	h2 := quotaHealth(clk.now)
	b := &quotaFake{name: "primary", err: a.err}
	_, err = chainOf(h2, b, &failing{name: "openrouter", code: 503}).Stream(ctx, Request{})
	if l, ok := LimitOf(err); !ok || l.Entry != "primary" || !l.ResetAt.IsZero() {
		t.Fatalf("%+v %v: %v", l, ok, err)
	}
}

// A second quota error in the skip with no reset time keeps the known reset on the stored error.
func TestQuotaErrorKeepsResetInSkip(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	reset := time.Unix(1000+3600, 0)
	h.failQuota("primary", "m", &ClassedError{Entry: "primary", Class: ClassQuota, ResetAt: reset, Err: errors.New("first")}, reset, reset)
	clk.add(time.Minute)
	h.failQuota("primary", "m", &ClassedError{Entry: "primary", Class: ClassQuota, Err: errors.New("second")}, time.Time{}, time.Time{})
	if l, ok := LimitOf(h.lastErr("primary", "m")); !ok || !l.ResetAt.Equal(reset) {
		t.Fatalf("%+v %v: the stored error must keep the reset %v", l, ok, reset)
	}
}

// limitErr returns the error of postJSON for se.
func limitErr(name string, se HTTPStatusError) error {
	return fmt.Errorf("provider %s: %w: body", name, &se)
}

// The skip of a Retry-After source ends after at most 4 hours. The error keeps the full reset
// time. A reset time of the body sets the skip with no cap.
func TestQuotaSkipCap(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	far := clk.now().Add(5 * 24 * time.Hour)
	for _, c := range []struct {
		name  string
		se    HTTPStatusError
		reset time.Time
		skip  time.Duration
	}{
		{"Retry-After", HTTPStatusError{Code: 429, RetryAfter: 5 * 24 * time.Hour, ResetAt: far, ResetSource: ResetRetryAfter, Wait: 5 * 24 * time.Hour}, far, 4 * time.Hour},
		{"body", HTTPStatusError{Code: 429, RetryAfter: time.Hour, ResetAt: far, ResetSource: ResetBody, Wait: 5 * 24 * time.Hour}, far, 5 * 24 * time.Hour},
		{"a Retry-After that is too large", HTTPStatusError{Code: 429, RetryAfter: maxRetryAfter}, time.Time{}, 60 * time.Second},
	} {
		h := quotaHealth(clk.now)
		_, err := chainOf(h, &quotaFake{name: "primary", err: limitErr("primary", c.se)}).Stream(ctx, Request{})
		ce, ok := errors.AsType[*ClassedError](err)
		if !ok || ce.Class != ClassQuota || !ce.ResetAt.Equal(c.reset) || ce.ModelOnly {
			t.Errorf("%s: %+v", c.name, ce)
		}
		if got := skipLeft(t, h, clk.now()); got != c.skip {
			t.Errorf("%s: skip %v, want %v", c.name, got, c.skip)
		}
	}
}

// A limit for one model skips the entry only for that model.
func TestQuotaForOneModel(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	free := limitErr("zen", HTTPStatusError{Code: 429, Body: `{"error":{"type":"FreeUsageLimitError"}}`, RetryAfter: time.Hour})
	zen, next := &quotaFake{name: "zen", err: free}, &stub{name: "openrouter"}
	chain := func(model string) *Chain {
		return NewChain([]ChainEntry{{Name: "zen", P: zen, Model: model}, {Name: "openrouter", P: next}}, h, discardLog)
	}
	eq(t, mustCollect(t, chain("free-a"), Request{}).Provider, "openrouter")
	if !h.inQuota("zen", "free-a") || h.inQuota("zen", "paid-b") || h.waiting("zen", "paid-b") {
		t.Fatal("the skip must cover only free-a")
	}
	if ce, ok := h.lastErr("zen", "free-a").(*ClassedError); !ok || !ce.ModelOnly {
		t.Fatal("the stored error must have ModelOnly")
	}
	zen.set(nil)
	eq(t, mustCollect(t, chain("free-a"), Request{}).Provider, "openrouter") // still in the skip
	eq(t, mustCollect(t, chain("paid-b"), Request{}).Provider, "zen")
	if !h.inQuota("zen", "free-a") {
		t.Fatal("a success of paid-b must not end the skip of free-a")
	}
	clk.add(time.Hour + time.Second)
	eq(t, mustCollect(t, chain("free-a"), Request{}).Provider, "zen")
	if h.lastErr("zen", "free-a") != nil {
		t.Fatal("a success must delete the record")
	}
}

// A full skip and a skip of one model exist at the same time. The later end counts.
func TestHealthTwoQuotaScopes(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := NewHealth(clk.now)
	one := &ClassedError{Entry: "zai", Class: ClassQuota, Err: errQuota1308, ModelOnly: true}
	all := &ClassedError{Entry: "zai", Class: ClassQuota, Err: errQuota1308}
	h.failQuota("zai", "a", one, time.Unix(3000, 0), time.Unix(3000, 0))
	h.failQuota("zai", "b", all, time.Unix(2000, 0), time.Unix(2000, 0))
	if h.lastErr("zai", "a") != error(all) || h.lastErr("zai", "c") != error(all) {
		t.Fatal("the full skip shows first")
	}
	clk.add(1500 * time.Second)
	if !h.waiting("zai", "a") || h.waiting("zai", "b") || h.waiting("zai", "c") {
		t.Fatal("after the full skip, only the model a waits")
	}
	if h.lastErr("zai", "a") != error(one) {
		t.Fatal("the error of the active skip must show")
	}
}

// Health keeps the error of each class.
func TestHealthKeepsErrors(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := NewHealth(clk.now)
	timeout := fmt.Errorf("provider zai: %w: %w: %w", ErrBeforeFirstByte, ErrConnection, ErrHeaderTimeout)
	h.fail("zai", "a", errE503, time.Time{})
	h.failTimeout("zai", "b", timeout)
	if h.lastErr("zai", "a") != errE503 || h.lastErr("zai", "b") != timeout || h.lastErr("zai", "c") != nil {
		t.Fatal(h.lastErr("zai", "a"), h.lastErr("zai", "b"), h.lastErr("zai", "c"))
	}
}

// A Retry class with a Retry-After over 60 s gets no retry. Its skip, and the skip of a Busy
// class, use the header, at most 4 hours. A no-credit error gets the normal skip.
func TestLongRetryAfterWithNoQuota(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	inFlight := `{"error":{"metadata":{"limit_source":"openrouter_in_flight_budget"}}}`
	for _, c := range []struct {
		name  string
		se    HTTPStatusError
		class Class
		skip  time.Duration
	}{
		{"in flight", HTTPStatusError{Code: 402, Body: inFlight, RetryAfter: 2 * time.Minute}, ClassRetry, 2 * time.Minute},
		{"503", HTTPStatusError{Code: 503, RetryAfter: 10 * time.Minute}, ClassBusy, 10 * time.Minute},
		{"503, 10 hours", HTTPStatusError{Code: 503, RetryAfter: 10 * time.Hour}, ClassBusy, 4 * time.Hour},
		{"no credit", HTTPStatusError{Code: 402}, ClassNoCredit, 60 * time.Second},
	} {
		h, sl := retryHealth(clk.now)
		a := &quotaFake{name: "primary", err: limitErr("primary", c.se)}
		_, err := chainOf(h, a).Stream(ctx, Request{})
		if ErrorClass(err) != c.class || a.calls.Load() != 1 || len(sl.list()) != 0 || h.inQuota("primary", "primary-model") {
			t.Errorf("%s: %v, %d calls, waits %v", c.name, err, a.calls.Load(), sl.list())
		}
		if got := skipLeft(t, h, clk.now()); got != c.skip {
			t.Errorf("%s: skip %v, want %v", c.name, got, c.skip)
		}
	}
}

func TestErrorType(t *testing.T) {
	for body, want := range map[string]string{
		`{"type":"error","error":{"type":"GoUsageLimitError","message":"x"}}`: "GoUsageLimitError",
		`{"error":{"type": "rate_limit_reached_error"}}`:                      "rate_limit_reached_error",
		`{"error":{"type":"a text with spaces"}}`:                             "",
		`{"error":{"message":"x"}}`:                                           "",
		"":                                                                    "",
	} {
		if got := errorType(body); got != want {
			t.Errorf("%q: got %q, want %q", body, got, want)
		}
	}
}

// Force tries the entries that do not wait first, and then the entries in a skip.
func TestForceTriesSkippedEntries(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	reset := time.Unix(1000+3600, 0)
	a := &quotaFake{name: "zai", err: quotaStatus("zai", "1308", reset, 0)}
	b := &quotaFake{name: "openrouter"}
	ch := zaiChain(h, a, "", b)
	mustCollect(t, ch, Request{}) // a goes into its skip
	eq(t, a.calls.Load(), int32(1))

	// The entry that does not wait answers, so the skipped entry gets no call.
	eq(t, mustCollect(t, ch, Request{Force: true}).Provider, "openrouter")
	eq(t, a.calls.Load(), int32(1))
	eq(t, b.calls.Load(), int32(2))

	// The entry that does not wait fails, so the skipped entry gets a call, and it works again.
	b.set(statusErr("openrouter", 401, "", 0))
	a.set(nil)
	eq(t, mustCollect(t, ch, Request{Force: true}).Provider, "zai")
	eq(t, a.calls.Load(), int32(2))
	eq(t, b.calls.Load(), int32(3))
	if h.inQuota("zai", "zai-model") {
		t.Fatal("the success must end the skip")
	}
}

// With Force, a chain with only skipped entries makes a real call. Without it, the chain makes
// no call. A new error with no reset time keeps the known reset time.
func TestForceInQuotaSkip(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	reset := time.Unix(1000+3600, 0)
	a := &quotaFake{name: "zai", err: quotaStatus("zai", "1308", reset, 0)}
	ch := zaiChain(h, a, "", nil)
	_, _ = ch.Stream(ctx, Request{})
	clk.add(time.Minute)
	_, _ = ch.Stream(ctx, Request{})
	eq(t, a.calls.Load(), int32(1))
	a.set(quotaStatus("zai", "1308", time.Time{}, 0))
	_, err := ch.Stream(ctx, Request{Force: true})
	eq(t, a.calls.Load(), int32(2))
	if l, ok := LimitOf(err); !ok || !l.ResetAt.Equal(reset) {
		t.Fatalf("%+v %v", l, ok)
	}
	a.set(nil)
	eq(t, mustCollect(t, ch, Request{Force: true}).Provider, "zai")
	eq(t, mustCollect(t, ch, Request{}).Provider, "zai")
}

// A Stop-class error ends a forced call, and NeedVision still removes the entries with no
// vision.
func TestForceKeepsTheOtherRules(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	a := &quotaFake{name: "zai", err: quotaStatus("zai", "1308", time.Unix(1000+3600, 0), 0)}
	_, _ = zaiChain(h, a, "", &stub{name: "openrouter"}).Stream(ctx, Request{})
	if _, err := zaiChain(h, a, "", plain400{}).Stream(ctx, Request{Force: true}); ErrorClass(err) != ClassStop {
		t.Fatal(err)
	}
	if _, err := zaiChain(h, a, "", nil).Stream(ctx, Request{Force: true, NeedVision: true}); !errors.Is(err, ErrBeforeFirstByte) {
		t.Fatal(err)
	}
	eq(t, a.calls.Load(), int32(1))
}
