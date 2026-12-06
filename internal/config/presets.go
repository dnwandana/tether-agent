package config

import (
	"errors"
	"slices"
	"sort"
	"strings"
)

// Route sends the models that it matches to one wire format of a preset.
type Route struct {
	// Models are exact model IDs.
	Models []string
	// Prefixes are model-ID prefixes.
	Prefixes []string
	// Format is the wire format: openai, anthropic, or responses.
	Format string
	// Path goes after the base URL of the entry, for example "/openai/v1".
	Path string
	// EffortStyle is the effort style of the models of the route.
	EffortStyle string
	// Quirks are added to the quirks of the preset for the models of the route.
	Quirks []string
}

// Preset is one known provider endpoint. An entry with `preset: <ID>` takes its
// format, base URL, key env, and quirks from this row.
type Preset struct {
	// ID is the value of providers.<name>.preset.
	ID string
	// Group is the wizard item. Two rows can share one group.
	Group string
	// Choice is the answer to the second wizard question of a group with two rows.
	// It is empty for a group with one row.
	Choice string
	// Format is the wire format: openai, anthropic, or responses.
	Format string
	// BaseURL is the base URL of the API.
	BaseURL string
	// KeyEnv is the env var that holds the API key. Each preset has a key env.
	KeyEnv string
	// EffortStyle tells the provider package how to send the reasoning effort.
	EffortStyle string
	// Quirks are the provider flags. They apply only on the preset URL.
	Quirks []string
	// CacheFamilies are the model families that get cache_control content parts on the chat
	// format. They apply only on the preset URL.
	CacheFamilies []string
	// Routes pick the wire format for each model, in table order. The last route has no
	// Models and no Prefixes: it is the default route. Format and EffortStyle of the preset
	// are those of the default route. A preset with no routes has one format for all models.
	Routes []Route
}

// Name returns the name of the row for a label: the group, and the choice when the group
// has two rows. Examples: "DeepSeek", "OpenCode Go", "Z.AI Coding Plan".
func (p Preset) Name() string {
	if p.Choice == "" {
		return p.Group
	}
	return p.Group + " " + p.Choice
}

// removedPresets are the preset ids that are not in the table any more. The value
// tells the user what to set in place of the preset.
var removedPresets = map[string]string{
	"ollama": "For a local server, remove the preset line and set format: openai and base_url: http://localhost:11434/v1. " +
		"For Ollama Cloud, use preset: ollama-cloud",
}

