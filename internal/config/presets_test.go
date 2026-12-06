package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// wantZenRoutes is the route table of opencode-zen.
var wantZenRoutes = []Route{
	{Models: []string{"qwen3.8-max"}, Format: "openai", Path: "/openai/v1", EffortStyle: "qwen", Quirks: []string{"reasoning_content"}},
	{Prefixes: []string{"claude-"}, Format: "anthropic", Path: "/anthropic/v1", EffortStyle: "anthropic", Quirks: []string{"bearer_auth"}},
	{Prefixes: []string{"qwen"}, Format: "anthropic", Path: "/anthropic/v1", EffortStyle: "anthropic-std", Quirks: []string{"bearer_auth"}},
	{Prefixes: []string{"gpt-", "muse-"}, Format: "responses", Path: "/openai/v1", EffortStyle: "responses", Quirks: []string{"prompt_cache_key", "no_encrypted_reasoning"}},
	{Prefixes: []string{"grok-"}, Format: "responses", Path: "/openai/v1", EffortStyle: "xai", Quirks: []string{"prompt_cache_key", "no_encrypted_reasoning"}},
	{Prefixes: []string{"glm-", "kimi-"}, Format: "openai", Path: "/openai/v1", EffortStyle: "glm-think", Quirks: []string{"reasoning_content"}},
	{Prefixes: []string{"deepseek-"}, Format: "openai", Path: "/openai/v1", EffortStyle: "glm", Quirks: []string{"reasoning_content"}},
	{Prefixes: []string{"minimax-"}, Format: "openai", Path: "/openai/v1", EffortStyle: "chat", Quirks: []string{"reasoning_content"}},
	{Format: "openai", Path: "/openai/v1", EffortStyle: "chat"},
}

// wantGoRoutes is the route table of opencode-go. Row 1 comes before row 2,
// because minimax-m3 also has the prefix minimax-.
var wantGoRoutes = []Route{
	{Models: []string{"minimax-m3"}, Format: "anthropic", Path: "/anthropic/v1", EffortStyle: "minimax", Quirks: []string{"bearer_auth"}},
	{Models: []string{"hy4-flash"}, Prefixes: []string{"minimax-", "mimo-", "longcat-", "step-", "beam-"}, Format: "openai", Path: "/openai/v1", EffortStyle: "chat", Quirks: []string{"reasoning_content"}},
	{Prefixes: []string{"claude-"}, Format: "anthropic", Path: "/anthropic/v1", EffortStyle: "anthropic", Quirks: []string{"bearer_auth"}},
	{Prefixes: []string{"qwen"}, Format: "anthropic", Path: "/anthropic/v1", EffortStyle: "anthropic-std", Quirks: []string{"bearer_auth"}},
	{Prefixes: []string{"gpt-", "muse-"}, Format: "responses", Path: "/openai/v1", EffortStyle: "responses", Quirks: []string{"prompt_cache_key", "no_encrypted_reasoning"}},
	{Prefixes: []string{"grok-"}, Format: "responses", Path: "/openai/v1", EffortStyle: "xai", Quirks: []string{"prompt_cache_key", "no_encrypted_reasoning"}},
	{Prefixes: []string{"glm-", "kimi-"}, Format: "openai", Path: "/openai/v1", EffortStyle: "glm-think", Quirks: []string{"reasoning_content"}},
	{Prefixes: []string{"deepseek-"}, Format: "openai", Path: "/openai/v1", EffortStyle: "glm", Quirks: []string{"reasoning_content"}},
	{Format: "openai", Path: "/openai/v1", EffortStyle: "chat"},
}

// TestPresetsSorted checks that the table is in ascending order of the ID and of the group, so
// the wizard menu is in alphabetical order. A new preset goes into its sorted place.
func TestPresetsSorted(t *testing.T) {
	ps := Presets()
	for i := 1; i < len(ps); i++ {
		a, b := ps[i-1], ps[i]
		if a.ID >= b.ID {
			t.Errorf("preset %q comes before %q", a.ID, b.ID)
		}
		if strings.ToLower(a.Group) > strings.ToLower(b.Group) {
			t.Errorf("group %q comes before %q", a.Group, b.Group)
		}
	}
}

