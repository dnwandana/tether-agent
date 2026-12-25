package provider

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
)

const (
	routeZenURL = "https://opencode.ai/inference"
	routeGoURL  = "https://opencode.ai/inference/go"
)

// routeCall is one request that reached the fake OpenCode server.
type routeCall struct {
	path string
	hdr  http.Header
	raw  string
}

// routeFake is a fake OpenCode server. It answers each path with a fixture of its wire
// format, or with the status that answer sets.
type routeFake struct {
	mu    sync.Mutex
	calls []routeCall
	code  int
}

// newRouteFake starts the fake server and returns a client whose transport sends each
// request to it and keeps the path.
func newRouteFake(t *testing.T) (*routeFake, *http.Client) {
	t.Helper()
	f := &routeFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, routeCall{path: r.URL.Path, hdr: r.Header.Clone(), raw: string(raw)})
		code := f.code
		f.mu.Unlock()
		switch {
		case code != 0:
			http.Error(w, `{"error":{"message":"not found"}}`, code)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			serveFile(w, "testdata/openai_reasoning_stream.sse")
		case strings.HasSuffix(r.URL.Path, "/messages"):
			serveFile(w, "testdata/anthropic_thinking_stream.sse")
		case strings.HasSuffix(r.URL.Path, "/responses"):
			serveFile(w, "testdata/responses_text_stream.sse")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return f, orClient(srv.URL)
}

// answer makes each later call get the HTTP status code.
func (f *routeFake) answer(code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.code = code
}

// last returns the last request.
func (f *routeFake) last(t *testing.T) routeCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("no call reached the fake server")
	}
	return f.calls[len(f.calls)-1]
}

// routeEntry returns a preset entry with a key.
func routeEntry(preset, base, model string) config.Provider {
	return config.Provider{Preset: preset, Format: "openai", BaseURL: base, APIKey: "k", Model: model}
}

// routeSend builds the adapter of the entry and sends one call through it.
func routeSend(t *testing.T, hc *http.Client, pc config.Provider, req Request) (Result, error) {
	t.Helper()
	p, err := New("primary", pc, hc)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.Stream(ctx, req)
	if err != nil {
		return Result{}, err
	}
	return Collect(ch, nil)
}

func TestRoutedNoKeyIsUnusable(t *testing.T) {
	pc, err := config.ResolvePreset("primary", config.Provider{Preset: "opencode-go", Model: "glm-5.3"},
		func(string) (string, bool) { return "", false })
	if err != nil || pc.Unusable == "" {
		t.Fatal(err, pc.Unusable)
	}
	p, err := New("primary", pc, nil)
	if _, ok := p.(*unusable); err != nil || !ok {
		t.Fatalf("no key: %T %v", p, err)
	}
	p, err = New("primary", routeEntry("opencode-go", routeGoURL, "glm-5.3"), nil)
	r, ok := p.(*routed)
	if err != nil || !ok || r.Name() != "primary" || r.Model() != "glm-5.3" {
		t.Fatalf("with a key: %T %v", p, err)
	}
	// Another base_url turns the routes off: one adapter of the entry format.
	p, err = New("primary", routeEntry("opencode-go", "https://proxy.example.com/v1", "glm-5.3"), nil)
	if _, ok := p.(*openAI); err != nil || !ok {
		t.Fatalf("other base_url: %T %v", p, err)
	}
}

