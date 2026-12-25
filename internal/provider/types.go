// Package provider holds the model provider interface, the wire adapters
// for the OpenAI, Anthropic, and Responses formats, and the fallback chain.
package provider

import (
	"context"
	"encoding/json"
)

// Role is the author of a message.
type Role string

// The message roles.
const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Image is an image that goes inline to a vision model. Data holds the
// bytes. Path is the source file, for display only.
type Image struct {
	Path string
	MIME string
	Data []byte
}

// ToolCall is one tool call from the model. Args is raw JSON.
type ToolCall struct {
	ID   string
	Name string
	Args string
}

// Message is one message of the history in the format-neutral shape.
// A RoleTool message carries ToolCallID and ToolName. A RoleAssistant
// message can carry ToolCalls.
type Message struct {
	Role       Role
	Content    string
	Images     []Image
	ToolCallID string
	ToolName   string
	ToolCalls  []ToolCall
	// Reasoning is the reasoning of the model for an assistant message, in
	// the shape of the adapter that produced it. It goes back only to the
	// issuer that produced it.
	Reasoning *Reasoning
}

// Reasoning is the reasoning of the model for one assistant message. The
// adapter compacts each raw item when it arrives, so the bytes in memory
// and the bytes after a reload are the same.
type Reasoning struct {
	// Issuer is "<format> <base_url> <model>" of the call that produced it.
	Issuer string `json:"issuer"`
	// Text is the reasoning_content of the Chat Completions format.
	Text string `json:"text,omitempty"`
	// Output holds all the output items of the Responses format, or the
	// thinking blocks of the Anthropic format, in order.
	Output []json.RawMessage `json:"output,omitempty"`
}

// ToolSchema describes one tool to the model. Parameters is a JSON schema.
type ToolSchema struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// Usage holds the token counts and the timings of one model call.
// InputTokens is the uncached input only. The prompt tokens of a call are
// InputTokens + CacheReadTokens + CacheWriteTokens.
type Usage struct {
	InputTokens     int
	OutputTokens    int
	CacheReadTokens int
	// CacheWriteTokens is the count of prompt tokens that the provider wrote to its cache
	// in this call. InputTokens does not include them.
	CacheWriteTokens int
	// CacheWrite1hTokens is the part of CacheWriteTokens that went to the cache with a
	// 1-hour TTL. It is never more than CacheWriteTokens.
	CacheWrite1hTokens int
	FirstTokenMS       int64
	TotalMS            int64
}

// PromptTokens returns all prompt tokens of the call: the uncached input, the cache reads,
// and the cache writes.
func (u Usage) PromptTokens() int {
	return u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// EventType is the kind of a stream event.
type EventType int

// The stream event kinds.
const (
	EventText EventType = iota
	EventToolCall
	EventDone
	EventError
)

// Event is one item of the internal event stream. EventText sets Delta.
// EventToolCall sets ToolCall. EventDone sets FinishReason and Usage, and
// it can set Reasoning. EventError sets Err. An event of each type can
// carry the stamp: Provider is the config entry name and Model is the model
// of the request that served the stream.
type Event struct {
	Type         EventType
	Delta        string
	ToolCall     *ToolCall
	FinishReason string
	Usage        *Usage
	Err          error
	Reasoning    *Reasoning
	Provider     string
	Model        string
}

// TTL1h is the Request.CacheTTL value of the 1-hour prompt cache.
const TTL1h = "1h"

// Request is one model call. An empty Model uses the model of the
// provider. A zero MaxTokens uses the default of the adapter.
type Request struct {
	System    string
	Messages  []Message
	Tools     []ToolSchema
	Model     string
	MaxTokens int
	// CacheKey is the session id. The Responses adapter sends it as the
	// prompt cache key. An endpoint with the quirk opencode_session sends it
	// in the x-opencode-session header.
	CacheKey string
	// Effort is the reasoning effort level. The empty value sends no
	// effort field.
	Effort string
	// MaxEffort is the highest effort level of the call, in the order of
	// config.EffortLevels. The chain lowers a level above it. The adapter uses it for an
	// empty level, but not for the styles minimax and qwen. The empty value means no cap.
	MaxEffort string
	// StartAt is the name of the chain entry that the call starts at. The
	// empty value starts at the first entry.
	StartAt string
	// NeedVision is true when the call has no use without its images, for
	// example view_image. A chain then skips each entry with no vision.
	NeedVision bool
	// SystemStable is the length of the stable start of System, the part before the
	// CONTEXT section. 0 means no split. An adapter uses it only when validSplit is true.
	SystemStable int
	// CacheTTL is the cache time of the cache markers: "" (5 minutes, the provider
	// default) or TTL1h.
	CacheTTL string
	// Session is the session id for the x-opencode-session header of a call with no
	// CacheKey. No other adapter reads it.
	Session string
	// Force makes a chain also try the entries in a skip, after the entries that do not wait.
	// A turn sets it only on its first model call. No adapter reads it.
	Force bool
}

// Result is the assembled result of one stream. Reasoning comes from the
// EventDone event. Provider and Model name the provider that served the
// stream. They are empty when no event carries a stamp.
type Result struct {
	Text         string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        Usage
	Reasoning    *Reasoning
	Provider     string
	Model        string
}

// RecordUsage records the usage of one model call outside a turn. A nil RecordUsage records
// nothing, so each caller checks for nil.
type RecordUsage func(ctx context.Context, sessionID, task string, prov Provider, out Result)
