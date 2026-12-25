package provider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// Provider streams one model call.
//
// Stream returns an error when the call fails before the response stream
// starts. After a successful return, the channel gives the events and
// closes at the end. The last event is EventDone or EventError.
type Provider interface {
	Stream(ctx context.Context, req Request) (<-chan Event, error)
	Name() string
	Model() string
}

// ErrBeforeFirstByte marks a failure before the first byte with no HTTP status, for example
// a connection error, an unusable entry, or a chain with no vision entry. Classify gives the
// action. A bad HTTP status wraps only an HTTPStatusError.
var ErrBeforeFirstByte = errors.New("provider failed before the first byte")

// ErrConnection marks a transport failure, for example a refused connection or a reset. It is
// always wrapped with ErrBeforeFirstByte. The chain and a cron run retry it, but not an
// unusable entry or the vision error, which also wrap ErrBeforeFirstByte.
var ErrConnection = errors.New("provider connection failed")

// endpoint holds the settings that the adapters share: the entry name, the
// wire format, the connection, the quirks of the preset, and the effort
// style.
type endpoint struct {
	name, format, baseURL, apiKey, model string
	hc                                   *http.Client
	quirks                               map[string]bool
	effortStyle                          string
	// maxTokens is max_tokens of an Anthropic call that sets none. 0 uses 8192.
	maxTokens int
	// noCache is true with provider.cache_ttl: off. The adapter then sends no cache marker,
	// no cache part, and no cache key. The x-opencode-session header stays.
	noCache bool
	// families are the model families that get cache parts on the chat format.
	families []string
}

// newEndpoint returns the endpoint of the config entry p. The quirks and
// the effort style come from the preset of p. An endpoint on the host
// opencode.ai also gets the quirk opencode_session.
func newEndpoint(name string, p config.Provider, hc *http.Client) endpoint {
	e := endpoint{
		name: name, format: p.Format, baseURL: p.BaseURL, apiKey: p.APIKey, model: p.Model,
		hc: hc, effortStyle: config.EffortStyleOf(p),
	}
	if q := config.QuirksOf(p); len(q) > 0 {
		e.quirks = make(map[string]bool, len(q))
		for _, k := range q {
			e.quirks[k] = true
		}
	}
	if isOpenCodeHost(p.BaseURL) {
		if e.quirks == nil {
			e.quirks = map[string]bool{}
		}
		e.quirks["opencode_session"] = true
	}
	e.families = config.CacheFamiliesOf(p)
	return e
}

// issuer returns "<format> <baseURL> <model>". An empty model uses the
// model of the endpoint. Stored reasoning goes back only to its issuer.
func (e endpoint) issuer(model string) string {
	if model == "" {
		model = e.model
	}
	return e.format + " " + e.baseURL + " " + model
}

// has reports whether the endpoint has the quirk.
func (e endpoint) has(quirk string) bool { return e.quirks[quirk] }

// unusable is the adapter of an entry that cannot serve a call, for
// example an entry with no API key. Each call fails before the first byte.
// ChainFor leaves it out of each chain, except as "primary".
type unusable struct {
	name, model, reason string
}

func (u *unusable) Name() string  { return u.name }
func (u *unusable) Model() string { return u.model }

// Stream returns the load error of the entry. It makes no network call.
func (u *unusable) Stream(context.Context, Request) (<-chan Event, error) {
	return nil, fmt.Errorf("provider %s: %w: %s", u.name, ErrBeforeFirstByte, u.reason)
}

// New returns NewWith with the default max_tokens of an Anthropic call.
func New(name string, p config.Provider, hc *http.Client) (Provider, error) {
	return NewWith(name, p, hc, 0)
}

// Options holds the settings of the config that apply to each entry.
type Options struct {
	// AnthropicMaxTokens is max_tokens of an Anthropic call that sets none. A value of 0
	// or less uses 8192.
	AnthropicMaxTokens int
	// NoCache is true with provider.cache_ttl: off.
	NoCache bool
}

// NewWith returns NewWithOptions with the cache on. anthropicMaxTokens is max_tokens of an
// Anthropic call that sets none.
func NewWith(name string, p config.Provider, hc *http.Client, anthropicMaxTokens int) (Provider, error) {
	return NewWithOptions(name, p, hc, Options{AnthropicMaxTokens: anthropicMaxTokens})
}

