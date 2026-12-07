package agent

import (
	"strings"

	"github.com/dnwandana/tether-agent/internal/pricing"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// ModelState is the entry and the model that answer now for a session.
type ModelState struct {
	// Name is the entry that answers now. It is "" when the agent has no provider.
	Name          string
	Model         string
	ContextWindow int
	// Fallback.Active is false when the first entry of the chain answers.
	Fallback provider.FallbackStatus
}

// CurrentModel returns the entry and the model that answer now for the chain of s. A nil
// s gives the default chain. When the first entry is in its wait time, the result names
// the served entry, its model, and its context window.
func (a *Agent) CurrentModel(s *sessions.Session) ModelState {
	st := a.chainFor(s).FallbackStatus()
	name, model := st.FirstName, st.PrimaryModel
	if st.Active {
		name, model = st.FallbackName, st.FallbackModel
	}
	if model == "" {
		model = a.config().Providers[name].Model
	}
	return ModelState{Name: name, Model: model, ContextWindow: a.modelWindow(name, model), Fallback: st}
}

// The sources of EffortState.Source.
const (
	EffortFromSession = "this session"
	EffortFromConfig  = "from config"
	EffortDefault     = "provider default"
)

// EffortState is the reasoning effort of a session for the first entry of its chain.
type EffortState struct {
	// Level is the effort level. "" is the provider default.
	Level string
	// Source is EffortFromSession, EffortFromConfig, or EffortDefault.
	Source string
	// Entry and Model name the first entry of the chain of the session and its model.
	Entry, Model string
	// Rejected is true when the entry and the model rejected a non-empty level. Then the
	// calls send no effort, and the provider default applies.
	Rejected bool
}

// EffortState returns the effort of the session s: the value of /effort, else the config
// value of the first entry of its chain, else the provider default. A nil s gives the
// default chain.
func (a *Agent) EffortState(s *sessions.Session) EffortState {
	var st EffortState
	c := a.chainFor(s)
	st.Entry, st.Model = c.Name(), c.Model()
	pc := a.config().Providers[st.Entry]
	if st.Model == "" {
		st.Model = pc.Model
	}
	switch {
	case s != nil && s.Effort != "":
		st.Level, st.Source = s.Effort, EffortFromSession
	case pc.Effort != "":
		st.Level, st.Source = pc.Effort, EffortFromConfig
	default:
		st.Source = EffortDefault
	}
	if st.Level != "" {
		st.Rejected = a.Chains.Health.RejectsEffort(st.Entry, st.Model)
	}
	return st
}

// contextWindow returns the context window of the model of prov.
func (a *Agent) contextWindow(prov provider.Provider) int {
	return a.modelWindow(prov.Name(), prov.Model())
}

// servedWindow returns the context window of the entry that serves the calls of prov. When
// the first entry of the chain is in its wait time, it is the window of the served entry,
// as in CurrentModel.
func (a *Agent) servedWindow(prov provider.Provider) int {
	if st, ok := provider.StatusOf(prov); ok && st.Active {
		return a.modelWindow(st.FallbackName, st.FallbackModel)
	}
	return a.contextWindow(prov)
}

// modelWindow returns the context window of model in the config entry name. An empty
// model uses the model of the entry.
func (a *Agent) modelWindow(name, model string) int {
	pc := a.config().Providers[name]
	if model != "" {
		pc.Model = model
	}
	if a.Prices != nil {
		return a.Prices.ContextWindow(name, pc)
	}
	if pc.ContextWindow > 0 {
		return pc.ContextWindow
	}
	if w := a.config().Provider.DefaultContextWindow; w > 0 {
		return w
	}
	return pricing.DefaultContextWindow
}

// Meta returns the stored data of one model response. The row names the provider that
// served the call, which can be the fallback of prov (see sessions.ResultMeta). The cost is
// stamped now, so a later price change does not change the stored row. The goal judge uses
// it for the rows of its hidden session.
func (a *Agent) Meta(prov provider.Provider, out provider.Result) sessions.MessageMeta {
	m := sessions.ResultMeta(prov, out)
	if a.Prices == nil || (out.Usage.PromptTokens() == 0 && out.Usage.OutputTokens == 0) {
		return m
	}
	pc, ok := a.config().Providers[m.Provider]
	if !ok {
		return m
	}
	// A model override replaces the model of the entry, so the price is for that model.
	if m.Model != "" {
		pc.Model = m.Model
	}
	if usd, known := a.Prices.Cost(m.Provider, pc, out.Usage); known {
		m.CostUSD = &usd
	}
	return m
}

// ProviderFor returns the chain of the session s, with its /model pin. ModelOverride is
// "name" or "name:model", where name is a key of the raw adapters. An unknown name uses the
// default. The goal judge uses it when goals.judge_provider is empty.
func (a *Agent) ProviderFor(s *sessions.Session) provider.Provider {
	return a.chainFor(s)
}

// chainFor returns the chain of the session s from Chains. A pin "name:model" puts name
// first with model, then the default chain. No pin, a nil s, or an unknown name gives the
// default chain. A chain keeps its state in the shared Health, so a new chain on each call
// is cheap.
func (a *Agent) chainFor(s *sessions.Session) *provider.Chain {
	if s == nil || s.ModelOverride == "" {
		return a.Chains.ChainFor("primary", "")
	}
	name, model, _ := strings.Cut(s.ModelOverride, ":")
	if _, ok := a.Chains.Raw[name]; !ok {
		a.logger().Warn("agent: the model override names an unknown provider; the default provider is used",
			"session", s.ID, "override", s.ModelOverride)
		return a.Chains.ChainFor("primary", "")
	}
	return a.Chains.ChainFor(name, model)
}

// providerEntry returns the name of the provider entry of the session: the name of the
// model override when it names a known provider, else "primary".
func (a *Agent) providerEntry(s *sessions.Session) string {
	if s != nil && s.ModelOverride != "" {
		name, _, _ := strings.Cut(s.ModelOverride, ":")
		if _, ok := a.Chains.Raw[name]; ok {
			return name
		}
	}
	return "primary"
}
