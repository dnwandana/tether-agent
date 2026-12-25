package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// anthropicVersion is the value of the anthropic-version header.
const anthropicVersion = "2023-06-01"

// anthropicMaxTokens is the default max_tokens when Request.MaxTokens is not set.
const anthropicMaxTokens = 8192

// anthropicCacheBreakpoints is the most last messages that get a cache_control marker.
// anthropicMaxMarkers is the API limit of markers in one request. The layout follows
// Hermes (agent/prompt_caching.py): one marker on the last tool (only on api.anthropic.com),
// one on the stable system block (only for a Claude model with a valid split), and the
// rest on the last messages, at most 3.
const (
	anthropicCacheBreakpoints = 3
	anthropicMaxMarkers       = 4
)

// anthropic is the adapter for the Anthropic messages format.
type anthropic struct {
	endpoint
}

// NewAnthropic returns a provider that sends POST {baseURL}/v1/messages
// with streaming. When baseURL already ends with /v1, the adapter does not
// add it again. The provider has no quirks. A nil hc uses
// http.DefaultClient.
func NewAnthropic(name, baseURL, apiKey, model string, hc *http.Client) Provider {
	return newAnthropic(endpoint{name: name, format: "anthropic", baseURL: baseURL, apiKey: apiKey, model: model, hc: hc})
}

// newAnthropic returns the messages adapter for e.
func newAnthropic(e endpoint) Provider {
	return &anthropic{endpoint: e}
}

func (p *anthropic) Name() string  { return p.name }
func (p *anthropic) Model() string { return p.model }

// The request body types of the Anthropic format.
type (
	anRequest struct {
		Model     string      `json:"model"`
		MaxTokens int         `json:"max_tokens"`
		System    any         `json:"system,omitempty"`
		Messages  []anMessage `json:"messages"`
		Tools     []anTool    `json:"tools,omitempty"`
		Stream    bool        `json:"stream"`
		// The effort fields. The empty effort sends none of them, and the
		// adapter never asks for thinking on its own.
		OutputConfig *anOutputConfig `json:"output_config,omitempty"`
		Thinking     *anThinking     `json:"thinking,omitempty"`
	}
	anOutputConfig struct {
		Effort string `json:"effort"`
	}
	anThinking struct {
		Type string `json:"type"`
	}
	anMessage struct {
		Role    string    `json:"role"`
		Content []anBlock `json:"content"`
	}
	anBlock struct {
		Type         string          `json:"type"`
		Text         string          `json:"text,omitempty"`
		ID           string          `json:"id,omitempty"`
		Name         string          `json:"name,omitempty"`
		Input        json.RawMessage `json:"input,omitempty"`
		ToolUseID    string          `json:"tool_use_id,omitempty"`
		Content      string          `json:"content,omitempty"`
		Source       *anSource       `json:"source,omitempty"`
		CacheControl *anCache        `json:"cache_control,omitempty"`
		// raw is a stored thinking block. When it is set, the block
		// marshals as these bytes and the other fields do not apply.
		raw json.RawMessage
	}
	// anThinkingBlock is a finished thinking block, in the field order of
	// the API.
	anThinkingBlock struct {
		Type      string `json:"type"`
		Thinking  string `json:"thinking"`
		Signature string `json:"signature"`
	}
	// anRedactedBlock is a finished redacted_thinking block.
	anRedactedBlock struct {
		Type string `json:"type"`
		Data string `json:"data"`
	}
	anSource struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	}
	anCache struct {
		Type string `json:"type"`
		TTL  string `json:"ttl,omitempty"`
	}
	anTool struct {
		Name         string          `json:"name"`
		Description  string          `json:"description,omitempty"`
		InputSchema  json.RawMessage `json:"input_schema"`
		CacheControl *anCache        `json:"cache_control,omitempty"`
	}
)

// ttl1h reports whether a cache marker of the body has the TTL TTL1h.
func (r *anRequest) ttl1h() bool {
	has := func(c *anCache) bool { return c != nil && c.TTL == TTL1h }
	if blocks, ok := r.System.([]anBlock); ok {
		for _, b := range blocks {
			if has(b.CacheControl) {
				return true
			}
		}
	}
	for _, t := range r.Tools {
		if has(t.CacheControl) {
			return true
		}
	}
	for _, m := range r.Messages {
		for _, b := range m.Content {
			if has(b.CacheControl) {
				return true
			}
		}
	}
	return false
}

