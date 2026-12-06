package provider

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/dnwandana/tether-agent/internal/config"
)

// routed is the adapter of an entry whose preset picks the wire format for each model. It
// holds one adapter for each route and sends each call to the adapter of its model.
type routed struct {
	name, model string
	entry       config.Provider // the config entry, for config.RouteOf
	routes      []config.Route
	adapters    []Provider // one for each route, in the order of routes
}

// newRouted returns the routed adapter of the entry p. It makes no network call.
// The endpoint of each route comes from p, which is on the preset URL, so each
// route keeps the quirks of the preset and adds the quirks of the route.
func newRouted(name string, p config.Provider, hc *http.Client, opt Options, routes []config.Route) *routed {
	r := &routed{
		name: name, model: p.Model, entry: p, routes: routes,
		adapters: make([]Provider, len(routes)),
	}
	base := strings.TrimRight(p.BaseURL, "/")
	for i, rt := range routes {
		e := newEndpoint(name, p, hc) // the preset quirks; a new map on each call
		e.format, e.baseURL, e.effortStyle = rt.Format, base+rt.Path, rt.EffortStyle
		e.maxTokens, e.noCache = opt.AnthropicMaxTokens, opt.NoCache
		if e.quirks == nil && len(rt.Quirks) > 0 {
			e.quirks = make(map[string]bool, len(rt.Quirks))
		}
		for _, q := range rt.Quirks {
			e.quirks[q] = true
		}
		switch rt.Format {
		case "openai":
			r.adapters[i] = newOpenAI(e)
		case "anthropic":
			r.adapters[i] = newAnthropic(e)
		case "responses":
			r.adapters[i] = newResponses(e)
		default:
			r.adapters[i] = &unusable{name: name, model: p.Model,
				reason: fmt.Sprintf("route %s has the unknown format %q", rt.Path, rt.Format)}
		}
	}
	return r
}

// Name returns the entry name.
func (r *routed) Name() string { return r.name }

// Model returns the entry model.
func (r *routed) Model() string { return r.model }

// Stream sends req to the adapter of the route of req.Model, or of the entry model when
// req.Model is empty. The request does not change.
func (r *routed) Stream(ctx context.Context, req Request) (<-chan Event, error) {
	model := req.Model
	if model == "" {
		model = r.model
	}
	route, i, ok := config.RouteOf(r.entry, model)
	if !ok || i >= len(r.adapters) {
		return nil, fmt.Errorf("provider %s: no route for the model %q", r.name, model)
	}
	ch, err := r.adapters[i].Stream(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("provider %s (%s route %s): %w", r.name, route.Format, route.Path, err)
	}
	return ch, nil
}