func TestPresetTable(t *testing.T) {
	want := []string{"alibaba", "anthropic", "deepseek", "minimax", "moonshot", "ollama-cloud",
		"openai", "opencode-go", "opencode-zen", "openrouter", "xai", "zai", "zai-coding"}
	got := Presets()
	if len(got) != len(want) {
		t.Fatalf("len %d", len(got))
	}
	for i, id := range want {
		eq(t, got[i].ID, id)
	}
	cases := []struct {
		id, format, url, key, style string
		quirks                      []string
	}{
		{"xai", "responses", "https://api.x.ai/v1", "XAI_API_KEY", "xai", []string{"conv_id_header", "prompt_cache_key"}},
		{"openrouter", "openai", "https://openrouter.ai/api/v1", "OPENROUTER_API_KEY", "openrouter", []string{"openrouter_headers", "session_id"}},
		{"openai", "responses", "https://api.openai.com/v1", "OPENAI_API_KEY", "responses", []string{"prompt_cache_key"}},
		{"anthropic", "anthropic", "https://api.anthropic.com", "ANTHROPIC_API_KEY", "anthropic", nil},
		{"zai", "openai", "https://api.z.ai/api/paas/v4", "ZAI_API_KEY", "glm-think", []string{"reasoning_content", "keep_thinking"}},
		{"zai-coding", "openai", "https://api.z.ai/api/coding/paas/v4", "ZAI_API_KEY", "glm-think", []string{"reasoning_content"}},
		{"deepseek", "openai", "https://api.deepseek.com/v1", "DEEPSEEK_API_KEY", "glm", []string{"reasoning_content"}},
		{"moonshot", "openai", "https://api.moonshot.ai/v1", "MOONSHOT_API_KEY", "glm-think", []string{"reasoning_content", "prompt_cache_key"}},
		{"alibaba", "openai", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", "DASHSCOPE_API_KEY", "qwen", []string{"reasoning_content"}},
		{"minimax", "anthropic", "https://api.minimax.io/anthropic", "MINIMAX_API_KEY", "minimax", []string{"bearer_auth"}},
		{"ollama-cloud", "openai", "https://ollama.com/v1", "OLLAMA_API_KEY", "ollama", nil},
		{"opencode-zen", "openai", "https://opencode.ai/inference", "OPENCODE_ZEN_API_KEY", "chat", []string{"opencode_session"}},
		{"opencode-go", "openai", "https://opencode.ai/inference/go", "OPENCODE_GO_API_KEY", "chat", []string{"opencode_session"}},
	}
	for _, c := range cases {
		p, ok := PresetByID(c.id)
		if !ok || p.Format != c.format || p.BaseURL != c.url || p.KeyEnv != c.key || p.EffortStyle != c.style ||
			!slices.Equal(p.Quirks, c.quirks) || p.Group == "" || p.KeyEnv == "" {
			t.Errorf("%s: %+v", c.id, p)
		}
	}
	routes := map[string][]Route{"opencode-zen": wantZenRoutes, "opencode-go": wantGoRoutes}
	for _, p := range Presets() {
		if !reflect.DeepEqual(p.Routes, routes[p.ID]) {
			t.Errorf("%s routes:\n got %+v\nwant %+v", p.ID, p.Routes, routes[p.ID])
		}
	}
	for _, id := range []string{"alibaba-coding", "ollama"} {
		if _, ok := PresetByID(id); ok {
			t.Fatalf("%s must not exist", id)
		}
	}
	eq(t, strings.Join(PresetIDs(), ","),
		"alibaba,anthropic,deepseek,minimax,moonshot,ollama-cloud,openai,opencode-go,opencode-zen,openrouter,xai,zai,zai-coding")
	// Only openrouter and alibaba send cache parts, for these model families.
	families := map[string][]string{"openrouter": {"claude", "qwen", "kimi"}, "alibaba": {"qwen"}}
	for _, p := range Presets() {
		if !slices.Equal(p.CacheFamilies, families[p.ID]) {
			t.Errorf("%s cache families: got %v, want %v", p.ID, p.CacheFamilies, families[p.ID])
		}
	}
	// The table is a copy.
	or, _ := PresetByID("openrouter")
	or.CacheFamilies[0] = "changed"
	again, _ := PresetByID("openrouter")
	eq(t, again.CacheFamilies[0], "claude")
}

func TestCacheFamiliesOf(t *testing.T) {
	cases := []struct {
		name string
		p    Provider
		want []string
	}{
		{"openrouter, empty base_url", Provider{Preset: "openrouter"}, []string{"claude", "qwen", "kimi"}},
		{"openrouter, trailing slash", Provider{Preset: "openrouter", BaseURL: "https://openrouter.ai/api/v1/"}, []string{"claude", "qwen", "kimi"}},
		{"openrouter, other URL", Provider{Preset: "openrouter", BaseURL: "https://proxy.example/v1"}, nil},
		{"alibaba", Provider{Preset: "alibaba", BaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"}, []string{"qwen"}},
		{"moonshot", Provider{Preset: "moonshot"}, nil},
		{"no preset", Provider{Format: "openai", BaseURL: "https://openrouter.ai/api/v1"}, nil},
	}
	for _, c := range cases {
		if got := CacheFamiliesOf(c.p); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPresetName(t *testing.T) {
	for id, want := range map[string]string{
		"deepseek":     "DeepSeek",
		"opencode-go":  "OpenCode Go",
		"opencode-zen": "OpenCode Zen",
		"zai":          "Z.AI Pay as you go",
		"zai-coding":   "Z.AI Coding Plan",
	} {
		p, _ := PresetByID(id)
		eq(t, p.Name(), want)
	}
}

func TestPresetGroups(t *testing.T) {
	// The wizard shows one item for Z.AI and one item for OpenCode. Each item asks a
	// second question. Ollama has one row, so it asks no second question.
	for id, want := range map[string][2]string{
		"zai":          {"Z.AI", "Pay as you go"},
		"zai-coding":   {"Z.AI", "Coding Plan"},
		"opencode-go":  {"OpenCode", "Go"},
		"opencode-zen": {"OpenCode", "Zen"},
		"ollama-cloud": {"Ollama", ""},
	} {
		p, _ := PresetByID(id)
		eq(t, p.Group, want[0])
		eq(t, p.Choice, want[1])
	}
}

func TestPresetsReturnsACopy(t *testing.T) {
	p := Presets()
	p[0].ID = "changed"
	p[0].Quirks[0] = "changed"
	q, _ := PresetByID("alibaba")
	eq(t, q.ID, "alibaba")
	eq(t, q.Quirks[0], "reasoning_content")

	// A change of a route of Presets() or of PresetByID does not reach the table.
	for _, change := range []func() Preset{
		func() Preset { return Presets()[7] },
		func() Preset { g, _ := PresetByID("opencode-go"); return g },
	} {
		g := change()
		eq(t, g.ID, "opencode-go")
		g.Routes[0].Format = "changed"
		g.Routes[0].Models[0] = "changed"
		g.Routes[0].Quirks[0] = "changed"
		g.Routes[1].Prefixes[0] = "changed"
		g.Routes = append(g.Routes[:1], g.Routes[2:]...)
		again, _ := PresetByID("opencode-go")
		if !reflect.DeepEqual(again.Routes, wantGoRoutes) {
			t.Fatalf("the table changed: %+v", again.Routes)
		}
	}
}

// TestPresetRoutesEndWithDefault checks the shape of each route table. The default route is
// last, and its format and style are those of the preset row.
func TestPresetRoutesEndWithDefault(t *testing.T) {
	formats := []string{"openai", "anthropic", "responses"}
	n := 0
	for _, p := range Presets() {
		if len(p.Routes) == 0 {
			continue
		}
		n++
		last := p.Routes[len(p.Routes)-1]
		if len(last.Models) != 0 || len(last.Prefixes) != 0 {
			t.Errorf("%s: the last route is not the default: %+v", p.ID, last)
		}
		if last.Format != p.Format || last.EffortStyle != p.EffortStyle {
			t.Errorf("%s: the default route %s/%s differs from the preset %s/%s",
				p.ID, last.Format, last.EffortStyle, p.Format, p.EffortStyle)
		}
		for i, r := range p.Routes {
			if !slices.Contains(formats, r.Format) {
				t.Errorf("%s route %d: format %q", p.ID, i, r.Format)
			}
			if !strings.HasPrefix(r.Path, "/") || r.EffortStyle == "" {
				t.Errorf("%s route %d: path %q, style %q", p.ID, i, r.Path, r.EffortStyle)
			}
			if i < len(p.Routes)-1 && len(r.Models) == 0 && len(r.Prefixes) == 0 {
				t.Errorf("%s route %d: only the last route can match all models", p.ID, i)
			}
		}
	}
	eq(t, n, 2)
}

func TestNewConfigDefaults(t *testing.T) {
	d := Default()
	if d.Agent.Fallback != nil {
		t.Fatal("agent.fallback default must be nil")
	}
	eq(t, strings.Join(EffortLevels, ","), "none,minimal,low,medium,high,xhigh,max")
}

func TestOpenCodeOnURL(t *testing.T) {
	for _, c := range []struct {
		name, preset, base string
		want               bool
	}{
		{"zen on the preset URL", "opencode-zen", "https://opencode.ai/inference", true},
		{"go on the preset URL", "opencode-go", "https://opencode.ai/inference/go", true},
		{"go with a trailing slash", "opencode-go", "https://opencode.ai/inference/go/", true},
		{"go with an empty base URL", "opencode-go", "", true},
		{"zen with an empty base URL", "opencode-zen", "", true},
		{"go on another host", "opencode-go", "https://proxy.example/v1", false},
		{"zen on the Go URL", "opencode-zen", "https://opencode.ai/inference/go", false},
		{"go on the Zen URL", "opencode-go", "https://opencode.ai/inference", false},
		{"openrouter on its preset URL", "openrouter", "https://openrouter.ai/api/v1", false},
		{"no preset on the Go URL", "", "https://opencode.ai/inference/go", false},
		{"unknown preset", "opencode", "https://opencode.ai/inference", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := OpenCodeOnURL(Provider{Preset: c.preset, BaseURL: c.base}); got != c.want {
				t.Fatalf("OpenCodeOnURL(%q, %q) = %v, want %v", c.preset, c.base, got, c.want)
			}
		})
	}
}

func TestCheckModelID(t *testing.T) {
	const canonical = "deepseek/deepseek-v4.1-flash-1017"
	for _, c := range []struct {
		name, preset, base, id string
		bad                    bool
	}{
		{"go slash on the preset URL", "opencode-go", "https://opencode.ai/inference/go", canonical, true},
		{"go slash with an empty base URL", "opencode-go", "", canonical, true},
		{"zen slash on the preset URL", "opencode-zen", "https://opencode.ai/inference", canonical, true},
		{"zen slash with an empty base URL", "opencode-zen", "", canonical, true},
		{"go bare ID", "opencode-go", "https://opencode.ai/inference/go", "deepseek-v4.1-flash", false},
		{"zen bare ID with an empty base URL", "opencode-zen", "", "deepseek-v4.1-flash", false},
		{"openrouter slash", "openrouter", "", "z-ai/glm-5.3", false},
		{"go slash on another base URL", "opencode-go", "https://proxy.example/v1", canonical, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := CheckModelID(Provider{Preset: c.preset, BaseURL: c.base}, c.id)
			if !c.bad {
				if err != nil {
					t.Fatalf("CheckModelID(%q) = %v, want nil", c.id, err)
				}
				return
			}
			if err == nil || err.Error() != `an OpenCode model ID has no "/"` {
				t.Fatalf("CheckModelID(%q) = %v, want the OpenCode error", c.id, err)
			}
		})
	}
}
