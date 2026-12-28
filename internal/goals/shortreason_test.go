package goals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// errRaw is a wrapped provider error with a URL and a secret in its text.
var errRaw = fmt.Errorf("POST http://10.0.0.4/v1 key hunter2: %w", &provider.HTTPStatusError{Code: 400})

// maskKey is the redactor of these tests.
func maskKey(s string) string { return strings.ReplaceAll(s, "hunter2", "[key]") }

// failJudge is a judge provider whose calls fail with err.
type failJudge struct{ err error }

func (failJudge) Name() string  { return "judge" }
func (failJudge) Model() string { return "judge-model" }
func (j failJudge) Stream(context.Context, provider.Request) (<-chan provider.Event, error) {
	return nil, j.err
}

// A judge error gives a full redacted reason, and a short one for a group.
func TestStepJudgeErrorHasAShortReason(t *testing.T) {
	for _, c := range []struct {
		err         error
		full, short string
	}{
		{errRaw, "judge error: POST http://10.0.0.4/v1 key [key]: HTTP 400", "judge error: HTTP 400"},
		{fmt.Errorf("dial 10.0.0.4: %w", provider.ErrBeforeFirstByte),
			"judge error: dial 10.0.0.4: " + provider.ErrBeforeFirstByte.Error(), "judge error: no connection"},
		{errors.New("open /home/u/x"), "judge error: open /home/u/x", "the judge call failed"},
	} {
		f := newStepFix(t, stepState("ship it", 20), `{"verdict":"continue","reason":"more to do"}`)
		f.m.d.Redact = maskKey
		judge := f.m.d.ProviderFor
		f.m.d.ProviderFor = func(*sessions.Session) provider.Provider { return failJudge{c.err} }
		res := f.step("worked")
		if res.Continuation == nil || res.Continuation.Reason != c.full || res.Continuation.ShortReason != c.short {
			t.Fatalf("%+v", res.Continuation)
		}
		if got := res.Continuation.ForGroup().StatusLine(); got != "↻ Goal 1/20: "+c.short {
			t.Fatalf("%q", got)
		}
		if st := f.state(t); stepStr(st.LastReason) != c.full || st.ShortReason != c.short || stepStr(st.ForGroup().LastReason) != c.short {
			t.Fatalf("%+v", st)
		}
		// A later verdict clears the short text.
		f.m.d.ProviderFor = judge
		res = f.step("worked")
		if st := f.state(t); st.ShortReason != "" || res.Continuation == nil || res.Continuation.ForGroup().Reason != "more to do" {
			t.Fatalf("%+v %+v", st, res.Continuation)
		}
	}
}

// A second failed turn pauses the goal with a full redacted reason, and a short one for a group.
func TestStepFailedTurnHasAShortReason(t *testing.T) {
	for _, c := range []struct {
		err         error
		full, short string
	}{
		{errRaw, "POST http://10.0.0.4/v1 key [key]: HTTP 400", "HTTP 400"},
		{errors.New("open /home/u/x"), "open /home/u/x", "the turn failed"},
	} {
		f := newStepFix(t, stepState("ship it", 20), `{"verdict":"continue","reason":"x"}`)
		f.m.d.Redact = maskKey
		f.failedTurn(c.err)
		res := f.failedTurn(c.err)
		if len(res.Notices) != 1 || res.Notices[0].Err != c.full || res.Notices[0].ShortErr != c.short || res.Notices[0].ForGroup().Err != c.short {
			t.Fatalf("%+v", res.Notices)
		}
		st := f.state(t)
		if stepStr(st.PausedReason) != "the last turn failed: "+c.full || st.ShortReason != "the last turn failed: "+c.short ||
			stepStr(st.ForGroup().PausedReason) != st.ShortReason {
			t.Fatalf("%+v", st)
		}
		if line := StatusLine(st.ForGroup(), stepNow); line != "⏸ Goal (paused, 0/20 turns — the last turn failed: "+c.short+"): ship it" {
			t.Fatalf("%q", line)
		}
		st.SetStatus(StatusActive, "")
		if st.ShortReason != "" {
			t.Fatal("a new status must clear the short text")
		}
	}
}

// With no short text, for example in an old row, ForGroup changes nothing.
func TestForGroupWithNoShortText(t *testing.T) {
	st := stepState("ship it", 20)
	reason := "stopped by /stop"
	st.SetStatus(StatusPaused, reason)
	if got := st.ForGroup(); stepStr(got.PausedReason) != reason || got.LastReason != nil {
		t.Fatalf("%+v", got)
	}
	if b, err := json.Marshal(st); err != nil || strings.Contains(string(b), "short_reason") {
		t.Fatalf("%s %v", b, err)
	}
	if got := (Continuation{Reason: "x"}).ForGroup().Reason; got != "x" {
		t.Fatal(got)
	}
	if got := (Notice{Err: "the turn gave no answer"}).ForGroup().Err; got != "the turn gave no answer" {
		t.Fatal(got)
	}
	// An active goal has no pause reason, so ForGroup sets none.
	st = stepState("ship it", 20)
	st.ShortReason = "judge error: HTTP 400"
	if got := st.ForGroup(); got.PausedReason != nil || stepStr(got.LastReason) != "judge error: HTTP 400" || st.LastReason != nil {
		t.Fatalf("%+v", got)
	}
}