// The stream event types of the Anthropic format.
type (
	anEvent struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message *struct {
			Usage *anUsage `json:"usage"`
		} `json:"message"`
		ContentBlock *struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			Thinking  string          `json:"thinking"`
			Signature string          `json:"signature"`
			Data      string          `json:"data"`
		} `json:"content_block"`
		Delta *struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			PartialJSON string `json:"partial_json"`
			Thinking    string `json:"thinking"`
			Signature   string `json:"signature"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage *anUsage        `json:"usage"`
		Error json.RawMessage `json:"error"`
	}
	anUsage struct {
		InputTokens              int              `json:"input_tokens"`
		OutputTokens             int              `json:"output_tokens"`
		CacheReadInputTokens     int              `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int              `json:"cache_creation_input_tokens"`
		CacheCreation            *anCacheCreation `json:"cache_creation"`
	}
	anCacheCreation struct {
		Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
	}
)

// MarshalJSON writes the stored bytes of a raw block unchanged, and the
// fields of any other block.
func (b anBlock) MarshalJSON() ([]byte, error) {
	if b.raw != nil {
		return b.raw, nil
	}
	type plain anBlock
	return json.Marshal(plain(b))
}

// Stream sends req and returns the event stream.
func (p *anthropic) Stream(ctx context.Context, req Request) (<-chan Event, error) {
	body, err := p.buildRequest(req)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	h := http.Header{}
	h.Set("anthropic-version", anthropicVersion)
	switch {
	case p.apiKey == "":
	case p.has("bearer_auth"):
		h.Set("Authorization", "Bearer "+p.apiKey)
	default:
		h.Set("x-api-key", p.apiKey)
	}
	p.setSession(h, req.CacheKey, req.Session)
	base := strings.TrimRight(p.baseURL, "/")
	url := base + "/v1/messages"
	if strings.HasSuffix(base, "/v1") {
		url = base + "/messages"
	}
	resp, err := postJSON(ctx, p.hc, p.name, url, h, body, p.apiKey)
	if err != nil {
		return nil, err
	}
	ch := make(chan Event, 16)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		e := &emitter{ctx: ctx, ch: ch, provider: p.name, model: body.Model}
		if err := p.parse(e, resp, start, body.Model, body.ttl1h()); err != nil {
			e.fail(err)
		}
	}()
	return ch, nil
}

