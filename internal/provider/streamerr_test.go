package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestStreamStatusError checks which error events carry an HTTP status.
func TestStreamStatusError(t *testing.T) {
	const key = "sk-secret-key"
	for _, c := range []struct {
		name, raw string
		code      int // 0: no HTTPStatusError
	}{
		{"numeric code", `{"code":429,"message":"m"}`, 429},
		{"numeric status", `{"status":503,"message":"m"}`, 503},
		{"code in a string", `{"code":"402","message":"m"}`, 402},
		{"code wins over type", `{"code":402,"type":"rate_limit_error","message":"m"}`, 402},
		{"rate_limit_error", `{"type":"rate_limit_error","message":"m"}`, 429},
		{"rate_limit_exceeded", `{"code":"rate_limit_exceeded","message":"m"}`, 429},
		{"billing_error", `{"type":"billing_error","message":"m"}`, 402},
		{"insufficient_quota", `{"type":"insufficient_quota","message":"m"}`, 429},
		{"credit_balance_exhausted", `{"code":"credit_balance_exhausted","message":"m"}`, 429},
		{"code out of range", `{"code":1302,"message":"m"}`, 0},
		{"code 200", `{"code":200,"message":"m"}`, 0},
		{"overloaded", `{"type":"overloaded_error","message":"m"}`, 0},
		{"a null code", `{"code":null,"message":"m"}`, 0},
		{"a string", `"m"`, 0},
	} {
		err := streamStatusError("p", json.RawMessage(c.raw), "", key)
		se, ok := errors.AsType[*HTTPStatusError](err)
		if ok != (c.code != 0) || (ok && se.Code != c.code) {
			t.Errorf("%s: %v %+v", c.name, err, se)
		}
		if !strings.HasPrefix(err.Error(), "provider p: stream error: ") || !strings.HasSuffix(err.Error(), "m") {
			t.Errorf("%s: %q", c.name, err)
		}
	}
	// The error value is absent: the text stands alone.
	for _, raw := range []string{"", "null"} {
		if err := streamStatusError("p", json.RawMessage(raw), "the response failed", key); err.Error() != "provider p: stream error: the response failed" {
			t.Error(err)
		}
	}
	// The fields for the class rules, with the key removed.
	at := time.Now().Add(2 * time.Hour).Unix()
	err := streamStatusError("p", json.RawMessage(fmt.Sprintf(`{"code":429,"message":"insufficient_quota for %s","resets_at":%d}`, key, at)), "", key)
	se, ok := errors.AsType[*HTTPStatusError](err)
	if !ok || strings.Contains(err.Error()+se.Body, key) || !se.Billing || se.ResetSource != ResetBody || se.ResetAt.Unix() != at || se.Wait <= time.Hour {
		t.Fatalf("%v %+v", err, se)
	}
}

// chatError is an SSE body with an optional text and then an error event.
func chatError(text, raw string) string {
	s := ""
	if text != "" {
		s = `data: {"choices":[{"delta":{"content":"` + text + `"}}]}` + "\n\n"
	}
	return s + `data: {"error":` + raw + "}\n\n"
}

