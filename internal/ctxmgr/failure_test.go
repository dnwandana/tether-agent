package ctxmgr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/provider"
)

// moveClock gives c a clock that stands still. It returns the function that moves the clock.
func moveClock(c *Compactor) func(time.Duration) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return now }
	return func(d time.Duration) { now = now.Add(d) }
}

// failedError returns the *FailedError in err, and stops the test when there is none.
func failedError(t *testing.T, err error) *FailedError {
	t.Helper()
	fe, ok := errors.AsType[*FailedError](err)
	if !ok || !errors.Is(err, ErrCompactionFailed) {
		t.Fatalf("want a FailedError, got %v", err)
	}
	return fe
}

func TestAutomaticCheckWaitsAfterAFailure(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.err = errors.New("summary down")
	var logs bytes.Buffer
	c.Log = slog.New(slog.NewTextHandler(&logs, nil))
	move := moveClock(c)
	waits := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 15 * time.Minute, 15 * time.Minute,
		15 * time.Minute, 15 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for i, wait := range waits {
		n := i + 1
		did, err := maybe(ctx, c, sess, fp, 2000, false)
		if did || fp.calls() != n {
			t.Fatalf("failure %d: did %v, %d calls", n, did, fp.calls())
		}
		// The count does not go back to 0 at the limit, so the error comes at 3, 6, and 9.
		if n%3 != 0 {
			if err != nil {
				t.Fatalf("failure %d must give no error: %v", n, err)
			}
		} else if fe := failedError(t, err); fe.Times != n || fe.Wait != wait || fe.CauseText() != "error" {
			t.Fatalf("failure %d: %+v", n, fe)
		}
		if want := fmt.Sprintf("failures=%d wait=%s", n, wait); !strings.Contains(logs.String(), want) {
			t.Fatalf("the log has no %q:\n%s", want, &logs)
		}
		move(wait - time.Second)
		if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil || fp.calls() != n {
			t.Fatalf("the wait after failure %d must stop the check: %v %v, %d calls", n, did, err, fp.calls())
		}
		move(time.Second)
	}
	// A saved summary deletes the state, so the next failure is number 1.
	fp.err = nil
	if did, err := maybe(ctx, c, sess, fp, 2000, false); !did || err != nil {
		t.Fatal(did, err)
	}
	appendPlain(t, c.Store, sess.ID, 80, 40)
	fp.err = errors.New("summary down")
	_, err := maybe(ctx, c, sess, fp, 2000, true)
	if fe := failedError(t, err); fe.Times != 1 || fe.Wait != time.Minute {
		t.Fatalf("%+v", fe)
	}
}

// The view of 80 messages has 1520 tokens. 85% of 1789 is 1520, and 85% of 1788 is 1519.
func TestWaitIsShortWhenTheWindowIsAlmostFull(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.err = errors.New("summary down")
	move := moveClock(c)
	for range 2 {
		if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil {
			t.Fatal(did, err)
		}
		move(time.Minute)
	}
	// The second failure gives a wait of 5 minutes, and 1 minute of it is over.
	for _, window := range []int{2000, 1789} {
		if _, err := maybe(ctx, c, sess, fp, window, false); err != nil || fp.calls() != 2 {
			t.Fatalf("window %d: the wait must run: %v, %d calls", window, err, fp.calls())
		}
	}
	_, err := maybe(ctx, c, sess, fp, 1788, false)
	if fe := failedError(t, err); fp.calls() != 3 || fe.Times != 3 || fe.Wait != time.Minute {
		t.Fatalf("over 85%% of the window, the wait is 1 minute: %+v, %d calls", fe, fp.calls())
	}
}

func TestForcedCompactionIgnoresTheWait(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.err = errors.New("summary down")
	move := moveClock(c)
	if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil {
		t.Fatal(did, err)
	}
	_, err := maybe(ctx, c, sess, fp, 2000, true)
	if fe := failedError(t, err); fp.calls() != 2 || fe.Times != 2 || fe.Wait != 5*time.Minute {
		t.Fatalf("a forced failure counts and gives an error: %+v, %d calls", fe, fp.calls())
	}
	move(time.Minute)
	if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil || fp.calls() != 2 {
		t.Fatal("the forced failure must start a new wait:", did, err, fp.calls())
	}
	fp.err = nil
	if did, err := maybe(ctx, c, sess, fp, 2000, true); !did || err != nil {
		t.Fatal("a forced compaction must run in the wait:", did, err)
	}
}

// cancelSummarizer cancels the turn in the summary call.
type cancelSummarizer struct {
	*fakeSummarizer
	cancel context.CancelFunc
}

func (f *cancelSummarizer) Stream(ctx context.Context, _ provider.Request) (<-chan provider.Event, error) {
	f.cancel()
	return nil, ctx.Err()
}

func TestCanceledCompactionIsNoFailure(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	moveClock(c)
	cctx, cancel := context.WithCancel(ctx)
	if did, err := maybe(cctx, c, sess, &cancelSummarizer{fp, cancel}, 2000, true); did || err != nil {
		t.Fatal(did, err)
	}
	// No wait runs, and the next failure is number 1.
	fp.err = errors.New("summary down")
	if _, err := maybe(ctx, c, sess, fp, 2000, false); err != nil || fp.calls() != 1 {
		t.Fatal("a canceled turn must start no wait:", err, fp.calls())
	}
	_, err := maybe(ctx, c, sess, fp, 2000, true)
	if fe := failedError(t, err); fe.Times != 2 {
		t.Fatalf("a canceled turn must not count: %+v", fe)
	}
}