// openCodeZenRoutes is the route table of opencode-zen. It follows the endpoint tables of
// the OpenCode docs and models.dev, read on 2026-12-05.
var openCodeZenRoutes = []Route{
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

// openCodeGoRoutes is the route table of opencode-go. It follows the endpoint tables of
// the OpenCode docs and models.dev, read on 2026-12-05.
var openCodeGoRoutes = []Route{
	// minimax-m3 must come before the prefix minimax-.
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

// presets is the table in wizard order, in ascending order of the ID. The URLs and the formats
// match the Hermes profiles and the docs of each provider.
var presets = []Preset{
	{ID: "alibaba", Group: "Alibaba", Format: "openai", BaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", KeyEnv: "DASHSCOPE_API_KEY",
		EffortStyle: "qwen", Quirks: []string{"reasoning_content"}, CacheFamilies: []string{"qwen"}},
	{ID: "anthropic", Group: "Anthropic", Format: "anthropic", BaseURL: "https://api.anthropic.com", KeyEnv: "ANTHROPIC_API_KEY",
		EffortStyle: "anthropic"},
	{ID: "deepseek", Group: "DeepSeek", Format: "openai", BaseURL: "https://api.deepseek.com/v1", KeyEnv: "DEEPSEEK_API_KEY",
		EffortStyle: "glm", Quirks: []string{"reasoning_content"}},
	{ID: "minimax", Group: "MiniMax", Format: "anthropic", BaseURL: "https://api.minimax.io/anthropic", KeyEnv: "MINIMAX_API_KEY",
		EffortStyle: "minimax", Quirks: []string{"bearer_auth"}},
	{ID: "moonshot", Group: "Moonshot", Format: "openai", BaseURL: "https://api.moonshot.ai/v1", KeyEnv: "MOONSHOT_API_KEY",
		EffortStyle: "glm-think", Quirks: []string{"reasoning_content", "prompt_cache_key"}},
	{ID: "ollama-cloud", Group: "Ollama", Format: "openai", BaseURL: "https://ollama.com/v1", KeyEnv: "OLLAMA_API_KEY",
		EffortStyle: "ollama"},
	{ID: "openai", Group: "OpenAI", Format: "responses", BaseURL: "https://api.openai.com/v1", KeyEnv: "OPENAI_API_KEY",
		EffortStyle: "responses", Quirks: []string{"prompt_cache_key"}},
	{ID: "opencode-go", Group: "OpenCode", Choice: "Go", Format: "openai", BaseURL: "https://opencode.ai/inference/go", KeyEnv: "OPENCODE_GO_API_KEY",
		EffortStyle: "chat", Quirks: []string{"opencode_session"}, Routes: openCodeGoRoutes},
	{ID: "opencode-zen", Group: "OpenCode", Choice: "Zen", Format: "openai", BaseURL: "https://opencode.ai/inference", KeyEnv: "OPENCODE_ZEN_API_KEY",
		EffortStyle: "chat", Quirks: []string{"opencode_session"}, Routes: openCodeZenRoutes},
	{ID: "openrouter", Group: "OpenRouter", Format: "openai", BaseURL: "https://openrouter.ai/api/v1", KeyEnv: "OPENROUTER_API_KEY",
		EffortStyle: "openrouter", Quirks: []string{"openrouter_headers", "session_id"},
		CacheFamilies: []string{"claude", "qwen", "kimi"}},
	{ID: "xai", Group: "xAI", Format: "responses", BaseURL: "https://api.x.ai/v1", KeyEnv: "XAI_API_KEY",
		EffortStyle: "xai", Quirks: []string{"conv_id_header", "prompt_cache_key"}},
	{ID: "zai", Group: "Z.AI", Choice: "Pay as you go", Format: "openai", BaseURL: "https://api.z.ai/api/paas/v4", KeyEnv: "ZAI_API_KEY",
		EffortStyle: "glm-think", Quirks: []string{"reasoning_content", "keep_thinking"}},
	{ID: "zai-coding", Group: "Z.AI", Choice: "Coding Plan", Format: "openai", BaseURL: "https://api.z.ai/api/coding/paas/v4", KeyEnv: "ZAI_API_KEY",
		EffortStyle: "glm-think", Quirks: []string{"reasoning_content"}},
}

// clonePreset returns p with its own copy of each slice, so no caller can change the table.
func clonePreset(p Preset) Preset {
	p.Quirks = slices.Clone(p.Quirks)
	p.CacheFamilies = slices.Clone(p.CacheFamilies)
	if p.Routes != nil {
		routes := make([]Route, len(p.Routes))
		for i, r := range p.Routes {
			r.Models = slices.Clone(r.Models)
			r.Prefixes = slices.Clone(r.Prefixes)
			r.Quirks = slices.Clone(r.Quirks)
			routes[i] = r
		}
		p.Routes = routes
	}
	return p
}

// EffortLevels are the permitted values of providers.<name>.effort and /effort, from
// the lowest to the highest. The empty value is also permitted and sends no field.
var EffortLevels = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// Presets returns a copy of the preset table in wizard order, which is the order of the ID.
func Presets() []Preset {
	out := make([]Preset, len(presets))
	for i, p := range presets {
		out[i] = clonePreset(p)
	}
	return out
}

// PresetByID returns the preset with the given id.
func PresetByID(id string) (Preset, bool) {
	for _, p := range presets {
		if p.ID == id {
			return clonePreset(p), true
		}
	}
	return Preset{}, false
}

// PresetIDs returns the preset ids in sorted order.
func PresetIDs() []string {
	ids := make([]string, len(presets))
	for i, p := range presets {
		ids[i] = p.ID
	}
	sort.Strings(ids)
	return ids
}

// OpenCodeOnURL reports whether p uses the opencode-go or the opencode-zen preset on the
// URL of the preset. An empty base URL counts as the preset URL.
func OpenCodeOnURL(p Provider) bool {
	if p.Preset != "opencode-go" && p.Preset != "opencode-zen" {
		return false
	}
	_, ok := presetOnURL(p)
	return ok
}

// CacheFamiliesOf returns the cache families of the preset of p. It returns nil when p has
// no preset or when p moves the preset to another host.
func CacheFamiliesOf(p Provider) []string {
	if pre, ok := presetOnURL(p); ok {
		return pre.CacheFamilies
	}
	return nil
}

// CheckModelID returns an error when id cannot be a model ID of the entry p. Today it has one
// rule: an OpenCode model ID on the preset URL has no "/". A "vendor/model" text is the
// canonical ID of the model, and OpenCode refuses it with HTTP 400.
func CheckModelID(p Provider, id string) error {
	if OpenCodeOnURL(p) && strings.Contains(id, "/") {
		return errors.New("an OpenCode model ID has no \"/\"")
	}
	return nil
}
