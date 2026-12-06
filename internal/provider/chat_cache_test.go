package provider

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
)

// cpStream is a chat stream with 1000 prompt tokens: 600 cache reads, 300 cache writes,
// and 100 uncached input tokens.
const cpStream = `data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":600,"cache_write_tokens":300}}}

data: [DONE]

`

// cpServer starts a fake chat server. It puts the raw body of the last request in *raw and
// answers with cpStream.
func cpServer(t *testing.T, raw *[]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*raw, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, cpStream)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// cpCall sends req through the chat adapter of e to a cpServer. It returns the raw body and
// the result.
func cpCall(t *testing.T, e endpoint, req Request) ([]byte, Result) {
	t.Helper()
	var raw []byte
	srv := cpServer(t, &raw)
	e.baseURL, e.hc = srv.URL, srv.Client()
	ch, err := newOpenAI(e).Stream(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Collect(ch, nil)
	if err != nil {
		t.Fatal(err)
	}
	return raw, r
}

// cpJSON returns the JSON object of a raw request body.
func cpJSON(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// cpText returns a JSON text part. A nil mark gives a part with no cache_control.
func cpText(text string, mark map[string]any) map[string]any {
	p := map[string]any{"type": "text", "text": text}
	if mark != nil {
		p["cache_control"] = mark
	}
	return p
}

// cpSystem has a stable part and a CONTEXT part. cpStable is the length of the stable part.
const cpSystem = "BASE RULES\n\n## CONTEXT\n- Session start: 2026-12-06 10:00"

var cpStable = strings.Index(cpSystem, "\n\n## CONTEXT\n")

// cpFamilies is the family list of the openrouter preset.
var cpFamilies = []string{"claude", "qwen", "kimi"}

// cpMessages returns 5 messages. The assistant message at index 3 has only a tool call, so
// it cannot carry a marker.
func cpMessages() []Message {
	return []Message{
		{Role: RoleUser, Content: "u1"},
		{Role: RoleAssistant, Content: "a1"},
		{Role: RoleUser, Content: "u2", Images: []Image{{MIME: "image/png", Data: []byte("PNGDATA")}}},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c1", Name: "read_file", Args: `{}`}}},
		{Role: RoleTool, ToolCallID: "c1", ToolName: "read_file", Content: "t1"},
	}
}

// cpEndpoint returns a chat endpoint with the model and the cache families.
func cpEndpoint(model string, families ...string) endpoint {
	return endpoint{name: "or", format: "openai", apiKey: "k", model: model, families: families}
}

func TestChatCacheParts(t *testing.T) {
	raw, _ := cpCall(t, cpEndpoint("anthropic/claude-sonnet-4.5", cpFamilies...),
		Request{System: cpSystem, SystemStable: cpStable, Messages: cpMessages()})
	msgs := cpJSON(t, raw)["messages"].([]any)
	mark := map[string]any{"type": "ephemeral"}
	img := map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,UE5HREFUQQ=="}}
	want := []any{
		[]any{cpText("BASE RULES", mark), cpText("\n\n## CONTEXT\n- Session start: 2026-12-06 10:00", nil)},
		"u1", // not in the last 3 messages that can carry a marker
		[]any{cpText("a1", mark)},
		[]any{cpText("u2", mark), img}, // the marker is on the last text part
		nil,                            // only a tool call: skipped
		[]any{cpText("t1", mark)},
	}
	if len(msgs) != len(want) {
		t.Fatalf("%d messages", len(msgs))
	}
	for i, w := range want {
		if got := msgs[i].(map[string]any)["content"]; !reflect.DeepEqual(got, w) {
			t.Errorf("message %d: content %#v, want %#v", i, got, w)
		}
	}
	// With no valid split, the system prompt stays a string. The messages keep their markers.
	for _, stable := range []int{0, len(cpSystem), cpStable + 1} {
		raw, _ = cpCall(t, cpEndpoint("anthropic/claude-sonnet-4.5", cpFamilies...),
			Request{System: cpSystem, SystemStable: stable, Messages: cpMessages()})
		msgs = cpJSON(t, raw)["messages"].([]any)
		if got := msgs[0].(map[string]any)["content"]; got != cpSystem {
			t.Errorf("SystemStable %d: system content %#v", stable, got)
		}
		if n := bytes.Count(raw, []byte(`"cache_control"`)); n != 3 {
			t.Errorf("SystemStable %d: %d markers, want 3", stable, n)
		}
	}
}

func TestChatCacheFamilies(t *testing.T) {
	cases := []struct {
		name                 string
		families             []string
		entryModel, reqModel string
		parts                bool
	}{
		{"openrouter claude", cpFamilies, "anthropic/claude-sonnet-4.5", "", true},
		{"openrouter qwen", cpFamilies, "qwen/qwen3.6-plus", "", true},
		{"openrouter kimi", cpFamilies, "moonshotai/kimi-k2.6", "", true},
		{"openrouter deepseek", cpFamilies, "deepseek/deepseek-v4.1-flash-1017", "", false},
		{"openrouter pin", cpFamilies, "deepseek/deepseek-v4.1-flash-1017", "anthropic/claude-sonnet-4.5", true},
		{"alibaba qwen", []string{"qwen"}, "qwen3.6-plus", "", true},
		{"alibaba kimi", []string{"qwen"}, "kimi-k2.6", "", false},
		{"no list", nil, "anthropic/claude-sonnet-4.5", "", false},
	}
	for _, c := range cases {
		req := Request{Model: c.reqModel, System: cpSystem, SystemStable: cpStable, Messages: cpMessages()}
		raw, _ := cpCall(t, cpEndpoint(c.entryModel, c.families...), req)
		today, _ := cpCall(t, cpEndpoint(c.entryModel), req)
		if c.parts && bytes.Equal(raw, today) {
			t.Errorf("%s: no cache parts", c.name)
		}
		if !c.parts && !bytes.Equal(raw, today) {
			t.Errorf("%s: the body changed:\n%s\nwant\n%s", c.name, raw, today)
		}
	}
	// The endpoint flag off sends no part.
	e := cpEndpoint("anthropic/claude-sonnet-4.5", cpFamilies...)
	e.noCache = true
	req := Request{System: cpSystem, SystemStable: cpStable, Messages: cpMessages()}
	raw, _ := cpCall(t, e, req)
	today, _ := cpCall(t, cpEndpoint("anthropic/claude-sonnet-4.5"), req)
	if !bytes.Equal(raw, today) {
		t.Errorf("off: the body changed:\n%s", raw)
	}
}

func TestChatCacheTTL(t *testing.T) {
	cases := []struct {
		name, model, ttl string
		noCache          bool
		ttlMarks, want1h int
	}{
		{"claude 1h", "anthropic/claude-sonnet-4.5", TTL1h, false, 4, 300},
		{"claude 5m", "anthropic/claude-sonnet-4.5", "", false, 0, 0},
		{"kimi 1h", "moonshotai/kimi-k2.6", TTL1h, false, 0, 0},
		{"qwen 1h", "qwen/qwen3.6-plus", TTL1h, false, 0, 0},
		{"outside the list 1h", "deepseek/deepseek-v4.1-flash-1017", TTL1h, false, 0, 0},
		{"claude 1h off", "anthropic/claude-sonnet-4.5", TTL1h, true, 0, 0},
	}
	for _, c := range cases {
		e := cpEndpoint(c.model, cpFamilies...)
		e.noCache = c.noCache
		raw, r := cpCall(t, e, Request{CacheTTL: c.ttl, System: cpSystem, SystemStable: cpStable, Messages: cpMessages()})
		if n := bytes.Count(raw, []byte(`"ttl":"1h"`)); n != c.ttlMarks || bytes.Count(raw, []byte(`"ttl"`)) != n {
			t.Errorf("%s: %d ttl markers, want %d", c.name, n, c.ttlMarks)
		}
		if r.Usage.CacheWriteTokens != 300 || r.Usage.CacheWrite1hTokens != c.want1h {
			t.Errorf("%s: writes %d, 1h writes %d, want 300 and %d", c.name, r.Usage.CacheWriteTokens, r.Usage.CacheWrite1hTokens, c.want1h)
		}
	}
}

// TestChatCacheTTLNoMarker sends a claude 1h request with no text that can take a marker.
// The body has no ttl, so no write counts as a 1h write.
func TestChatCacheTTLNoMarker(t *testing.T) {
	msgs := []Message{{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c1", Name: "read_file", Args: `{}`}}}}
	raw, r := cpCall(t, cpEndpoint("anthropic/claude-sonnet-4.5", cpFamilies...), Request{CacheTTL: TTL1h, Messages: msgs})
	if bytes.Contains(raw, []byte(`"ttl"`)) {
		t.Fatalf("no marker, so no ttl: %s", raw)
	}
	if r.Usage.CacheWrite1hTokens != 0 {
		t.Fatalf("1h writes %d, want 0", r.Usage.CacheWrite1hTokens)
	}
}

// TestChatCacheTTLAfterFallback sends a 1h request that the chain moves to a Kimi entry on
// OpenRouter. The Kimi body has parts with no ttl, so no write counts as a 1h write.
func TestChatCacheTTLAfterFallback(t *testing.T) {
	var raw []byte
	srv := cpServer(t, &raw)
	e := cpEndpoint("moonshotai/kimi-k2.6", cpFamilies...)
	e.baseURL, e.hc = srv.URL, srv.Client()
	c := NewChain([]ChainEntry{
		{Name: "primary", P: &unusable{name: "primary", model: "claude-sonnet-4-5", reason: "down"}},
		{Name: "or", P: newOpenAI(e)},
	}, NewHealth(nil), slog.New(slog.DiscardHandler))
	ch, err := c.Stream(ctx, Request{Model: "claude-sonnet-4-5", CacheTTL: TTL1h,
		System: cpSystem, SystemStable: cpStable, Messages: cpMessages()})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Collect(ch, nil)
	if err != nil || r.Provider != "or" {
		t.Fatal(r, err)
	}
	if !bytes.Contains(raw, []byte(`"cache_control"`)) || bytes.Contains(raw, []byte(`"ttl"`)) {
		t.Fatalf("the Kimi body must have parts with no ttl:\n%s", raw)
	}
	if r.Usage.CacheWriteTokens != 300 || r.Usage.CacheWrite1hTokens != 0 {
		t.Fatalf("%+v", r.Usage)
	}
}

func TestChatCachePartsByPreset(t *testing.T) {
	var raw []byte
	srv := cpServer(t, &raw)
	cases := []struct {
		name  string
		p     config.Provider
		parts bool
	}{
		{"openrouter", config.Provider{Preset: "openrouter", Format: "openai", BaseURL: "https://openrouter.ai/api/v1", APIKey: "k", Model: "anthropic/claude-sonnet-4.5"}, true},
		{"openrouter on another URL", config.Provider{Preset: "openrouter", Format: "openai", BaseURL: "https://proxy.example/v1", APIKey: "k", Model: "anthropic/claude-sonnet-4.5"}, false},
		{"alibaba qwen", config.Provider{Preset: "alibaba", Format: "openai", BaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", APIKey: "k", Model: "qwen3.6-plus"}, true},
		{"moonshot kimi", config.Provider{Preset: "moonshot", Format: "openai", BaseURL: "https://api.moonshot.ai/v1", APIKey: "k", Model: "kimi-k2.6"}, false},
		{"custom entry", config.Provider{Format: "openai", BaseURL: "https://openrouter.ai/api/v1", APIKey: "k", Model: "anthropic/claude-sonnet-4.5"}, false},
	}
	for _, c := range cases {
		p, err := New(c.name, c.p, orClient(srv.URL))
		if err != nil {
			t.Fatal(c.name, err)
		}
		ch, err := p.Stream(ctx, Request{System: cpSystem, SystemStable: cpStable, Messages: cpMessages()})
		if err != nil {
			t.Fatal(c.name, err)
		}
		_, _ = Collect(ch, nil)
		if got := bytes.Contains(raw, []byte(`"cache_control"`)); got != c.parts {
			t.Errorf("%s: cache parts %v, want %v", c.name, got, c.parts)
		}
	}
}

func TestChatCacheKeys(t *testing.T) {
	both := []string{"session_id", "prompt_cache_key"}
	cases := []struct {
		name    string
		quirks  []string
		req     Request
		noCache bool
		want    map[string]any // the key fields that must be present, with their values
		suffix  string         // the end of the raw body
	}{
		{"session_id", []string{"session_id"}, Request{CacheKey: "sess-1"}, false,
			map[string]any{"session_id": "sess-1"}, `,"session_id":"sess-1"}`},
		{"prompt_cache_key", []string{"prompt_cache_key"}, Request{CacheKey: "sess-1"}, false,
			map[string]any{"prompt_cache_key": "sess-1"}, `,"prompt_cache_key":"sess-1"}`},
		{"both", both, Request{CacheKey: "sess-1"}, false,
			map[string]any{"session_id": "sess-1", "prompt_cache_key": "sess-1"}, `,"prompt_cache_key":"sess-1","session_id":"sess-1"}`},
		{"empty key", both, Request{}, false, nil, ""},
		{"Session is not a cache key", both, Request{Session: "chat-1"}, false, nil, ""},
		{"off", both, Request{CacheKey: "sess-1"}, true, nil, ""},
		{"no quirk", nil, Request{CacheKey: "sess-1"}, false, nil, ""},
	}
	for _, c := range cases {
		q := map[string]bool{}
		for _, k := range c.quirks {
			q[k] = true
		}
		e := endpoint{name: "p", format: "openai", apiKey: "k", model: "m", quirks: q, noCache: c.noCache}
		raw, _ := cpCall(t, e, c.req)
		body := cpJSON(t, raw)
		for _, k := range []string{"session_id", "prompt_cache_key"} {
			got, ok := body[k]
			want, wantOK := c.want[k]
			if ok != wantOK || got != want {
				t.Errorf("%s: %s = %v (present %v), want %v (present %v)", c.name, k, got, ok, want, wantOK)
			}
		}
		// The new fields go at the end of the body, so the field order of today stays.
		if c.suffix != "" && !bytes.HasSuffix(bytes.TrimSpace(raw), []byte(c.suffix)) {
			t.Errorf("%s: the body does not end with %s:\n%s", c.name, c.suffix, raw)
		}
	}
}

func TestChatCacheKeysByPreset(t *testing.T) {
	var raw []byte
	srv := cpServer(t, &raw)
	cases := []struct{ preset, base, field string }{
		{"openrouter", "https://openrouter.ai/api/v1", "session_id"},
		{"moonshot", "https://api.moonshot.ai/v1", "prompt_cache_key"},
		{"deepseek", "https://api.deepseek.com/v1", ""},
		{"zai-coding", "https://api.z.ai/api/coding/paas/v4", ""},
	}
	for _, c := range cases {
		p, err := New(c.preset, config.Provider{Preset: c.preset, Format: "openai", BaseURL: c.base, APIKey: "k", Model: "m"}, orClient(srv.URL))
		if err != nil {
			t.Fatal(c.preset, err)
		}
		ch, err := p.Stream(ctx, Request{CacheKey: "sess-1"})
		if err != nil {
			t.Fatal(c.preset, err)
		}
		_, _ = Collect(ch, nil)
		body := cpJSON(t, raw)
		for _, k := range []string{"session_id", "prompt_cache_key"} {
			v, ok := body[k]
			if ok != (k == c.field) || (ok && v != "sess-1") {
				t.Errorf("%s: %s = %v (present %v)", c.preset, k, v, ok)
			}
		}
	}
}
