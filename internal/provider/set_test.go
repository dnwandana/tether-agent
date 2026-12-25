package provider

import (
	"reflect"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

func TestNewSetMatchesFromConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Provider.FailureSkipS = 45
	cfg.Agent.Fallback = []string{"fallback"}
	cfg.Providers = map[string]config.Provider{
		"primary":  {Format: "openai", BaseURL: "https://x/v1", APIKey: "k", Model: "m1", Vision: true, Effort: "high"},
		"fallback": {Format: "openai", BaseURL: "https://y/v1", APIKey: "k", Model: "m2"},
	}
	want, err := FromConfig(&cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSet(&cfg, want.Raw)
	if s.Default.Name() != "primary" || s.Health.Skip != 45*time.Second {
		t.Fatal(s.Default.Name(), s.Health.Skip)
	}
	if s.All["fallback"] != want.Raw["fallback"] || s.All["primary"] != Provider(s.Default) {
		t.Fatal("All holds the raw entries and the default chain as primary")
	}
	if !reflect.DeepEqual(s.fallback, want.fallback) || !reflect.DeepEqual(s.vision, want.vision) ||
		!reflect.DeepEqual(s.effort, want.effort) || !reflect.DeepEqual(s.vendor, want.vendor) ||
		!reflect.DeepEqual(s.codingPlan, want.codingPlan) || !reflect.DeepEqual(s.routed, want.routed) {
		t.Fatalf("NewSet must copy the same config values as FromConfig: %+v", s)
	}
}

// A test set needs no "primary" entry in the config: an entry with no config row has no flags.
func TestNewSetWithRawOnly(t *testing.T) {
	cfg := config.Default()
	p := NewOpenAI("primary", "http://127.0.0.1:1", "k", "m", nil)
	s := NewSet(&cfg, map[string]Provider{"primary": p})
	if s.Default.Name() != "primary" || s.vision["primary"] {
		t.Fatal(s.Default.Name())
	}
}