func TestRoutedPaths(t *testing.T) {
	f, hc := newRouteFake(t)
	cases := []struct{ base, model, path string }{
		{routeZenURL, "qwen3.8-max", "/inference/openai/v1/chat/completions"},
		{routeZenURL, "claude-haiku-5-5", "/inference/anthropic/v1/messages"},
		{routeZenURL, "gpt-5.5", "/inference/openai/v1/responses"},
		{routeZenURL, "mistral-large", "/inference/openai/v1/chat/completions"},
		{routeGoURL, "minimax-m3", "/inference/go/anthropic/v1/messages"},
		{routeGoURL, "minimax-m4", "/inference/go/openai/v1/chat/completions"},
		{routeGoURL, "qwen4-max", "/inference/go/anthropic/v1/messages"},
		{routeGoURL, "grok-5", "/inference/go/openai/v1/responses"},
		{routeGoURL, "hy4", "/inference/go/openai/v1/chat/completions"},
		// A base_url with a trailing slash gives no "//".
		{routeGoURL + "/", "claude-haiku-5-5", "/inference/go/anthropic/v1/messages"},
	}
	for _, c := range cases {
		preset := "opencode-zen"
		if strings.HasPrefix(c.base, routeGoURL) {
			preset = "opencode-go"
		}
		_, _ = routeSend(t, hc, routeEntry(preset, c.base, "glm-5.3"), Request{Model: c.model})
		if got := f.last(t).path; got != c.path {
			t.Errorf("%s %s: path %s, want %s", c.base, c.model, got, c.path)
		}
	}
	// An empty req.Model uses the model of the entry.
	_, _ = routeSend(t, hc, routeEntry("opencode-go", routeGoURL, "claude-haiku-5-5"), Request{})
	c := f.last(t)
	if c.path != "/inference/go/anthropic/v1/messages" || !strings.Contains(c.raw, `"model":"claude-haiku-5-5"`) {
		t.Fatalf("entry model: %s %s", c.path, c.raw)
	}
}

func TestRoutedHeaders(t *testing.T) {
	f, hc := newRouteFake(t)
	// The Anthropic routes send Authorization: Bearer and no x-api-key.
	for _, model := range []string{"minimax-m3", "claude-haiku-5-5", "qwen4-max"} {
		_, _ = routeSend(t, hc, routeEntry("opencode-go", routeGoURL, model), Request{})
		c := f.last(t)
		if !strings.HasSuffix(c.path, "/anthropic/v1/messages") || c.hdr.Get("Authorization") != "Bearer k" || c.hdr.Get("x-api-key") != "" {
			t.Errorf("%s: %s %v", model, c.path, c.hdr)
		}
	}
	// Each format keeps the preset quirk opencode_session.
	for _, model := range []string{"glm-5.3", "claude-haiku-5-5", "gpt-5.5"} {
		_, _ = routeSend(t, hc, routeEntry("opencode-zen", routeZenURL, model), Request{CacheKey: "sess-1"})
		if got := f.last(t).hdr.Get("x-opencode-session"); got != "sess-1" {
			t.Errorf("%s: x-opencode-session %q", model, got)
		}
	}
}

func TestRoutedEffortAndQuirks(t *testing.T) {
	f, hc := newRouteFake(t)
	entry := routeEntry("opencode-go", routeGoURL, "glm-5.3")
	history := []Message{{Role: RoleUser, Content: "q"}, {Role: RoleAssistant, Content: "a"}, {Role: RoleUser, Content: "q2"}}

	_, _ = routeSend(t, hc, entry, Request{Model: "glm-5.3", Effort: "medium"})
	if raw := f.last(t).raw; !strings.Contains(raw, `"reasoning_effort":"high"`) {
		t.Errorf("glm-5.3 medium: %s", raw)
	}
	_, _ = routeSend(t, hc, entry, Request{Model: "claude-haiku-5-5", Effort: "medium"})
	if raw := f.last(t).raw; !strings.Contains(raw, `"output_config":{"effort":"medium"}`) {
		t.Errorf("claude medium: %s", raw)
	}
	for _, model := range []string{"kimi-k3", "mimo-v2.6-pro"} {
		_, _ = routeSend(t, hc, entry, Request{Model: model, Messages: history})
		if raw := f.last(t).raw; !strings.Contains(raw, `"reasoning_content"`) {
			t.Errorf("%s: no reasoning_content: %s", model, raw)
		}
	}
	_, _ = routeSend(t, hc, entry, Request{Model: "hy4", Messages: history})
	if raw := f.last(t).raw; strings.Contains(raw, `"reasoning_content"`) {
		t.Errorf("hy4: reasoning_content: %s", raw)
	}

	// GPT: the cache key goes out, no encrypted include, and no stored item, even from
	// the same issuer.
	stored := &Reasoning{Issuer: "responses " + routeGoURL + "/openai/v1 gpt-5.5", Output: []json.RawMessage{
		json.RawMessage(`{"type":"reasoning","id":"rs_1","encrypted_content":"ENC"}`),
		json.RawMessage(`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"a"}]}`),
	}}
	gptHistory := []Message{{Role: RoleUser, Content: "q"}, {Role: RoleAssistant, Content: "a", Reasoning: stored}, {Role: RoleUser, Content: "q2"}}
	_, _ = routeSend(t, hc, entry, Request{Model: "gpt-5.5", CacheKey: "sess-1", Messages: gptHistory})
	raw := f.last(t).raw
	if !strings.Contains(raw, `"prompt_cache_key":"sess-1"`) {
		t.Errorf("gpt: no prompt_cache_key: %s", raw)
	}
	for _, bad := range []string{"encrypted_content", "rs_1", "msg_1"} {
		if strings.Contains(raw, bad) {
			t.Errorf("gpt: the body has %s: %s", bad, raw)
		}
	}
}

