package provider

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
)

// ocFake is a fake OpenCode model list. It answers each request with one body and
// records the path and the headers of each request.
type ocFake struct {
	srv     *httptest.Server
	mu      sync.Mutex
	paths   []string
	headers []http.Header
}

func ocServer(t *testing.T, body string) *ocFake {
	t.Helper()
	f := &ocFake{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.headers = append(f.headers, r.Header.Clone())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// ocEntry is an entry of the preset id on baseURL, with no model.
func ocEntry(id, baseURL string) config.Provider {
	return config.Provider{Preset: id, Format: "openai", BaseURL: baseURL, APIKey: "oc-key"}
}

// ocLog sends the default logger to a buffer until the test ends.
func ocLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// ocListBody has each case of the filter, in server order. The kept models are
// glm-5.3, claude-haiku-5-5, gpt-6-mini, and hy4. hy4 has only an id, as an item
// with no models.dev data. The second hy4 is a copy.
const ocListBody = `{"object":"list","data":[
{"id":"glm-5.3","object":"model","type":"chat","api":{"chat-completions":{}},"cost":{"input":1,"output":3.2}},
{"id":"vector-1","type":"embedding","api":{"embeddings":{}},"cost":{"input":0.02,"output":0}},
{"id":"claude-haiku-5-5","type":"chat","api":{"messages":{}},"cost":{"input":1,"output":5}},
{"id":"gemini-4-pro","type":"chat","api":{"generate-content":{}},"cost":{"input":2,"output":12}},
{"id":"beam-contributor","type":"chat","api":{"chat-completions":{}},"cost":{"input":0,"output":0}},
{"id":"gpt-6-mini","type":"chat","api":{"responses":{},"chat-completions":{}},"cost":{"input":0.25,"output":2}},
{"id":"hy4"},
{"id":"mistral-small-free"},
{"id":"big-pickle"},
{"id":"gemini-4-flash"},
{"id":"tts-voice-1"},
{"id":"hy4"}
]}`

func TestListOpenCode(t *testing.T) {
	for _, c := range []struct{ name, id, base, path string }{
		{"zen", "opencode-zen", "https://opencode.ai/inference", "/inference/v1/models"},
		{"go", "opencode-go", "https://opencode.ai/inference/go", "/inference/go/v1/models"},
		{"go trailing slash", "opencode-go", "https://opencode.ai/inference/go/", "/inference/go/v1/models"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := ocServer(t, ocListBody)
			list, err := ListModels(ctx, "primary", ocEntry(c.id, c.base), orClient(f.srv.URL))
			if err != nil {
				t.Fatal(err)
			}
			if len(list.Groups) != 1 || list.Groups[0].Title != "" || list.ToolsOnly || list.Search || list.At.IsZero() {
				t.Fatalf("%+v", list)
			}
			eq(t, strings.Join(list.All(), ","), "glm-5.3,claude-haiku-5-5,gpt-6-mini,hy4")
			if len(f.paths) != 1 {
				t.Fatalf("%q", f.paths)
			}
			eq(t, f.paths[0], c.path)
			h := f.headers[0]
			eq(t, h.Get("Authorization"), "Bearer oc-key")
			eq(t, h.Get("Accept"), "application/json")
			if s := h.Get("x-opencode-session"); !strings.HasPrefix(s, "tether-") || len(s) != len("tether-")+16 {
				t.Fatalf("x-opencode-session %q", s)
			}
		})
	}
}

func TestListOpenCodeRouteMismatch(t *testing.T) {
	buf := ocLog(t)
	// The Go route table sends claude- to anthropic and gpt- to responses.
	f := ocServer(t, `{"data":[
{"id":"claude-haiku-5-5","type":"chat","api":{"chat-completions":{}},"cost":{"input":1,"output":5}},
{"id":"gpt-6","type":"chat","api":{"chat-completions":{}},"cost":{"input":1,"output":8}},
{"id":"glm-5.3"}]}`)
	list, err := ListModels(ctx, "primary", ocEntry("opencode-go", "https://opencode.ai/inference/go"), orClient(f.srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, strings.Join(list.All(), ","), "glm-5.3")
	out := buf.String()
	eq(t, strings.Count(out, "the route table sends"), 1)
	if !strings.Contains(out, "level=WARN") ||
		!strings.Contains(out, "provider primary: the route table sends claude-haiku-5-5 to anthropic, but OpenCode lists chat-completions") ||
		!strings.Contains(out, "claude-haiku-5-5,gpt-6") {
		t.Fatal(out)
	}
}

func TestListOpenCodeNoChatModels(t *testing.T) {
	f := ocServer(t, `{"data":[{"id":"big-pickle"},{"id":"kimi-k3-free"},{"id":"gemini-4-flash"}]}`)
	_, err := ListModels(ctx, "primary", ocEntry("opencode-zen", "https://opencode.ai/inference"), orClient(f.srv.URL))
	if !errors.Is(err, ErrNoChatModels) {
		t.Fatalf("got %v, want ErrNoChatModels", err)
	}
}

func TestListOpenCodeOnlyOnPresetURL(t *testing.T) {
	// An entry that moves the preset to another host uses the generic list.
	f := ocServer(t, ocListBody)
	list, err := ListModels(ctx, "primary", ocEntry("opencode-go", "https://proxy.example/v1"), orClient(f.srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, f.paths[0], "/v1/models")
	if !strings.Contains(strings.Join(list.All(), ","), "big-pickle") {
		t.Fatalf("%+v", list)
	}
}
