package provider

import (
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// NewSet builds a set over the adapters of raw. It reads the flags of each
// entry from cfg. This copy lets a bench file that calls NewSet build on the
// before side of the compare.
func NewSet(cfg *config.Config, raw map[string]Provider) *Set {
	health := NewHealth(nil)
	health.Skip = time.Duration(cfg.Provider.FailureSkipS) * time.Second
	s := &Set{
		Raw:        make(map[string]Provider, len(raw)),
		Health:     health,
		fallback:   cfg.FallbackList(),
		vision:     make(map[string]bool, len(raw)),
		effort:     make(map[string]string, len(raw)),
		zai:        make(map[string]bool, len(raw)),
		codingPlan: make(map[string]bool, len(raw)),
		routed:     make(map[string]bool, len(raw)),
	}
	for name, p := range raw {
		s.Raw[name] = p
		pc := cfg.Providers[name]
		s.vision[name], s.effort[name] = pc.Vision, pc.Effort
		s.zai[name], s.codingPlan[name] = ZAIFlags(pc)
		s.routed[name] = len(config.RoutesOf(pc)) > 0
	}
	s.Default = s.ChainFor("primary", "")
	s.All = make(map[string]Provider, len(s.Raw))
	for name, p := range s.Raw {
		s.All[name] = p
	}
	s.All["primary"] = s.Default
	return s
}
