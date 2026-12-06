package provider

import (
	"strings"
	"testing"
)

func TestCacheFamily(t *testing.T) {
	cases := map[string]string{
		"claude-sonnet-4-5":                 "claude",
		"anthropic/claude-opus-4.1":         "claude",
		"Anthropic/Claude-Haiku-5-5":        "claude",
		"openrouter/anthropic/claude-x":     "claude",
		"qwen/qwen3-coder":                  "qwen",
		"qwen3.8-max":                       "qwen",
		"moonshotai/kimi-k2.6":              "kimi",
		"kimi-k2-thinking":                  "kimi",
		"deepseek/deepseek-v4.1-flash-1017": "",
		"minimax-m3":                        "",
		"glm-5.3":                           "",
		"gpt-5.5":                           "",
		"my-claude-proxy":                   "",
		"":                                  "",
	}
	for model, want := range cases {
		if got := cacheFamily(model); got != want {
			t.Errorf("%q: got %q, want %q", model, got, want)
		}
	}
}

func TestValidSplit(t *testing.T) {
	sys := "BASE\n\n## CONTEXT\n- Time zone: UTC"
	stable := strings.Index(sys, "\n\n## CONTEXT\n")
	cases := []struct {
		system string
		stable int
		want   bool
	}{
		{sys, stable, true},
		{sys, 0, false},
		{sys, -1, false},
		{sys, len(sys), false},
		{sys, len(sys) + 5, false},
		{sys, 2, false},        // the rest does not start with "\n\n"
		{"BASE\n\n", 4, false}, // no text after the separator
		{"", 0, false},
	}
	for _, c := range cases {
		if got := validSplit(c.system, c.stable); got != c.want {
			t.Errorf("%q %d: got %v", c.system, c.stable, got)
		}
	}
}

func TestModelOf(t *testing.T) {
	e := endpoint{model: "claude-entry"}
	eq(t, e.modelOf(Request{}), "claude-entry")
	eq(t, e.modelOf(Request{Model: "qwen-pin"}), "qwen-pin")
}

func TestIsAnthropicHost(t *testing.T) {
	cases := map[string]bool{
		"https://api.anthropic.com":               true,
		"https://api.anthropic.com/v1":            true,
		"https://API.Anthropic.com":               true,
		"https://opencode.ai/inference/anthropic": false,
		"https://api.anthropic.com.example.com":   false,
		"https://example.com/api.anthropic.com":   false,
		"":                                        false,
	}
	for url, want := range cases {
		if got := isAnthropicHost(url); got != want {
			t.Errorf("%q: got %v, want %v", url, got, want)
		}
	}
}