// buildRequest maps req to the Anthropic request body.
func (p *anthropic) buildRequest(req Request) (*anRequest, error) {
	out := &anRequest{
		Model:     req.Model,
		MaxTokens: req.MaxTokens,
		Stream:    true,
	}
	system := req.System
	if out.Model == "" {
		out.Model = p.model
	}
	if out.MaxTokens <= 0 {
		out.MaxTokens = anthropicMaxTokens
		if p.maxTokens > 0 {
			out.MaxTokens = p.maxTokens
		}
	}
	// add appends blocks as a message of role. It joins them to the last
	// message when that message has the same role, because the format
	// needs the roles to alternate.
	add := func(role string, blocks ...anBlock) {
		if n := len(out.Messages); n > 0 && out.Messages[n-1].Role == role {
			out.Messages[n-1].Content = append(out.Messages[n-1].Content, blocks...)
			return
		}
		out.Messages = append(out.Messages, anMessage{Role: role, Content: blocks})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case RoleSystem:
			// The format has no system role in the history. A system note
			// goes after the system prompt.
			if system != "" {
				system += "\n\n"
			}
			system += m.Content
		case RoleTool:
			add("user", anBlock{Type: "tool_result", ToolUseID: m.ToolCallID, Content: m.Content})
		case RoleAssistant:
			var blocks []anBlock
			if m.Content != "" {
				blocks = append(blocks, anBlock{Type: "text", Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				blocks = append(blocks, anBlock{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: toolInput(tc.Args)})
			}
			if len(blocks) == 0 {
				// The format does not accept an empty assistant message (Hermes).
				blocks = append(blocks, anBlock{Type: "text", Text: "(empty)"})
			}
			// The thinking blocks go first. The last block stays a text or a
			// tool_use block, because a thinking block cannot take a cache
			// marker.
			add("assistant", append(p.replayBlocks(m, out.Model), blocks...)...)
		default:
			var blocks []anBlock
			if m.Content != "" {
				blocks = append(blocks, anBlock{Type: "text", Text: m.Content})
			}
			for _, img := range m.Images {
				data, mime, err := imageData(img)
				if err != nil {
					return nil, fmt.Errorf("provider %s: image %q: %w", p.name, img.Path, err)
				}
				blocks = append(blocks, anBlock{Type: "image", Source: &anSource{Type: "base64", MediaType: mime, Data: b64(data)}})
			}
			if len(blocks) == 0 {
				blocks = append(blocks, anBlock{Type: "text", Text: "(empty)"})
			}
			add("user", blocks...)
		}
	}
	for _, t := range req.Tools {
		schema := t.Parameters
		if len(schema) == 0 {
			schema = emptySchema
		}
		out.Tools = append(out.Tools, anTool{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	// The cache layout (Hermes system_and_3): the tools marker, the system marker, and
	// the message markers share the limit of 4 markers. All markers have the same TTL.
	var mark *anCache
	if !p.noCache {
		mark = &anCache{Type: "ephemeral"}
		if req.CacheTTL == TTL1h && isAnthropicHost(p.baseURL) {
			mark.TTL = TTL1h
		}
	}
	used := 0
	switch {
	case system == "":
	case mark != nil && cacheFamily(p.modelOf(req)) == "claude" && validSplit(req.System, req.SystemStable):
		// The notes stay at the end of the last block, so the first block keeps its bytes.
		out.System = []anBlock{
			{Type: "text", Text: system[:req.SystemStable], CacheControl: mark},
			{Type: "text", Text: system[req.SystemStable:]},
		}
		used++
	default:
		out.System = system
	}
	if mark != nil && len(out.Tools) > 0 && isAnthropicHost(p.baseURL) {
		out.Tools[len(out.Tools)-1].CacheControl = mark
		used++
	}
	// Mark the last blocks of the last messages with the markers that are left.
	if mark != nil {
		n := min(anthropicCacheBreakpoints, anthropicMaxMarkers-used)
		for i := max(len(out.Messages)-n, 0); i < len(out.Messages); i++ {
			c := out.Messages[i].Content
			c[len(c)-1].CacheControl = mark
		}
	}
	f := mapEffort(p.effortStyle, effortLevel(p.effortStyle, req))
	if f.OutputEffort != "" {
		out.OutputConfig = &anOutputConfig{Effort: f.OutputEffort}
	}
	if f.ThinkingDisabled {
		out.Thinking = &anThinking{Type: "disabled"}
	}
	if f.ThinkingAdaptive {
		out.Thinking = &anThinking{Type: "adaptive"}
	}
	return out, nil
}

// replayBlocks returns the stored thinking blocks of the assistant message
// m when this endpoint issued them for model. It drops a block that is not
// valid JSON, because that block cannot go into the request.
func (p *anthropic) replayBlocks(m Message, model string) []anBlock {
	r := m.Reasoning
	if r == nil || len(r.Output) == 0 || r.Issuer != p.issuer(model) {
		return nil
	}
	var out []anBlock
	for _, raw := range r.Output {
		if json.Valid(raw) {
			out = append(out, anBlock{raw: raw})
		}
	}
	return out
}

// toolInput returns args as a JSON object. Empty or bad args become {},
// because the format needs an object.
func toolInput(args string) json.RawMessage {
	s := strings.TrimSpace(args)
	if !strings.HasPrefix(s, "{") || !json.Valid([]byte(s)) {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(s)
}

// anThinkAcc collects the parts of one thinking or redacted_thinking block.
type anThinkAcc struct {
	kind, data, signature string
	text                  strings.Builder
}

// block returns the finished block as compacted JSON.
func (a *anThinkAcc) block() (json.RawMessage, error) {
	if a.kind == "redacted_thinking" {
		return marshalCompact(anRedactedBlock{Type: a.kind, Data: a.data})
	}
	return marshalCompact(anThinkingBlock{Type: a.kind, Thinking: a.text.String(), Signature: a.signature})
}

// marshalCompact returns v as compact JSON without HTML escapes, so the
// stored bytes keep the text of the model as it is.
func marshalCompact(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// anToolAcc collects the parts of one tool_use block.
type anToolAcc struct {
	id, name string
	start    json.RawMessage
	args     strings.Builder
}

// parse reads the SSE body, sends the text deltas at once, and sends the
// tool calls and the done event at message_stop. The done event carries the
// thinking blocks of model, in stream order. ttl1h reports whether the body
// had ttl "1h" on its markers.
func (p *anthropic) parse(e *emitter, resp *http.Response, start time.Time, model string, ttl1h bool) error {
	var (
		tools   = map[int]*anToolAcc{}
		thinks  = map[int]*anThinkAcc{}
		stop    string
		usage   Usage
		firstMS int64
		sawObj  bool
	)
	markFirst := func() {
		if firstMS == 0 {
			firstMS = max(time.Since(start).Milliseconds(), 1)
		}
	}
	setUsage := func(u *anUsage) {
		if u == nil {
			return
		}
		// Some compatible servers send the input counts in message_delta.
		if u.InputTokens > 0 {
			usage.InputTokens = u.InputTokens
		}
		if u.CacheCreationInputTokens > 0 {
			usage.CacheWriteTokens = u.CacheCreationInputTokens
		}
		if u.CacheCreation != nil {
			sawObj = true
			usage.CacheWrite1hTokens = u.CacheCreation.Ephemeral1hInputTokens
		}
		if u.CacheReadInputTokens > 0 {
			usage.CacheReadTokens = u.CacheReadInputTokens
		}
		if u.OutputTokens > 0 {
			usage.OutputTokens = u.OutputTokens
		}
	}
	err := ReadSSE(resp.Body, func(event, data string) error {
		if strings.TrimSpace(data) == "" {
			return nil
		}
		var ev anEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return fmt.Errorf("provider %s: bad stream event %q: %w", p.name, event, err)
		}
		if ev.Type == "" {
			ev.Type = event
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				setUsage(ev.Message.Usage)
			}
		case "content_block_start":
			cb := ev.ContentBlock
			if cb == nil {
				return nil
			}
			switch cb.Type {
			case "tool_use":
				markFirst()
				tools[ev.Index] = &anToolAcc{id: cb.ID, name: cb.Name, start: cb.Input}
			case "thinking", "redacted_thinking":
				markFirst()
				a := &anThinkAcc{kind: cb.Type, data: cb.Data, signature: cb.Signature}
				a.text.WriteString(cb.Thinking)
				thinks[ev.Index] = a
			}
		case "content_block_delta":
			if ev.Delta == nil {
				return nil
			}
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					markFirst()
					if !e.send(Event{Type: EventText, Delta: ev.Delta.Text}) {
						return e.ctx.Err()
					}
				}
			case "input_json_delta":
				if t := tools[ev.Index]; t != nil {
					t.args.WriteString(ev.Delta.PartialJSON)
				}
			case "thinking_delta":
				// The thinking text is not an answer, so it never goes
				// into an EventText.
				if a := thinks[ev.Index]; a != nil {
					a.text.WriteString(ev.Delta.Thinking)
				}
			case "signature_delta":
				if a := thinks[ev.Index]; a != nil {
					a.signature += ev.Delta.Signature
				}
			}
		case "message_delta":
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				stop = ev.Delta.StopReason
			}
			setUsage(ev.Usage)
		case "message_stop":
			return errStreamDone
		case "error":
			return fmt.Errorf("provider %s: stream error: %s", p.name, shortBody(redact(errorText(ev.Error), p.apiKey)))
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStreamDone) {
		return err
	}
	if err == nil {
		return errEndOfStream(p.name)
	}

	idx := make([]int, 0, len(tools))
	for k := range tools {
		idx = append(idx, k)
	}
	sort.Ints(idx)
	for _, k := range idx {
		t := tools[k]
		args := t.args.String()
		if strings.TrimSpace(args) == "" {
			args = "{}"
			if s := strings.TrimSpace(string(t.start)); s != "" && s != "{}" && s != "null" {
				args = s
			}
		}
		if !e.send(Event{Type: EventToolCall, ToolCall: &ToolCall{ID: t.id, Name: t.name, Args: args}}) {
			return e.ctx.Err()
		}
	}
	finish := stop
	switch stop {
	case "tool_use":
		finish = "tool_calls"
	case "end_turn", "stop_sequence", "":
		finish = "stop"
	case "max_tokens", "model_context_window_exceeded":
		finish = "length"
	case "refusal":
		finish = "content_filter"
	}
	if len(idx) > 0 && finish == "stop" {
		finish = "tool_calls"
	}
	if !sawObj && ttl1h {
		usage.CacheWrite1hTokens = usage.CacheWriteTokens
	}
	usage.CacheWrite1hTokens = min(usage.CacheWrite1hTokens, usage.CacheWriteTokens)
	usage.FirstTokenMS = firstMS
	usage.TotalMS = time.Since(start).Milliseconds()
	done := Event{Type: EventDone, FinishReason: finish, Usage: &usage}
	if len(thinks) > 0 {
		ti := make([]int, 0, len(thinks))
		for k := range thinks {
			ti = append(ti, k)
		}
		sort.Ints(ti)
		blocks := make([]json.RawMessage, 0, len(ti))
		for _, k := range ti {
			b, err := thinks[k].block()
			if err != nil {
				return fmt.Errorf("provider %s: cannot encode a thinking block: %w", p.name, err)
			}
			blocks = append(blocks, b)
		}
		done.Reasoning = &Reasoning{Issuer: p.issuer(model), Output: blocks}
	}
	if !e.send(done) {
		return e.ctx.Err()
	}
	return nil
}
