package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// anthropicCapture starts a fake server that stores the request body in
// *body and answers with the tool fixture.
func anthropicCapture(t *testing.T, body *map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(body)
		serveFile(w, "testdata/anthropic_tool_stream.sse")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAnthropicRequestShape(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" {
			t.Error(r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		serveFile(w, "testdata/anthropic_tool_stream.sse")
	}))
	defer srv.Close()
	p := NewAnthropic("a", srv.URL, "k", "claude-x", srv.Client())
	ch, err := p.Stream(ctx, Request{System: "S", Messages: []Message{{Role: RoleUser, Content: "hi"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "t1", Name: "read_file", Args: `{"path":"a"}`}}},
		{Role: RoleTool, ToolCallID: "t1", Content: "ok"}}, Tools: []ToolSchema{{Name: "read_file", Parameters: json.RawMessage(`{"type":"object"}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = Collect(ch, nil)
	if body["system"] != "S" {
		t.Fatal(body["system"])
	}
	tools := body["tools"].([]any)
	if tools[0].(map[string]any)["input_schema"] == nil {
		t.Fatal(tools)
	}
	msgs := body["messages"].([]any)
	last := msgs[len(msgs)-1].(map[string]any)
	blk := last["content"].([]any)[0].(map[string]any)
	if last["role"] != "user" || blk["type"] != "tool_result" || blk["tool_use_id"] != "t1" {
		t.Fatal(last)
	}
	if body["stream"] != true || body["max_tokens"] != float64(8192) || body["model"] != "claude-x" {
		t.Fatal(body)
	}
	asst := msgs[1].(map[string]any)["content"].([]any)
	tu := asst[0].(map[string]any)
	if len(asst) != 1 || tu["type"] != "tool_use" || tu["id"] != "t1" || tu["input"].(map[string]any)["path"] != "a" {
		t.Fatal(asst)
	}
}

func TestAnthropicStreamToolUseAndUsage(t *testing.T) {
	p := NewAnthropic("a", fixtureServer(t, "testdata/anthropic_tool_stream.sse").URL, "k", "m", http.DefaultClient)
	ch, _ := p.Stream(ctx, Request{Messages: []Message{{Role: RoleUser, Content: "x"}}})
	r, err := Collect(ch, nil)
	if err != nil || r.Text != "Reading." || len(r.ToolCalls) != 1 || r.ToolCalls[0].Args != `{"path":"a.txt"}` {
		t.Fatal(r, err)
	}
	if r.FinishReason != "tool_calls" || r.Usage.OutputTokens != 21 || r.Usage.CacheReadTokens != 100 {
		t.Fatal(r)
	}
	if r.ToolCalls[0].ID != "toolu_1" || r.ToolCalls[0].Name != "read_file" || r.Usage.InputTokens != 50 {
		t.Fatal(r)
	}
}

func TestAnthropicConsecutiveToolResultsMergeIntoOneUserMessage(t *testing.T) {
	var body map[string]any
	srv := anthropicCapture(t, &body)
	ch, err := NewAnthropic("a", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{Messages: []Message{
		{Role: RoleUser, Content: "hi"},
		{Role: RoleAssistant, Content: "Two reads.", ToolCalls: []ToolCall{{ID: "t1", Name: "read_file", Args: `{}`}, {ID: "t2", Name: "read_file", Args: ``}}},
		{Role: RoleTool, ToolCallID: "t1", Content: "one"},
		{Role: RoleTool, ToolCallID: "t2", Content: "two"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = Collect(ch, nil)
	msgs := body["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatal(msgs)
	}
	asst := msgs[1].(map[string]any)["content"].([]any)
	if len(asst) != 3 || asst[0].(map[string]any)["type"] != "text" || asst[1].(map[string]any)["type"] != "tool_use" {
		t.Fatal(asst)
	}
	if in, ok := asst[2].(map[string]any)["input"].(map[string]any); !ok || len(in) != 0 {
		t.Fatal("empty args must become {}", asst[2])
	}
	last := msgs[2].(map[string]any)
	blocks := last["content"].([]any)
	if last["role"] != "user" || len(blocks) != 2 || blocks[1].(map[string]any)["tool_use_id"] != "t2" {
		t.Fatal(last)
	}
}

func TestAnthropicImageBlock(t *testing.T) {
	var body map[string]any
	srv := anthropicCapture(t, &body)
	img := Image{MIME: "image/png", Data: []byte("PNGDATA")}
	ch, err := NewAnthropic("a", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{Messages: []Message{{Role: RoleUser, Content: "what?", Images: []Image{img}}}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = Collect(ch, nil)
	blocks := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	ib := blocks[1].(map[string]any)
	src := ib["source"].(map[string]any)
	if ib["type"] != "image" || src["type"] != "base64" || src["media_type"] != "image/png" || src["data"] != "UE5HREFUQQ==" {
		t.Fatal(blocks)
	}
}

// anSystem is a system prompt with a CONTEXT section. anStable is the length of its stable
// start.
const anSystem = "BASE RULES\n\n## CONTEXT\n- Session start: 2026-12-06 10:00"

var anStable = strings.Index(anSystem, "\n\n## CONTEXT\n")

// anTurns returns 5 user and assistant pairs: 10 messages.
func anTurns() []Message {
	var msgs []Message
	for i := range 5 {
		msgs = append(msgs, Message{Role: RoleUser, Content: fmt.Sprint("u", i)}, Message{Role: RoleAssistant, Content: fmt.Sprint("a", i)})
	}
	return msgs
}

// anBuild returns the body that the Anthropic adapter of e builds for req, as JSON text and
// as a map.
func anBuild(t *testing.T, e endpoint, req Request) (string, map[string]any) {
	t.Helper()
	body, err := (&anthropic{endpoint: e}).buildRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return string(raw), m
}

// anMarks returns the places of the cache markers in the body m: "tool<i>" for tool i,
// "system" for a system block, and "m<i>" for message i. It also returns each ttl value.
func anMarks(m map[string]any) (marks, ttls []string) {
	see := func(name string, v any) {
		cc, ok := v.(map[string]any)["cache_control"].(map[string]any)
		if !ok {
			return
		}
		marks = append(marks, name)
		if s, ok := cc["ttl"].(string); ok {
			ttls = append(ttls, s)
		}
	}
	tools, _ := m["tools"].([]any)
	for i, tl := range tools {
		see(fmt.Sprint("tool", i), tl)
	}
	blocks, _ := m["system"].([]any)
	for _, b := range blocks {
		see("system", b)
	}
	for i, msg := range m["messages"].([]any) {
		for _, b := range msg.(map[string]any)["content"].([]any) {
			see(fmt.Sprint("m", i), b)
		}
	}
	return marks, ttls
}

func TestAnthropicCacheBreakpointsOnLastMessages(t *testing.T) {
	const direct, other = "https://api.anthropic.com", "https://opencode.ai/inference/anthropic"
	tools := []ToolSchema{{Name: "a"}, {Name: "b"}}
	cases := []struct {
		name, baseURL, model string
		tools                []ToolSchema
		stable               int
		want                 string // the marks, joined with ","
	}{
		{"direct claude with tools", direct, "claude-sonnet-4-5", tools, anStable, "tool1,system,m8,m9"},
		{"direct claude", direct, "claude-sonnet-4-5", nil, anStable, "system,m7,m8,m9"},
		{"direct claude, no split", direct, "claude-sonnet-4-5", tools, 0, "tool1,m7,m8,m9"},
		{"other host claude", other, "claude-haiku-5-5", tools, anStable, "system,m7,m8,m9"},
		{"other host minimax", other, "minimax-m3", tools, anStable, "m7,m8,m9"},
		{"no family", "http://x", "m", nil, anStable, "m7,m8,m9"},
	}
	for _, c := range cases {
		e := endpoint{name: "a", format: "anthropic", baseURL: c.baseURL, model: c.model}
		_, m := anBuild(t, e, Request{System: anSystem, SystemStable: c.stable, Messages: anTurns(), Tools: c.tools})
		marks, _ := anMarks(m)
		if got := strings.Join(marks, ","); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestAnthropicSystemSplit(t *testing.T) {
	e := endpoint{name: "a", format: "anthropic", baseURL: "http://x", model: "claude-x"}
	hi := []Message{{Role: RoleUser, Content: "hi"}}
	_, m := anBuild(t, e, Request{System: anSystem, SystemStable: anStable, Messages: hi})
	blocks, ok := m["system"].([]any)
	if !ok || len(blocks) != 2 {
		t.Fatal(m["system"])
	}
	b0, b1 := blocks[0].(map[string]any), blocks[1].(map[string]any)
	if b0["type"] != "text" || b0["cache_control"] == nil || b1["type"] != "text" || b1["cache_control"] != nil {
		t.Fatal(blocks)
	}
	// The second block keeps the "\n\n", so the joined blocks are the bytes of the string.
	if b0["text"].(string)+b1["text"].(string) != anSystem || !strings.HasPrefix(b1["text"].(string), "\n\n") {
		t.Fatal(blocks)
	}
	// A system note goes to the end of the last block.
	_, m = anBuild(t, e, Request{System: anSystem, SystemStable: anStable,
		Messages: append(hi, Message{Role: RoleSystem, Content: "Stop now."})})
	eq(t, m["system"].([]any)[1].(map[string]any)["text"].(string), anSystem[anStable:]+"\n\nStop now.")
	// The model of the request wins over the model of the entry.
	e.model = "m"
	_, m = anBuild(t, e, Request{Model: "anthropic/claude-x", System: anSystem, SystemStable: anStable, Messages: hi})
	if _, ok := m["system"].([]any); !ok {
		t.Fatal("a claude request model must split:", m["system"])
	}
	// The system stays a string for another family, for SystemStable 0, and for a bad value.
	for _, c := range []struct {
		model  string
		stable int
	}{{"minimax-m3", anStable}, {"claude-x", 0}, {"claude-x", 2}, {"claude-x", len(anSystem)}} {
		e.model = c.model
		_, m = anBuild(t, e, Request{System: anSystem, SystemStable: c.stable, Messages: hi})
		if m["system"] != anSystem {
			t.Errorf("%s %d: %v", c.model, c.stable, m["system"])
		}
	}
	// An empty system stays out of the body.
	e.model = "claude-x"
	if _, m = anBuild(t, e, Request{Messages: hi}); m["system"] != nil {
		t.Fatal(m["system"])
	}
}

func TestAnthropicCacheTTL(t *testing.T) {
	req := Request{System: anSystem, SystemStable: anStable, Messages: anTurns(), Tools: []ToolSchema{{Name: "a"}}, CacheTTL: TTL1h}
	direct := endpoint{name: "a", format: "anthropic", baseURL: "https://api.anthropic.com", model: "claude-sonnet-4-5"}
	_, m := anBuild(t, direct, req)
	if marks, ttls := anMarks(m); len(marks) != 4 || strings.Join(ttls, ",") != "1h,1h,1h,1h" {
		t.Fatal(marks, ttls)
	}
	// The 5-minute TTL is the provider default, so the markers carry no ttl.
	req.CacheTTL = ""
	_, m = anBuild(t, direct, req)
	if _, ttls := anMarks(m); len(ttls) != 0 {
		t.Fatal(ttls)
	}
	// Another host gets no ttl.
	req.CacheTTL = TTL1h
	other := direct
	other.baseURL = "https://proxy.example.com"
	if raw, _ := anBuild(t, other, req); strings.Contains(raw, `"ttl"`) {
		t.Fatal(raw)
	}
}

func TestAnthropicNoCache(t *testing.T) {
	e := endpoint{name: "a", format: "anthropic", baseURL: "https://api.anthropic.com", model: "claude-x", noCache: true}
	raw, m := anBuild(t, e, Request{System: anSystem, SystemStable: anStable, Messages: anTurns(),
		Tools: []ToolSchema{{Name: "a"}}, CacheTTL: TTL1h})
	if strings.Contains(raw, "cache_control") || strings.Contains(raw, `"ttl"`) || m["system"] != anSystem {
		t.Fatal(raw)
	}
}

// anWriteStream is an Anthropic stream with 300 cache write tokens and no cache_creation
// object.
const anWriteStream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":20,\"cache_creation_input_tokens\":300,\"cache_read_input_tokens\":0,\"output_tokens\":1}}}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

// TestAnthropicStreamCacheWrite1h checks that Stream tells parse about a body with ttl "1h".
func TestAnthropicStreamCacheWrite1h(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, anWriteStream)
	}))
	t.Cleanup(srv.Close)
	w1h := func(baseURL string, hc *http.Client, ttl string) int {
		t.Helper()
		e := endpoint{name: "a", format: "anthropic", baseURL: baseURL, apiKey: "k", model: "claude-x", hc: hc}
		ch, err := newAnthropic(e).Stream(ctx, Request{Messages: []Message{{Role: RoleUser, Content: "hi"}}, CacheTTL: ttl})
		if err != nil {
			t.Fatal(err)
		}
		r, err := Collect(ch, nil)
		if err != nil || r.Usage.CacheWriteTokens != 300 {
			t.Fatal(r.Usage, err)
		}
		return r.Usage.CacheWrite1hTokens
	}
	// orClient sends each request for api.anthropic.com to the fake server.
	eq(t, w1h("https://api.anthropic.com", orClient(srv.URL), TTL1h), 300)
	eq(t, w1h("https://api.anthropic.com", orClient(srv.URL), ""), 0)
	// Another host gets no ttl, so its writes stay 5-minute writes.
	eq(t, w1h(srv.URL, srv.Client(), TTL1h), 0)
}

func TestAnthropicSystemNoteGoesToSystem(t *testing.T) {
	var body map[string]any
	srv := anthropicCapture(t, &body)
	ch, _ := NewAnthropic("a", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{System: "S", Messages: []Message{
		{Role: RoleUser, Content: "hi"}, {Role: RoleSystem, Content: "Stop now."}}})
	_, _ = Collect(ch, nil)
	if body["system"] != "S\n\nStop now." || len(body["messages"].([]any)) != 1 {
		t.Fatal(body)
	}
}

func TestAnthropic429IsBeforeFirstByte(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }))
	defer srv.Close()
	_, err := NewAnthropic("a", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
	if Classify(err, VendorNone) != ClassRetry {
		t.Fatal(err)
	}
}

func TestAnthropicErrorEventIsNotDropped(t *testing.T) {
	stream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"par\"}}\n\n" +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, stream) }))
	defer srv.Close()
	ch, err := NewAnthropic("a", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Collect(ch, nil)
	if err == nil || !strings.Contains(err.Error(), "Overloaded") || r.Text != "par" {
		t.Fatal(r, err)
	}
}

func TestAnthropicEOFBeforeMessageStopIsError(t *testing.T) {
	stream := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"x\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"a\"}}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, stream) }))
	defer srv.Close()
	ch, _ := NewAnthropic("a", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
	r, err := Collect(ch, nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(r.ToolCalls) != 0 {
		t.Fatal(r, err)
	}
}

func TestAnthropicBaseURLWithV1(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Error(r.URL.Path)
		}
		serveFile(w, "testdata/anthropic_tool_stream.sse")
	}))
	defer srv.Close()
	ch, err := NewAnthropic("a", srv.URL+"/v1/", "k", "m", srv.Client()).Stream(ctx, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(ch, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAnthropicStampsEveryEvent(t *testing.T) {
	srv := fixtureServer(t, "testdata/anthropic_tool_stream.sse")
	ch, err := NewAnthropic("an", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{Messages: []Message{{Role: RoleUser, Content: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	checkStamp(t, ch, "an", "m")
}

func TestAnthropicKeepsThinkingBlocks(t *testing.T) {
	srv := fixtureServer(t, "testdata/anthropic_thinking_stream.sse")
	ch, _ := newAnthropic(endpoint{name: "anthropic", format: "anthropic", baseURL: srv.URL, model: "claude", hc: srv.Client()}).Stream(ctx, Request{})
	var deltas []string
	r, err := Collect(ch, func(d string) { deltas = append(deltas, d) })
	if err != nil || r.Reasoning == nil || len(r.Reasoning.Output) != 2 {
		t.Fatalf("%+v %v", r.Reasoning, err)
	}
	eq(t, string(r.Reasoning.Output[0]), `{"type":"thinking","thinking":"Plan: run df.","signature":"SIG1"}`)
	eq(t, string(r.Reasoning.Output[1]), `{"type":"redacted_thinking","data":"RED1"}`)
	if strings.Contains(strings.Join(deltas, ""), "Plan") || len(r.ToolCalls) != 1 {
		t.Fatalf("thinking text leaked: %v", deltas)
	}
}

func TestAnthropicReplaysThinkingBeforeToolUse(t *testing.T) {
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		serveFile(w, "testdata/anthropic_tool_stream.sse")
	}))
	t.Cleanup(srv.Close)
	e := endpoint{name: "anthropic", format: "anthropic", baseURL: srv.URL, model: "claude", hc: srv.Client()}
	blk := json.RawMessage(`{"type":"thinking","thinking":"Plan","signature":"SIG1"}`)
	req := Request{Messages: []Message{
		{Role: RoleUser, Content: "q"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c1", Name: "t", Args: "{}"}},
			Reasoning: &Reasoning{Issuer: e.issuer(""), Output: []json.RawMessage{blk}}},
		{Role: RoleTool, ToolCallID: "c1", Content: "out"},
		{Role: RoleAssistant, Content: "x", Reasoning: &Reasoning{Issuer: "anthropic https://api.minimax.io/anthropic m", Output: []json.RawMessage{blk}}},
	}}
	if _, err := newAnthropic(e).Stream(ctx, req); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"content":[{"type":"thinking","thinking":"Plan","signature":"SIG1"},{"type":"tool_use"`) {
		t.Fatalf("%s", raw)
	}
	if strings.Count(string(raw), "SIG1") != 1 {
		t.Fatal("another issuer got the blocks")
	}
}

func TestAnthropicBearerAuth(t *testing.T) {
	var hdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr = r.Header.Clone()
		serveFile(w, "testdata/anthropic_tool_stream.sse")
	}))
	t.Cleanup(srv.Close)
	e := endpoint{name: "minimax", format: "anthropic", baseURL: srv.URL, apiKey: "k", model: "m", hc: srv.Client(), quirks: map[string]bool{"bearer_auth": true}}
	_, _ = newAnthropic(e).Stream(ctx, Request{})
	if hdr.Get("Authorization") != "Bearer k" || hdr.Get("x-api-key") != "" {
		t.Fatal(hdr)
	}
}

