package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// isOpenCode reports whether p is the opencode-zen or opencode-go preset on the preset URL
// (config.OpenCodeOnURL). An entry that moves the preset to another host uses the generic
// list, so the key never goes to another host through the OpenCode list.
func isOpenCode(p config.Provider) bool {
	return config.OpenCodeOnURL(p)
}

// openCodeItem is one item of an OpenCode model list.
type openCodeItem struct {
	ID   string                     `json:"id"`
	Type string                     `json:"type"`
	API  map[string]json.RawMessage `json:"api"`
	Cost openCodeCost               `json:"cost"`
}

// openCodeCost is the cost field of an OpenCode list item, in the models.dev v2 shape
// {"text":{"input":{"price":N},"output":{"price":N}}}. Known tells that the decoder read a
// price. Set tells that the item has a cost field that is not null.
type openCodeCost struct {
	Input, Output float64
	Known, Set    bool
}

// UnmarshalJSON reads the price of each side. It always returns nil, so a cost in a shape
// that it cannot read never fails the list body.
func (c *openCodeCost) UnmarshalJSON(b []byte) error {
	*c = openCodeCost{}
	if string(bytes.TrimSpace(b)) == "null" {
		return nil
	}
	c.Set = true
	var cost struct {
		Text map[string]json.RawMessage `json:"text"`
	}
	if json.Unmarshal(b, &cost) != nil {
		return nil
	}
	read := func(side string, dst *float64) {
		var s struct {
			Price json.RawMessage `json:"price"`
		}
		if json.Unmarshal(cost.Text[side], &s) != nil || len(s.Price) == 0 || string(s.Price) == "null" {
			return
		}
		var v float64
		if json.Unmarshal(s.Price, &v) != nil {
			return
		}
		*dst = v
		c.Known = true
	}
	read("input", &c.Input)
	read("output", &c.Output)
	return nil
}

// openCodeAPIs maps a key of the api field to the wire format that serves it.
var openCodeAPIs = map[string]string{"chat-completions": "openai", "responses": "responses", "messages": "anthropic"}

// keep reports whether Tether Agent can call the item. An item that has only an
// id stays, unless its ID shows that the model is free or is a Gemini model. The ID
// rules apply when no price was read. They also drop a Contributor model, because it
// trains on the requests.
func (it openCodeItem) keep() bool {
	if it.Type != "" && it.Type != "chat" {
		return false
	}
	if it.API != nil {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(it.API)), func(k string) bool {
			_, ok := openCodeAPIs[k]
			return ok
		}) {
			return false
		}
	} else if strings.HasPrefix(it.ID, "gemini-") {
		return false
	}
	if it.Cost.Known {
		if it.Cost.Input <= 0 && it.Cost.Output <= 0 {
			return false // a free model
		}
	} else if strings.HasSuffix(it.ID, "-free") || it.ID == "big-pickle" || strings.Contains(it.ID, "contributor") {
		return false
	}
	return isChatModel(it.ID)
}

// servedBy reports whether a key of the api field of the item maps to format.
func (it openCodeItem) servedBy(format string) bool {
	for k := range it.API {
		if openCodeAPIs[k] == format {
			return true
		}
	}
	return false
}

// listOpenCode gets the model list of an OpenCode entry from {base_url}/v1/models.
// The list keeps only the models that Tether Agent can call. The free models give
// HTTP 403 outside OpenCode, and Tether Agent has no adapter for the Google format,
// so the list drops them. It also drops a model whose route format is not in the
// api field of the item, and logs one warning for the call. When the cost of a chat
// item has a shape that it cannot read, the ID rules decide, and it logs one warning
// for the call.
func listOpenCode(ctx context.Context, name string, p config.Provider, hc *http.Client, timeout time.Duration) (ModelList, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	e := newEndpoint(name, p, hc)
	h := listHeader(e)
	h.Set("x-opencode-session", newSessionID())
	var body struct {
		Data []openCodeItem `json:"data"`
	}
	if err := getJSON(ctx, e.hc, name, joinURL(e.baseURL, "/v1/models"), h, e.apiKey, &body); err != nil {
		return ModelList{}, err
	}
	var ids, dropped, unread []string
	var first *openCodeItem
	var firstFormat string
	seen := map[string]bool{}
	for i := range body.Data {
		it := &body.Data[i]
		if it.ID == "" || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		// Only a chat item can have a text price. An image or audio item has a cost in
		// another shape, and keep drops the item by its type.
		if it.Cost.Set && !it.Cost.Known && (it.Type == "" || it.Type == "chat") {
			unread = append(unread, it.ID)
		}
		if !it.keep() {
			continue
		}
		if it.API != nil {
			if r, _, ok := config.RouteOf(p, it.ID); ok && !it.servedBy(r.Format) {
				if first == nil {
					first, firstFormat = it, r.Format
				}
				dropped = append(dropped, it.ID)
				continue
			}
		}
		ids = append(ids, it.ID)
	}
	if first != nil {
		slog.Default().Warn(fmt.Sprintf("provider %s: the route table sends %s to %s, but OpenCode lists %s",
			name, first.ID, firstFormat, strings.Join(slices.Sorted(maps.Keys(first.API)), ", ")),
			"models", strings.Join(dropped, ","))
	}
	if len(unread) > 0 {
		slog.Default().Warn(fmt.Sprintf("provider %s: OpenCode sent a cost that Tether Agent cannot read, for example for %s. The list uses the ID rules.",
			name, unread[0]), "models", strings.Join(unread, ","))
	}
	if len(ids) == 0 {
		return ModelList{}, fmt.Errorf("provider %s: %w", name, ErrNoChatModels)
	}
	return ModelList{Groups: []ModelGroup{{Models: ids}}, At: time.Now()}, nil
}
