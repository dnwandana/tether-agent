package gateway

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// modelAction is the form of a /model command.
type modelAction int

const (
	// modelShow shows the model in use and the providers: /model.
	modelShow modelAction = iota
	// modelProviders shows the same reply as modelShow in the old message: /model providers.
	modelProviders
	// modelClear removes the model override of the session: /model clear.
	modelClear
	// modelList shows a page of the model list of an entry: /model <entry> [<page>].
	modelList
	// modelRefresh gets the model list of an entry again: /model <entry> refresh.
	modelRefresh
	// modelConfig selects the model of the entry in config.yaml: /model <entry> config.
	modelConfig
	// modelUse selects a model by its position in a list: /model <entry> use <i> <stamp>.
	modelUse
	// modelSet selects a model by its ID: /model <entry>:<model>.
	modelSet
)

// modelArgs is the parsed argument text of a /model command.
type modelArgs struct {
	Action modelAction
	Entry  string
	Model  string
	Page   int
	Index  int
	Stamp  string
}

// parseModelArgs parses the argument text of /model. It returns false for an unknown form,
// so a model ID with a space is refused.
func parseModelArgs(args string) (modelArgs, bool) {
	f := strings.Fields(args)
	switch len(f) {
	case 0:
		return modelArgs{Action: modelShow}, true
	case 1:
		switch f[0] {
		case "clear":
			return modelArgs{Action: modelClear}, true
		case "providers":
			return modelArgs{Action: modelProviders}, true
		}
		if entry, model, ok := strings.Cut(f[0], ":"); ok {
			return modelArgs{Action: modelSet, Entry: entry, Model: model}, true
		}
		return modelArgs{Action: modelList, Entry: f[0], Page: 1}, true
	case 2:
		if strings.Contains(f[0], ":") {
			return modelArgs{}, false
		}
		switch f[1] {
		case "refresh":
			return modelArgs{Action: modelRefresh, Entry: f[0]}, true
		case "config":
			return modelArgs{Action: modelConfig, Entry: f[0]}, true
		}
		if n, ok := positiveInt(f[1]); ok {
			return modelArgs{Action: modelList, Entry: f[0], Page: n}, true
		}
	case 4:
		if strings.Contains(f[0], ":") || f[1] != "use" || !isStamp(f[3]) {
			return modelArgs{}, false
		}
		if n, ok := positiveInt(f[2]); ok {
			return modelArgs{Action: modelUse, Entry: f[0], Index: n, Stamp: f[3]}, true
		}
	}
	return modelArgs{}, false
}

// positiveInt returns the number in s when it is 1 or more.
func positiveInt(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1
}