func TestAnthropicEffortFields(t *testing.T) {
	cases := []struct {
		style, level, want string // want: a substring of the body, or "" for none of the fields
	}{
		{"anthropic", "none", `"output_config":{"effort":"low"}`},
		{"anthropic", "minimal", `"output_config":{"effort":"low"}`},
		{"anthropic", "max", `"output_config":{"effort":"max"}`},
		{"anthropic-std", "none", `"output_config":{"effort":"none"}`},
		{"minimax", "none", `"output_config":{"effort":"low"}}`},
		{"minimax", "high", `"output_config":{"effort":"high"},"thinking":{"type":"adaptive"}`},
		{"anthropic", "", ""},
	}
	for _, c := range cases {
		var raw []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ = io.ReadAll(r.Body)
			serveFile(w, "testdata/anthropic_tool_stream.sse")
		}))
		e := endpoint{name: "a", format: "anthropic", baseURL: srv.URL, model: "m", hc: srv.Client(), effortStyle: c.style}
		_, _ = newAnthropic(e).Stream(ctx, Request{Effort: c.level})
		srv.Close()
		s := string(raw)
		if c.want == "" {
			if strings.Contains(s, "output_config") || strings.Contains(s, `"thinking"`) {
				t.Errorf("%s empty: %s", c.style, s)
			}
			continue
		}
		if !strings.Contains(s, c.want) {
			t.Errorf("%s %s: %s", c.style, c.level, s)
		}
	}
}

