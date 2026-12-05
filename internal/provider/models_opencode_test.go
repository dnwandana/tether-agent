package provider

import (
	"bytes"
	"encoding/json"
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

// ocListBody has each case of the filter, in server order, with the cost in the
// models.dev v2 shape. The kept models are glm-5.3, claude-haiku-5-5, gpt-6-mini,
// and hy4. beam-contributor has the price 0, so it drops as a free model. hy4 has
// only an id, as an item with no models.dev data. The second hy4 is a copy.
const ocListBody = `{"object":"list","data":[
{"id":"glm-5.3","object":"model","type":"chat","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":1,"cache":{"read":0.2}},"output":{"price":3.2}},"multipliers":[{"input":2,"output":1.5}]}},
{"id":"vector-1","type":"embedding","api":{"embeddings":{}},"cost":{"text":{"input":{"price":0.02},"output":{"price":0}}}},
{"id":"claude-haiku-5-5","type":"chat","api":{"messages":{}},"cost":{"text":{"input":{"price":1,"cache":{"read":0.1,"write":1.25}},"output":{"price":5}},"multipliers":[]}},
{"id":"gemini-4-pro","type":"chat","api":{"generate-content":{}},"cost":{"text":{"input":{"price":2},"output":{"price":12}}}},
{"id":"beam-contributor","type":"chat","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
{"id":"gpt-6-mini","type":"chat","api":{"responses":{},"chat-completions":{}},"cost":{"text":{"input":{"price":0.25,"cache":{"read":0.025}},"output":{"price":2}},"audio":{"input":{"price":10}}}},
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
{"id":"claude-haiku-5-5","type":"chat","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":1},"output":{"price":5}}}},
{"id":"gpt-6","type":"chat","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":1},"output":{"price":8}}}},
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

func TestIsOpenCodeMatchesConfig(t *testing.T) {
	for _, c := range []struct {
		preset, base string
		want         bool
	}{
		{"opencode-zen", "https://opencode.ai/inference", true},
		{"opencode-go", "https://opencode.ai/inference/go", true},
		{"opencode-go", "https://opencode.ai/inference/go/", true},
		{"opencode-go", "https://proxy.example/v1", false},
		{"opencode-zen", "https://opencode.ai/inference/go", false},
		{"openrouter", "https://openrouter.ai/api/v1", false},
		{"", "https://opencode.ai/inference", false},
	} {
		p := ocEntry(c.preset, c.base)
		if got := isOpenCode(p); got != c.want {
			t.Errorf("isOpenCode(%q, %q) = %v, want %v", c.preset, c.base, got, c.want)
		}
		if got := config.OpenCodeOnURL(p); got != c.want {
			t.Errorf("config.OpenCodeOnURL(%q, %q) = %v, want %v", c.preset, c.base, got, c.want)
		}
	}
}

func TestOpenCodeCostDecode(t *testing.T) {
	for _, c := range []struct {
		name, cost string // the JSON value of "cost"; "" means no cost field
		in, out    float64
		known, set bool
	}{
		{"nested", `{"text":{"input":{"price":0.15,"cache":{"read":0.003}},"output":{"price":0.6}},"multipliers":[{"input":2}]}`, 0.15, 0.6, true, true},
		{"only input", `{"text":{"input":{"price":1}}}`, 1, 0, true, true},
		{"string input, number output", `{"text":{"input":{"price":"1"},"output":{"price":2}}}`, 0, 2, true, true},
		{"input not an object", `{"text":{"input":"x","output":{"price":2}}}`, 0, 2, true, true},
		{"input out of range", `{"text":{"input":{"price":1e999},"output":{"price":2}}}`, 0, 2, true, true},
		{"string prices", `{"text":{"input":{"price":"1"},"output":{"price":"2"}}}`, 0, 0, false, true},
		{"object prices", `{"text":{"input":{"price":{"usd":1}},"output":{"price":{"usd":2}}}}`, 0, 0, false, true},
		{"null prices", `{"text":{"input":{"price":null},"output":{"price":null}}}`, 0, 0, false, true},
		{"text not an object", `{"text":"x"}`, 0, 0, false, true},
		{"flat", `{"input":1,"output":3}`, 0, 0, false, true},
		{"string", `"x"`, 0, 0, false, true},
		{"array", `[]`, 0, 0, false, true},
		{"empty object", `{}`, 0, 0, false, true},
		{"null", `null`, 0, 0, false, false},
		{"absent", ``, 0, 0, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := `{"data":[{"id":"m"}]}`
			if c.cost != "" {
				body = `{"data":[{"id":"m","cost":` + c.cost + `}]}`
			}
			var list struct {
				Data []openCodeItem `json:"data"`
			}
			if err := json.Unmarshal([]byte(body), &list); err != nil {
				t.Fatalf("the list body failed to decode: %v", err)
			}
			want := openCodeCost{Input: c.in, Output: c.out, Known: c.known, Set: c.set}
			if got := list.Data[0].Cost; got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestListOpenCodeCostUnread(t *testing.T) {
	buf := ocLog(t)
	// Each item has a string price or an object price at both price places, so no
	// price is read and the ID rules decide.
	f := ocServer(t, `{"data":[
{"id":"glm-5.3","type":"chat","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":"1"},"output":{"price":"3.2"}}}},
{"id":"kimi-k3","type":"chat","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":{"usd":1}},"output":{"price":{"usd":4}}}}},
{"id":"kimi-k3-free","type":"chat","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":"0"},"output":{"price":"0"}}}},
{"id":"big-pickle","type":"chat","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":{"usd":0}},"output":{"price":{"usd":0}}}}},
{"id":"img-1","type":"image","cost":{"image":{"price":1}}}]}`)
	list, err := ListModels(ctx, "primary", ocEntry("opencode-go", "https://opencode.ai/inference/go"), orClient(f.srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, strings.Join(list.All(), ","), "glm-5.3,kimi-k3")
	out := buf.String()
	eq(t, strings.Count(out, "cannot read"), 1)
	if !strings.Contains(out, "level=WARN") ||
		!strings.Contains(out, "provider primary: OpenCode sent a cost that Tether Agent cannot read, for example for glm-5.3. The list uses the ID rules.") ||
		!strings.Contains(out, "models=glm-5.3,kimi-k3,kimi-k3-free,big-pickle\n") {
		t.Fatal(out)
	}
}

func TestListOpenCodeCostNullOrAbsent(t *testing.T) {
	buf := ocLog(t)
	f := ocServer(t, `{"data":[{"id":"glm-5.3","cost":null},{"id":"hy4"}]}`)
	list, err := ListModels(ctx, "primary", ocEntry("opencode-zen", "https://opencode.ai/inference"), orClient(f.srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, strings.Join(list.All(), ","), "glm-5.3,hy4")
	if out := buf.String(); strings.Contains(out, "cannot read") {
		t.Fatal(out)
	}
}

func TestListOpenCodeContributor(t *testing.T) {
	goEntry := ocEntry("opencode-go", "https://opencode.ai/inference/go")
	t.Run("no price", func(t *testing.T) {
		f := ocServer(t, `{"data":[{"id":"beam-contributor"},{"id":"muse-spark-1.3-contributor"},{"id":"glm-5.3"}]}`)
		list, err := ListModels(ctx, "primary", goEntry, orClient(f.srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		eq(t, strings.Join(list.All(), ","), "glm-5.3")
	})
	t.Run("with a price", func(t *testing.T) {
		f := ocServer(t, `{"data":[
{"id":"beam-contributor","type":"chat","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
{"id":"muse-spark-1.3-contributor","type":"chat","api":{"responses":{}},"cost":{"text":{"input":{"price":1.5},"output":{"price":6}}}}]}`)
		list, err := ListModels(ctx, "primary", goEntry, orClient(f.srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		eq(t, strings.Join(list.All(), ","), "muse-spark-1.3-contributor")
	})
}