// isStamp tells if s has the format of a list stamp: 4 characters of 0-9a-f.
func isStamp(s string) bool {
	if len(s) != 4 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// modelSlow reports whether the form of /model can call the model list of a provider over the network.
func modelSlow(args string) bool {
	a, ok := parseModelArgs(args)
	if !ok {
		return false
	}
	return a.Action == modelList || a.Action == modelRefresh || a.Action == modelUse
}

// cmdModel shows or changes the model of the current session. Only the forms config, use,
// <entry>:<model>, and clear change the stored override. The list forms are slow commands,
// and a stopped form sets nothing.
func cmdModel(ctx context.Context, c *CommandCtx, args string) error {
	s, err := c.current(ctx)
	if err != nil {
		return err
	}
	a, ok := parseModelArgs(args)
	if !ok {
		c.send(unknownModelForm(args))
		return nil
	}
	var pc config.Provider
	if a.Entry != "" || a.Action == modelSet {
		if _, ok := c.Deps.Providers[a.Entry]; !ok {
			c.send(Reply{Text: fmt.Sprintf("⚠️ **Unknown provider: %s**\nThe providers are: %s.",
				EscapeMarkdown(a.Entry), strings.Join(c.providerNames(), ", "))})
			return nil
		}
		if c.Deps.Cfg != nil {
			pc = c.Deps.Cfg.Providers[a.Entry]
		}
		// An entry that is not usable cannot serve a call, so no form lists it or saves it.
		if pc.Unusable != "" {
			c.send(c.unusableReply(s, a.Entry, pc))
			return nil
		}
	}
	switch a.Action {
	case modelShow:
		c.send(c.modelReply(s))
	case modelProviders:
		r := c.modelReply(s)
		r.Edit = true
		c.send(r)
	case modelClear:
		if err := c.store().SetModel(ctx, s.ID, ""); err != nil {
			return err
		}
		s.ModelOverride = ""
		c.send(Reply{Text: "🧠 **Model: default**\nThis session uses the default model again."})
	case modelList:
		c.send(c.modelListReply(ctx, s, a.Entry, a.Page, ""))
	case modelRefresh:
		c.Deps.Models.Forget(a.Entry, pc)
		c.send(c.modelListReply(ctx, s, a.Entry, 1, ""))
	case modelConfig:
		if err := c.store().SetModel(ctx, s.ID, a.Entry); err != nil {
			return err
		}
		s.ModelOverride = a.Entry
		c.send(c.modelSetReply(a.Entry, pc.Model))
	case modelSet:
		if a.Model == "" {
			c.send(Reply{Text: "⚠️ **No model after the colon**\nSend /model <provider> or /model <provider>:<model>."})
			return nil
		}
		override := a.Entry + ":" + a.Model
		if err := c.store().SetModel(ctx, s.ID, override); err != nil {
			return err
		}
		s.ModelOverride = override
		c.send(c.modelSetReply(a.Entry, a.Model))
	case modelUse:
		return cmdModelUse(ctx, c, s, a)
	default:
		c.send(unknownModelForm(args))
	}
	return nil
}

// cmdModelUse selects the model at position a.Index of the list of a.Entry. It changes the
// model only when the list still has the stamp a.Stamp, so an old button never selects a
// wrong model.
func cmdModelUse(ctx context.Context, c *CommandCtx, s *sessions.Session, a modelArgs) error {
	var pc config.Provider
	if c.Deps.Cfg != nil {
		pc = c.Deps.Cfg.Providers[a.Entry]
	}
	list, err := c.Deps.Models.Get(ctx, a.Entry, pc)
	if err != nil {
		r := c.modelListReply(ctx, s, a.Entry, 1, "")
		r.Edit = true
		c.send(r)
		return nil
	}
	if !c.kept() {
		return nil
	}
	// The stamp check comes before the range check, so a changed list never selects a model.
	if list.Stamp() != a.Stamp {
		r := c.modelListReply(ctx, s, a.Entry, 1, "The list changed. Select the model again.")
		r.Edit = true
		c.send(r)
		return nil
	}
	ids := list.All()
	if a.Index < 1 || a.Index > len(ids) {
		c.send(Reply{Text: fmt.Sprintf("⚠️ **No model at position %d**\nSend /model %s to see the list.",
			a.Index, EscapeMarkdown(a.Entry)), Edit: true})
		return nil
	}
	model := ids[a.Index-1]
	override := a.Entry + ":" + model
	if err := c.store().SetModel(ctx, s.ID, override); err != nil {
		return err
	}
	s.ModelOverride = override
	r := c.modelSetReply(a.Entry, model)
	r.Edit = true
	c.send(r)
	return nil
}

// unknownModelForm returns the reply for /model arguments that have no known form.
func unknownModelForm(args string) Reply {
	return Reply{Text: fmt.Sprintf("⚠️ **Unknown form: %s**\nSend /model, /model <provider>, /model <provider>:<model>, or /model clear.",
		EscapeMarkdown(args))}
}

// modelButtonsPerRow is the number of provider buttons in one row of the /model reply. A
// label can have the provider name after the entry name, so a row has two buttons only.
const modelButtonsPerRow = 2

// modelReply returns the reply to /model with no argument. It names the provider and the
// model that the session s uses now. On a channel with buttons, it has one button for each
// provider. A text-only channel gets the command to type.
func (c *CommandCtx) modelReply(s *sessions.Session) Reply {
	head := "default"
	if s.ModelOverride != "" {
		head = EscapeMarkdown(s.ModelOverride)
	}
	name, model := c.modelInUse(s)
	// The buttons mark the entry that the session chose. The text names the entry that
	// answers now, which is the served entry when the first entry of the chain failed.
	shown, warning := name, ""
	if ag := c.Deps.Agent; ag != nil {
		if ms := ag.CurrentModel(s); ms.Name != "" {
			shown, model, warning = ms.Name, ms.Model, fallbackWarning(ms.Fallback, nowFunc())
		}
	}
	// The chain skips an entry that is not usable, so the text names the entry that answers.
	if served := c.servedEntry(s); served != shown {
		shown, model = served, ""
		if c.Deps.Cfg != nil {
			model = c.Deps.Cfg.Providers[served].Model
		}
	}
	text := fmt.Sprintf("🧠 **Model: %s**\n`%s`", head, shown)
	if label := c.labelOf(shown); label != shown {
		text += label[len(shown):]
	}
	if model != "" {
		text += " · " + EscapeMarkdown(model)
	}
	// A stored override to an entry that is not usable gets a line that tells where the
	// calls go. This line comes before the fallback warning.
	stored := ""
	if name != "primary" && c.isUnusable(name) {
		stored = "⚠️ " + EscapeMarkdown(name) + " is not usable, so calls go to primary."
		if cause := c.Deps.Cfg.Providers[name].UnusableCause; cause != "" {
			stored = "⚠️ " + EscapeMarkdown(name) + " has " + cause + ", so calls go to primary."
		}
		if !c.interactive() {
			stored += " Send /model " + EscapeMarkdown(name) + " to see how to fix it, or /model clear."
		}
		text += "\n" + stored
	}
	if warning != "" {
		text += "\n" + warning
	}
	names := c.providerNames()
	if !c.interactive() {
		labels := make([]string, len(names))
		for i, n := range names {
			label := c.labelOf(n)
			if c.isUnusable(n) {
				if label == n {
					label = n + " (not usable)"
				} else {
					label = strings.TrimSuffix(label, ")") + ", not usable)"
				}
			}
			labels[i] = EscapeMarkdown(label)
		}
		text += fmt.Sprintf("\nSend /model <provider> to see its models. The providers are: %s.", strings.Join(labels, ", "))
		return Reply{Text: text}
	}
	var rows [][]Button
	anyUnusable := false
	for i, n := range names {
		if i%modelButtonsPerRow == 0 {
			rows = append(rows, nil)
		}
		label := c.labelOf(n)
		if c.isUnusable(n) {
			label = "⚠️ " + label
			anyUnusable = true
		}
		if n == name {
			label = "✓ " + label
		}
		rows[len(rows)-1] = append(rows[len(rows)-1], Button{Text: label, Data: "/model " + n})
	}
	if stored != "" {
		rows = append(rows, []Button{{Text: "↺ Use the default", Data: "/model clear"}})
		return Reply{Text: text, Buttons: rows}
	}
	text += "\nTap a provider to see its models."
	if anyUnusable {
		text += " ⚠️ marks a provider that is not usable."
	}
	return Reply{Text: text, Buttons: rows}
}

// modelInUse returns the provider name and the model that the session s uses now: the
// model override when it names a known provider, else the default provider "primary".
func (c *CommandCtx) modelInUse(s *sessions.Session) (name, model string) {
	name = "primary"
	if s.ModelOverride != "" {
		n, m, _ := strings.Cut(s.ModelOverride, ":")
		if _, ok := c.Deps.Providers[n]; ok {
			name, model = n, m
		}
	}
	if model == "" {
		if p := c.Deps.Providers[name]; p != nil {
			model = p.Model()
		}
	}
	if model == "" && c.Deps.Cfg != nil {
		model = c.Deps.Cfg.Providers[name].Model
	}
	return name, model
}

// servedEntry returns the provider entry that answers for the session s now. The chain
// skips an entry that is not usable, so such an entry gives primary.
func (c *CommandCtx) servedEntry(s *sessions.Session) string {
	name, _ := c.modelInUse(s)
	if ag := c.Deps.Agent; ag != nil {
		if ms := ag.CurrentModel(s); ms.Name != "" {
			name = ms.Name
		}
	}
	if name != "primary" && c.Deps.Cfg != nil && c.Deps.Cfg.Providers[name].Unusable != "" {
		return "primary"
	}
	return name
}

// entryLabel returns the label of a provider entry for a button or a reply. The label adds
// the name of the preset row (Preset.Name) when the entry name does not already say it.
func entryLabel(name string, p config.Provider) string {
	if p.Preset == "" || name == p.Preset {
		return name
	}
	pr, ok := config.PresetByID(p.Preset)
	if !ok || pr.Group == "" {
		return name
	}
	return name + " (" + pr.Name() + ")"
}

// labelOf returns the entryLabel of the entry name with its config.Provider from the config.
// A nil config gives the zero config.Provider.
func (c *CommandCtx) labelOf(name string) string {
	var p config.Provider
	if c.Deps.Cfg != nil {
		p = c.Deps.Cfg.Providers[name]
	}
	return entryLabel(name, p)
}

// isUnusable returns true when the config marks the provider entry name as not usable. A nil
// config gives false.
func (c *CommandCtx) isUnusable(name string) bool {
	return c.Deps.Cfg != nil && c.Deps.Cfg.Providers[name].Unusable != ""
}

// modelSetReply returns the confirmation of a model change to the entry and the model. An
// empty model gives no model line.
func (c *CommandCtx) modelSetReply(entry, model string) Reply {
	text := "🧠 **Model: " + EscapeMarkdown(c.labelOf(entry)) + "**"
	switch {
	case model == "":
	case strings.Contains(model, "`"):
		// A code span cannot hold a backtick, so the model is escaped text.
		text += "\n" + EscapeMarkdown(model)
	default:
		// A code span shows its text literally, so the model is not escaped.
		text += "\n`" + model + "`"
	}
	return Reply{
		Text:    text + "\nThis session uses it from the next message.",
		Buttons: [][]Button{{{Text: "↺ Use the default", Data: "/model clear"}}},
		Edit:    true,
	}
}

// providerNames returns the provider names in order.
func (c *CommandCtx) providerNames() []string {
	names := make([]string, 0, len(c.Deps.Providers))
	for n := range c.Deps.Providers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// effortDefault is the /effort argument that removes the effort of the session.
const effortDefault = "default"

// effortButtons is the order of the /effort buttons, in two rows of effortButtonsPerRow.
var effortButtons = []string{effortDefault, "none", "low", "medium", "high", "xhigh", "max", "minimal"}

// effortButtonsPerRow is the number of buttons in one row of the /effort reply.
const effortButtonsPerRow = 4

// effortLevelList returns the permitted /effort arguments for a reply.
func effortLevelList() string {
	return effortDefault + ", " + strings.Join(config.EffortLevels, ", ")
}

func cmdEffort(ctx context.Context, c *CommandCtx, args string) error {
	level := strings.ToLower(strings.TrimSpace(args))
	if level != "" && level != effortDefault && !slices.Contains(config.EffortLevels, level) {
		c.send(Reply{Text: fmt.Sprintf("⚠️ **Unknown effort: %s**\nThe levels are: %s.", EscapeMarkdown(level), effortLevelList())})
		return nil
	}
	s, err := c.current(ctx)
	if err != nil {
		return err
	}
	switch level {
	case "":
		c.send(c.effortReply(s))
	case effortDefault:
		if err := c.store().SetEffort(ctx, s.ID, ""); err != nil {
			return err
		}
		s.Effort = ""
		c.send(Reply{Text: "🧠 **Effort: default**\nThis session uses the default again."})
	default:
		if err := c.store().SetEffort(ctx, s.ID, level); err != nil {
			return err
		}
		s.Effort = level
		text := fmt.Sprintf("🧠 **Effort: %s**\nThis session uses it from the next message.", level)
		if !c.interactive() {
			text += "\nSend /effort default to use the default again."
		}
		c.send(Reply{Text: text, Buttons: [][]Button{{{Text: "↺ Use the default", Data: "/effort default"}}}})
	}
	return nil
}

// effortReply returns the reply to /effort with no argument. It names the effort of the
// session s, the first entry of its chain, and the source of the effort. On a channel with
// buttons, it has one button for each level. A text-only channel gets the command to type.
func (c *CommandCtx) effortReply(s *sessions.Session) Reply {
	st := agent.EffortState{Level: s.Effort}
	if c.Deps.Agent != nil {
		st = c.Deps.Agent.EffortState(s)
	}
	head := st.Level
	if head == "" {
		head = effortDefault
	}
	text := "🧠 **Effort: " + head + "**"
	if st.Entry != "" {
		text += "\n`" + st.Entry + "`"
		if st.Model != "" {
			text += " · " + EscapeMarkdown(st.Model)
		}
		text += " · " + st.Source
	}
	if st.Rejected {
		text += fmt.Sprintf("\n⚠️ %s rejects the effort \"%s\". The provider default applies.", EscapeMarkdown(st.Model), st.Level)
	}
	if !c.interactive() {
		return Reply{Text: text + "\nSend /effort <level>. The levels are: " + effortLevelList() + "."}
	}
	var rows [][]Button
	for i, l := range effortButtons {
		if i%effortButtonsPerRow == 0 {
			rows = append(rows, nil)
		}
		label := l
		if l == head {
			label = "✓ " + l
		}
		rows[len(rows)-1] = append(rows[len(rows)-1], Button{Text: label, Data: "/effort " + l})
	}
	return Reply{Text: text + "\nSelect the effort for this session:", Buttons: rows}
}