func TestAnthropicMaxTokensFromNewWith(t *testing.T) {
	maxTokens := func(p Provider, req Request) any {
		t.Helper()
		var body map[string]any
		srv := anthropicCapture(t, &body)
		p.(*anthropic).baseURL = srv.URL
		p.(*anthropic).hc = srv.Client()
		ch, err := p.Stream(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = Collect(ch, nil)
		return body["max_tokens"]
	}
	pc := config.Provider{Format: "anthropic", BaseURL: "http://unused", APIKey: "k", Model: "claude-x"}
	hi := []Message{{Role: RoleUser, Content: "hi"}}
	p, err := NewWith("a", pc, nil, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if got := maxTokens(p, Request{Messages: hi}); got != float64(4096) {
		t.Fatal(got)
	}
	if got := maxTokens(p, Request{Messages: hi, MaxTokens: 100}); got != float64(100) {
		t.Fatal("the request value wins:", got)
	}
	p, _ = New("a", pc, nil)
	if got := maxTokens(p, Request{Messages: hi}); got != float64(8192) {
		t.Fatal("New keeps 8192:", got)
	}
}

// anUsageStream returns an Anthropic stream. Its message_start carries the usage object
// start, and its message_delta carries the usage object delta.
func anUsageStream(start, delta string) string {
	return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":" + start + "}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":" + delta + "}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
}

// anParseUsage parses stream with the Anthropic adapter and returns the usage. ttl1h tells
// parse that the body had a 1-hour TTL on its markers.
func anParseUsage(t *testing.T, stream string, ttl1h bool) Usage {
	t.Helper()
	p := &anthropic{endpoint: endpoint{name: "a", format: "anthropic", model: "m"}}
	ch := make(chan Event, 16)
	go func() {
		defer close(ch)
		e := &emitter{ctx: ctx, ch: ch, provider: "a", model: "m"}
		resp := &http.Response{Body: io.NopCloser(strings.NewReader(stream))}
		if err := p.parse(e, resp, time.Now(), "m", ttl1h); err != nil {
			e.fail(err)
		}
	}()
	r, err := Collect(ch, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r.Usage
}

func TestAnthropicCacheWriteUsage(t *testing.T) {
	cases := []struct {
		name                    string
		start, delta            string
		ttl1h                   bool
		input, read, write, w1h int
	}{
		// A present cache_creation object wins over the flag of the body, also with 0.
		{"5m write", `{"input_tokens":50,"cache_read_input_tokens":100,"cache_creation_input_tokens":200,"cache_creation":{"ephemeral_5m_input_tokens":200,"ephemeral_1h_input_tokens":0}}`,
			`{"output_tokens":9}`, true, 50, 100, 200, 0},
		{"1h write object", `{"input_tokens":50,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200}}`,
			`{"output_tokens":9}`, false, 50, 0, 300, 200},
		// With no object, the flag of the body decides.
		{"no object, 1h body", `{"input_tokens":50,"cache_creation_input_tokens":120}`, `{"output_tokens":9}`, true, 50, 0, 120, 120},
		{"no object, 5m body", `{"input_tokens":50,"cache_creation_input_tokens":120}`, `{"output_tokens":9}`, false, 50, 0, 120, 0},
		// The clamp: the 1-hour part is never more than the writes.
		{"1h above the writes", `{"input_tokens":50,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_1h_input_tokens":500}}`,
			`{"output_tokens":9}`, false, 50, 0, 300, 300},
		// Some compatible servers send the input counts in message_delta.
		{"counts in message_delta", `{"input_tokens":0}`,
			`{"input_tokens":40,"cache_read_input_tokens":10,"cache_creation_input_tokens":60,"output_tokens":9}`, false, 40, 10, 60, 0},
	}
	for _, c := range cases {
		u := anParseUsage(t, anUsageStream(c.start, c.delta), c.ttl1h)
		if u.InputTokens != c.input || u.CacheReadTokens != c.read || u.CacheWriteTokens != c.write ||
			u.CacheWrite1hTokens != c.w1h || u.OutputTokens != 9 {
			t.Errorf("%s: %+v", c.name, u)
		}
		if u.PromptTokens() != c.input+c.read+c.write {
			t.Errorf("%s: PromptTokens %d", c.name, u.PromptTokens())
		}
	}
}

func TestAnthropicMaxEffort(t *testing.T) {
	for _, c := range []struct {
		style, level string
		want         any // the value of output_config, or nil for no field
	}{
		{"anthropic", "", map[string]any{"effort": "low"}},
		{"anthropic-std", "", map[string]any{"effort": "low"}},
		{"minimax", "", nil},
		{"minimax", "none", map[string]any{"effort": "low"}},
	} {
		var body map[string]any
		srv := anthropicCapture(t, &body)
		e := endpoint{name: "a", format: "anthropic", baseURL: srv.URL, model: "m", hc: srv.Client(), effortStyle: c.style}
		if _, err := newAnthropic(e).Stream(ctx, Request{Effort: c.level, MaxEffort: "low"}); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(body["output_config"], c.want) {
			t.Errorf("%s %q: output_config = %v, want %v", c.style, c.level, body["output_config"], c.want)
		}
		if body["thinking"] != nil {
			t.Errorf("%s %q: thinking = %v", c.style, c.level, body["thinking"])
		}
	}
}

// The compaction check reads the finish reason, so each stop that cuts or blocks a text needs the
// name that the other adapters use.
func TestAnthropicFinishReason(t *testing.T) {
	for stop, want := range map[string]string{
		"end_turn":                      "stop",
		"max_tokens":                    "length",
		"model_context_window_exceeded": "length",
		"refusal":                       "content_filter",
		"pause_turn":                    "pause_turn",
	} {
		srv := inlineServer(t, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"+
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\""+stop+"\"},\"usage\":{\"output_tokens\":3}}\n\n"+
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		p := NewAnthropic("a", srv.URL, "k", "claude-x", nil)
		if r := mustCollect(t, p, Request{Messages: []Message{{Role: RoleUser, Content: "hi"}}}); r.FinishReason != want {
			t.Errorf("stop reason %q gives %q, want %q", stop, r.FinishReason, want)
		}
	}
}

func TestAnthropicStreamLimit(t *testing.T) {
	const textEvent = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"half\"}}\n\n"
	for _, c := range []struct {
		name, start, raw string
		text             string
		want             Class
	}{
		{"limit before the text", "", `{"type":"rate_limit_error","message":"You have reached your specified API usage limits."}`, "", ClassQuota},
		{"limit after the text", textEvent, `{"type":"rate_limit_error","message":"slow down"}`, "half", ClassRetry},
		{"no credit", "", `{"type":"billing_error","message":"Update your payment method"}`, "", ClassNoCredit},
		{"overloaded", "", `{"type":"overloaded_error","message":"Overloaded"}`, "", ClassStop},
	} {
		srv := inlineServer(t, c.start+"event: error\ndata: {\"type\":\"error\",\"error\":"+c.raw+"}\n\n")
		ch, err := NewAnthropic("a", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
		if err != nil {
			t.Fatal(c.name, err)
		}
		r, err := Collect(ch, nil)
		if r.Text != c.text || err == nil || Classify(err, VendorNone) != c.want {
			t.Errorf("%s: %q %v", c.name, r.Text, err)
		}
	}
}