// A limit in a chat-format stream gives an error with a status, before and after a text.
func TestOpenAIStreamLimit(t *testing.T) {
	for _, text := range []string{"", "half"} {
		srv := inlineServer(t, chatError(text, `{"code":429,"message":"weekly usage limit"}`))
		ch, err := NewOpenAI("p", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
		if err != nil {
			t.Fatal(err)
		}
		r, err := Collect(ch, nil)
		if r.Text != text || Classify(err, VendorNone) != ClassQuota {
			t.Fatalf("%q %v", r.Text, err)
		}
	}
}

func TestStreamFailed(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	ch := NewChain([]ChainEntry{{Name: "zai", P: &stub{name: "zai"}, Vendor: VendorZAI}, {Name: "openrouter", P: &stub{name: "openrouter"}}}, h, discardLog)
	if !ch.HasFree() {
		t.Fatal("no entry waits")
	}
	quota := fmt.Errorf("provider zai: stream error: %w", &HTTPStatusError{Code: 429, ProviderCode: "1308"})
	err := ch.StreamFailed("zai", "stub-model", quota)
	ce, ok := err.(*ClassedError)
	if !ok || ce.Entry != "zai" || ce.Class != ClassQuota || !errors.Is(err, quota) {
		t.Fatalf("%#v", err)
	}
	if !h.inQuota("zai", "stub-model") || !ch.HasFree() {
		t.Fatal("zai must be in a skip, and openrouter must be free")
	}
	eq(t, mustCollect(t, ch, Request{}).Provider, "openrouter")
	// A 429 with no quota signal: the model gets the normal skip, and the chain has no free entry.
	// The error also has the stored quota error of zai, and a quota wins over a busy limit.
	busy := fmt.Errorf("provider openrouter: stream error: %w", &HTTPStatusError{Code: 429})
	if l, ok := LimitOf(ch.StreamFailed("openrouter", "stub-model", busy)); !ok || l.Busy || l.Entry != "zai" {
		t.Fatalf("%+v %v", l, ok)
	}
	if !h.waiting("openrouter", "stub-model") || ch.HasFree() {
		t.Fatal("no entry is free")
	}
	// An error with no status, and nil, come back with no change and no record.
	h2 := NewHealth(clk.now)
	ch2 := chainOf(h2, &stub{name: "a"})
	plain := errors.New("provider a: stream error: overloaded")
	if got := ch2.StreamFailed("a", "stub-model", plain); got != plain || ch2.StreamFailed("a", "stub-model", nil) != nil {
		t.Fatal(got)
	}
	// A Stop-class status gets a class and no record.
	stop := ch2.StreamFailed("a", "stub-model", fmt.Errorf("provider a: %w", &HTTPStatusError{Code: 400}))
	if ErrorClass(stop) != ClassStop || len(h2.Snapshot(clk.now())) != 0 {
		t.Fatal(stop)
	}
}

// A quota that comes inside each stream is one episode: the skip grows, the notice goes out one
// time, and a known reset time stays.
func TestStreamQuotaKeepsTheEpisode(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	ch := chainOf(h, &stub{name: "a"}, &stub{name: "b"})
	quota := func() error {
		return fmt.Errorf("provider a: stream error: %w", &HTTPStatusError{Code: 429, Body: "weekly usage limit"})
	}
	notices := 0
	nctx := WithNotify(context.Background(), func(n Notice) {
		if n.Kind == NoticeQuota {
			notices++
		}
	})
	fail := func() {
		t.Helper()
		// The HTTP status is good, so the call clears the record. Then the stream fails.
		if got := mustCollect(t, ch, Request{}).Provider; got != "a" {
			t.Fatal(got)
		}
		_ = ch.StreamFailed("a", "stub-model", quota())
		if _, err := ch.Stream(nctx, Request{}); err != nil {
			t.Fatal(err)
		}
	}
	fail()
	clk.t = clk.t.Add(61 * time.Second)
	fail()
	clk.t = clk.t.Add(61 * time.Second)
	if notices != 1 || !h.inQuota("a", "stub-model") {
		t.Fatalf("%d notices, in the skip: %v", notices, h.inQuota("a", "stub-model"))
	}
	// A good stream ends the episode.
	clk.t = clk.t.Add(time.Hour)
	mustCollect(t, ch, Request{})
	mustCollect(t, ch, Request{})
	_ = ch.StreamFailed("a", "stub-model", quota())
	if q := h.quota[healthKey{name: "a"}]; q.count != 1 || !q.notice {
		t.Fatalf("%+v", q)
	}
}

func TestStreamQuotaKeepsTheKnownReset(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	ch := chainOf(quotaHealth(clk.now), &stub{name: "a"})
	reset := clk.t.Add(72 * time.Hour)
	_ = ch.StreamFailed("a", "stub-model", &HTTPStatusError{Code: 429, Body: "weekly usage limit", ResetAt: reset, ResetSource: ResetBody})
	mustCollect(t, ch, Request{Force: true})
	err := StreamError(ch, Result{}, &HTTPStatusError{Code: 429, Body: "weekly usage limit"})
	if l, ok := LimitOf(err); !ok || !l.ResetAt.Equal(reset) {
		t.Fatalf("%+v %v", l, ok)
	}
}