// When the call without the room also fails, the compaction has one failure, not two.
func TestFailedResendIsOneFailure(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	moveClock(c)
	fp.err = fmt.Errorf("provider primary: %w: secret remote body", &provider.HTTPStatusError{Code: 400, Body: "secret remote body"})
	_, err := maybe(ctx, c, sess, fp, 1_000_000, true)
	fe := failedError(t, err)
	if fp.calls() != 2 || fe.Times != 1 || fe.Wait != time.Minute || fe.CauseText() != "HTTP 400" {
		t.Fatalf("%d calls, %+v, cause %q", fp.calls(), fe, fe.CauseText())
	}
}

func TestFailedSaveIsAFailure(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	if _, err := c.DB.ExecContext(ctx, `CREATE TRIGGER no_save BEFORE INSERT ON compactions
		BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := maybe(ctx, c, sess, fp, 2000, true)
	fe := failedError(t, err)
	if fe.Times != 1 || fe.CauseText() != "the summary could not be saved" || !strings.Contains(fe.Error(), "the disk is full") {
		t.Fatalf("%v, cause %q", fe, fe.CauseText())
	}
}

// slowSummarizer waits until the context of the call ends. With stream true, the error comes in
// the stream, else Stream returns it.
type slowSummarizer struct {
	*fakeSummarizer
	stream bool
}

func (f *slowSummarizer) Stream(ctx context.Context, _ provider.Request) (<-chan provider.Event, error) {
	if !f.stream {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ch := make(chan provider.Event)
	go func() {
		defer close(ch)
		<-ctx.Done()
		ch <- provider.Event{Type: provider.EventError, Err: ctx.Err()}
	}()
	return ch, nil
}

func TestSummaryTimeoutHasAFixedCause(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream %v", stream), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &Compactor{Cfg: config.Default().Context}
				msgs := []provider.Message{{Role: provider.RoleUser, Content: "a"}}
				_, err := c.summarize(context.Background(), &slowSummarizer{&fakeSummarizer{}, stream}, "s", msgs, 1000, 2000)
				if !errors.Is(err, causeTimeout) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
				if got := (&FailedError{Times: 1, Cause: err}).CauseText(); got != "the summary call took too long" {
					t.Fatal(got)
				}
			})
		})
	}
}

func TestFailedErrorTexts(t *testing.T) {
	cause := errors.New("dial tcp: refused")
	for _, tc := range []struct {
		err   *FailedError
		text  string
		cause string
	}{
		{&FailedError{Times: 1, Cause: causeNoHeadings},
			"compaction failed 1 time in a row; the conversation continues without compaction: the summary has no headings",
			"the summary has no headings"},
		{&FailedError{Times: 3, Cause: cause},
			"compaction failed 3 times in a row; the conversation continues without compaction: dial tcp: refused", "error"},
	} {
		if tc.err.Error() != tc.text || tc.err.CauseText() != tc.cause || errors.Unwrap(tc.err) != tc.err.Cause {
			t.Errorf("got %q, cause %q", tc.err, tc.err.CauseText())
		}
		if !errors.Is(tc.err, ErrCompactionFailed) || errors.Is(tc.err, ErrCompactionStopped) {
			t.Error("a FailedError is ErrCompactionFailed only")
		}
	}
}

// limitErr returns the used-up quota of the entry primary, as the chain returns it.
func limitErr() error {
	return errors.Join(&provider.ClassedError{Entry: "primary", Class: provider.ClassQuota,
		Err: &provider.HTTPStatusError{Code: 429, Body: "GoUsageLimitError"}})
}

// A limit is not a failure of the compaction: no count, no wait, and no error for the user.
func TestLimitIsNoCompactionFailure(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	fp.err = limitErr()
	moveClock(c)
	for i := range 4 {
		if did, err := maybe(ctx, c, sess, fp, 2000, false); did || err != nil || fp.calls() != i+1 {
			t.Fatalf("check %d: %v %v, %d calls", i, did, err, fp.calls())
		}
	}
	// A forced compaction reports the limit, and it also counts nothing.
	_, err := maybe(ctx, c, sess, fp, 2000, true)
	if fe := failedError(t, err); fe.CauseText() != "HTTP 429" {
		t.Fatalf("%q", fe.CauseText())
	}
	// The next real failure is number 1.
	fp.err = errors.New("summary down")
	_, err = maybe(ctx, c, sess, fp, 2000, true)
	if fe := failedError(t, err); fe.Times != 1 || fe.Wait != time.Minute {
		t.Fatalf("%+v", fe)
	}
}

// A limit inside the stream of the summary call gets its class from the chain.
func TestLimitInTheSummaryStreamIsNoFailure(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 80)
	c.Cfg.CompactMaxFailures = 1
	fp.midErr = fmt.Errorf("provider primary: %w", &provider.HTTPStatusError{Code: 429, Body: `{"type":"GoUsageLimitError"}`})
	chain := provider.NewChain([]provider.ChainEntry{{Name: "primary", P: fp}}, nil, nil)
	if did, err := maybe(ctx, c, sess, chain, 2000, false); did || err != nil {
		t.Fatal(did, err)
	}
}

func TestSummaryCallUsesTheForceOfTheContext(t *testing.T) {
	for _, force := range []bool{true, false} {
		c, sess, fp := compactorWithSession(t, 80)
		cctx := ctx
		if force {
			cctx = WithForcedCall(ctx)
		}
		if did, err := maybe(cctx, c, sess, fp, 2000, false); !did || err != nil {
			t.Fatal(did, err)
		}
		if fp.requests[0].Force != force {
			t.Fatal("Force of the summary call:", fp.requests[0].Force)
		}
	}
}