// NewWithOptions returns the adapter for one config entry. An entry with Unusable
// set gets an adapter that fails each call. A nil hc uses http.DefaultClient.
// opt.AnthropicMaxTokens is max_tokens of an Anthropic call that sets none. A
// value of 0 or less uses 8192. opt.NoCache turns off each cache marker and key of
// the adapter. An entry whose preset has routes, on the preset
// URL, gets a routed adapter with one adapter for each route.
func NewWithOptions(name string, p config.Provider, hc *http.Client, opt Options) (Provider, error) {
	if p.Unusable != "" {
		return &unusable{name: name, model: p.Model, reason: p.Unusable}, nil
	}
	if routes := config.RoutesOf(p); len(routes) > 0 {
		return newRouted(name, p, hc, opt, routes), nil
	}
	switch p.Format {
	case "openai":
		e := newEndpoint(name, p, hc)
		e.noCache = opt.NoCache
		return newOpenAI(e), nil
	case "anthropic":
		e := newEndpoint(name, p, hc)
		e.maxTokens = opt.AnthropicMaxTokens
		e.noCache = opt.NoCache
		return newAnthropic(e), nil
	case "responses":
		e := newEndpoint(name, p, hc)
		e.noCache = opt.NoCache
		return newResponses(e), nil
	default:
		return nil, fmt.Errorf("provider %s: format must be openai | anthropic | responses, not %q", name, p.Format)
	}
}

// Set holds the providers of a config. Raw holds the adapter of each entry
// by name. All is Raw with "primary" set to Default, for the readers that
// want the default chain. All chains share Health.
type Set struct {
	Default *Chain
	All     map[string]Provider
	Raw     map[string]Provider
	Health  *Health

	log        *slog.Logger
	fallback   []string
	vision     map[string]bool
	effort     map[string]string
	vendor     map[string]Vendor
	codingPlan map[string]bool
	routed     map[string]bool
}

// FromConfig builds the adapter of every entry of cfg.Providers, one Health,
// and the default chain [primary, FallbackList()...]. The set keeps a copy
// of the config values that it needs, so a later edit of cfg does not
// change it.
func FromConfig(cfg *config.Config, hc *http.Client, log *slog.Logger) (*Set, error) {
	if _, ok := cfg.Providers["primary"]; !ok {
		return nil, errors.New("provider: providers.primary is missing in the config. Add it to config.yaml, or run \"tether setup\"")
	}
	raw := make(map[string]Provider, len(cfg.Providers))
	for name, pc := range cfg.Providers {
		p, err := NewWithOptions(name, pc, hc, Options{
			AnthropicMaxTokens: cfg.Provider.AnthropicMaxTokens,
			NoCache:            cfg.Provider.CacheTTL == "off",
		})
		if err != nil {
			return nil, err
		}
		raw[name] = p
	}
	return newSet(cfg, raw, log), nil
}

// NewSet builds a set over the adapters of raw. It reads the flags of each
// entry from cfg. FromConfig and the tests use it.
func NewSet(cfg *config.Config, raw map[string]Provider) *Set {
	return newSet(cfg, raw, nil)
}

// newSet builds the set and its default chain. The chains use log, or
// slog.Default() when log is nil.
func newSet(cfg *config.Config, raw map[string]Provider, log *slog.Logger) *Set {
	health := NewHealth(nil)
	health.Skip = time.Duration(cfg.Provider.FailureSkipS) * time.Second
	s := &Set{
		Raw:        make(map[string]Provider, len(raw)),
		Health:     health,
		log:        log,
		fallback:   cfg.FallbackList(),
		vision:     make(map[string]bool, len(raw)),
		effort:     make(map[string]string, len(raw)),
		vendor:     make(map[string]Vendor, len(raw)),
		codingPlan: make(map[string]bool, len(raw)),
		routed:     make(map[string]bool, len(raw)),
	}
	for name, p := range raw {
		s.Raw[name] = p
		pc := cfg.Providers[name]
		s.vision[name], s.effort[name] = pc.Vision, pc.Effort
		s.vendor[name], s.codingPlan[name] = VendorOf(pc)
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

// ChainFor returns the chain [first, primary, FallbackList()...] with no
// name twice. model is a pin for the first entry only. An unknown first
// uses "primary". The chain reads Raw, so it never holds a chain. It leaves
// out each entry that is not usable, except "primary", so no chain calls an
// entry that must fail. A first entry that is not usable gives the default
// chain with no pin.
func (s *Set) ChainFor(first, model string) *Chain {
	if _, ok := s.Raw[first]; !ok {
		first = "primary"
	}
	seen := map[string]bool{}
	var entries []ChainEntry
	for _, name := range append([]string{first, "primary"}, s.fallback...) {
		p, ok := s.Raw[name]
		if !ok || seen[name] {
			continue
		}
		seen[name] = true
		if _, bad := p.(*unusable); bad && name != "primary" {
			continue
		}
		e := ChainEntry{Name: name, P: p, Vision: s.vision[name], Effort: s.effort[name],
			Vendor: s.vendor[name], CodingPlan: s.codingPlan[name], AnyEffortReject: s.routed[name]}
		if name == first {
			e.Model = model
		}
		entries = append(entries, e)
	}
	return NewChain(entries, s.Health, s.log)
}
