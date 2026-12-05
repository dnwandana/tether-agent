package provider

import (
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

// isOpenCode reports whether p is the opencode-zen or opencode-go preset on the
// preset URL. An entry that moves the preset to another host uses the generic
// list, so the key never goes to another host through the OpenCode list.
func isOpenCode(p config.Provider) bool {
	if p.Preset != "opencode-zen" && p.Preset != "opencode-go" {
		return false
	}
	pre, ok := config.PresetByID(p.Preset)
	return ok && strings.TrimRight(p.BaseURL, "/") == strings.TrimRight(pre.BaseURL, "/")
}

// openCodeItem is one item of an OpenCode model list.
type openCodeItem struct {
	ID   string                     `json:"id"`
	Type string                     `json:"type"`
	API  map[string]json.RawMessage `json:"api"`
	Cost *struct {
		Input  float64 `json:"input"`
		Output float64 `json:"output"`
	} `json:"cost"`
}

// openCodeAPIs maps a key of the api field to the wire format that serves it.
var openCodeAPIs = map[string]string{"chat-completions": "openai", "responses": "responses", "messages": "anthropic"}

// keep reports whether Tether Agent can call the item. An item that has only an
// id stays, unless its ID shows that the model is free or is a Gemini model.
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
	if it.Cost != nil {
		if it.Cost.Input <= 0 && it.Cost.Output <= 0 {
			return false
		}
	} else if strings.HasSuffix(it.ID, "-free") || it.ID == "big-pickle" {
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
// api field of the item, and logs one warning for the call.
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
	var ids, dropped []string
	var first *openCodeItem
	var firstFormat string
	seen := map[string]bool{}
	for i := range body.Data {
		it := &body.Data[i]
		if it.ID == "" || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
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
	if len(ids) == 0 {
		return ModelList{}, fmt.Errorf("provider %s: %w", name, ErrNoChatModels)
	}
	return ModelList{Groups: []ModelGroup{{Models: ids}}, At: time.Now()}, nil
}