func TestRoutedIssuer(t *testing.T) {
	f, hc := newRouteFake(t)
	entry := routeEntry("opencode-go", routeGoURL, "glm-5.3")
	glm, err := routeSend(t, hc, entry, Request{Messages: []Message{{Role: RoleUser, Content: "q"}}})
	if err != nil || glm.Reasoning == nil {
		t.Fatal(err, glm.Reasoning)
	}
	eq(t, glm.Reasoning.Issuer, "openai "+routeGoURL+"/openai/v1 glm-5.3")

	fromGLM := *glm.Reasoning
	fromGLM.Output = []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"GLM PLAN","signature":"s"}`)}
	fromClaude := &Reasoning{Issuer: "anthropic " + routeGoURL + "/anthropic/v1 claude-haiku-5-5",
		Output: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"CLAUDE PLAN","signature":"s"}`)}}
	req := Request{Model: "claude-haiku-5-5", Messages: []Message{
		{Role: RoleUser, Content: "q"},
		{Role: RoleAssistant, Content: "a1", Reasoning: &fromGLM},
		{Role: RoleUser, Content: "q2"},
		{Role: RoleAssistant, Content: "a2", Reasoning: fromClaude},
		{Role: RoleUser, Content: "q3"},
	}}
	_, _ = routeSend(t, hc, entry, req)
	raw := f.last(t).raw
	if strings.Contains(raw, "GLM PLAN") || strings.Contains(raw, glm.Reasoning.Text) || !strings.Contains(raw, "CLAUDE PLAN") {
		t.Fatalf("a GLM reasoning went to Claude, or the Claude reasoning is missing: %s", raw)
	}
}

func TestRoutedErrorNamesRoute(t *testing.T) {
	f, hc := newRouteFake(t)
	entry := routeEntry("opencode-go", routeGoURL, "claude-haiku-5-5")
	_, i, ok := config.RouteOf(entry, "claude-haiku-5-5")
	if !ok {
		t.Fatal("no route")
	}
	for _, code := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		f.answer(code)
		p, err := New("primary", entry, hc)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Stream(ctx, Request{})
		if err == nil || !strings.HasPrefix(err.Error(), "provider primary (anthropic route /anthropic/v1): ") {
			t.Fatalf("%d: %v", code, err)
		}
		if se, ok := errors.AsType[*HTTPStatusError](err); !ok || se.Code != code {
			t.Fatalf("%d: the status error is lost: %v", code, err)
		}
		_, bare := p.(*routed).adapters[i].Stream(ctx, Request{})
		if bare == nil || Classify(err, VendorNone) != Classify(bare, VendorNone) {
			t.Fatalf("%d: class %v, bare class %v", code, Classify(err, VendorNone), Classify(bare, VendorNone))
		}
	}
}

func TestRoutedMaxEffort(t *testing.T) {
	f, hc := newRouteFake(t)
	entry := routeEntry("opencode-go", routeGoURL, "glm-5.3")
	for _, c := range []struct{ model, want string }{
		{"glm-5.3", `"reasoning_effort":"low"`},
		{"claude-haiku-5-5", `"output_config":{"effort":"low"}`},
		{"gpt-5.5", `"reasoning":{"effort":"low"}`},
		{"minimax-m3", ""}, // the style minimax gets no level
	} {
		_, _ = routeSend(t, hc, entry, Request{Model: c.model, MaxEffort: "low"})
		raw := f.last(t).raw
		if c.want == "" {
			if strings.Contains(raw, `"output_config"`) || strings.Contains(raw, `"thinking"`) {
				t.Errorf("%s: %s", c.model, raw)
			}
			continue
		}
		if !strings.Contains(raw, c.want) {
			t.Errorf("%s: %s", c.model, raw)
		}
	}
}
