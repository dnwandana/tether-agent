package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// schemaTool is a fake tool with a set description and schema. It returns its name and its
// arguments as compact JSON with sorted keys.
type schemaTool struct{ name, desc, params string }

func (s schemaTool) Name() string       { return s.name }
func (s schemaTool) Toolset() string    { return "mcp_fake" }
func (s schemaTool) ParallelSafe() bool { return true }
func (s schemaTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: s.name, Description: s.desc, Parameters: json.RawMessage(s.params)}
}
func (s schemaTool) Run(_ context.Context, raw json.RawMessage, _ *Env) (string, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", toolErr("bad args")
	}
	b, _ := json.Marshal(m)
	return s.name + " " + string(b), nil
}

func TestPyFuncName(t *testing.T) {
	for in, want := range map[string]string{
		"web_fetch":              "web_fetch",
		"mcp_dex-screener_pairs": "mcp_dex_screener_pairs",
		"mcp_a.b c":              "mcp_a_b_c",
		"mcp_é":                  "mcp__",
		"class":                  "class_",
		"None":                   "None_",
	} {
		if got := pyFuncName(in); got != want {
			t.Errorf("pyFuncName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPyLitEscapes(t *testing.T) {
	got := pyLit("a\"b\\c\n\r\t\x1b\x7f\u0085é")
	want := `"a\"b\\c\n\r\t\x1b\x7f\x85é"`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if pyDoc("Fetch pages.\nSecond line.") != `"Fetch pages."` {
		t.Fatal(pyDoc("Fetch pages.\nSecond line."))
	}
	if got := pyDoc(strings.Repeat("x", 250)); got != `"`+strings.Repeat("x", 200)+`..."` {
		t.Fatal(got)
	}
}

func TestPySignatureReservedNames(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"},"dict":{},"locals":{},"_args":{},"_call":{},"ok":{}},"required":["q","dict"]}`)
	if got := pySignature(schema); got != "q, ok=None, **kwargs" {
		t.Fatal(got)
	}
	if got := pySignature(json.RawMessage(`{"type":"object"}`)); got != "**kwargs" {
		t.Fatal(got)
	}
}

// TestScriptStubHostileMCPTool checks a stub for a name with "-", a description that tries
// to end its string, and properties that shadow the names of the stub body.
func TestScriptStubHostileMCPTool(t *testing.T) {
	pythonOrSkip(t)
	hostile := schemaTool{
		name:   "mcp_dex-screener_pairs",
		desc:   "Get \"pairs\" \"\"\" of C:\\dir\\ \"\nSecond line",
		params: `{"type":"object","properties":{"q":{"type":"string"},"dict":{},"locals":{},"_args":{},"_call":{}},"required":["q"]}`,
	}
	tool := scriptTool(t, regWith(hostile))
	tool.Callable = CallableAll
	src := "import tether_tools as tt\n" +
		"print(tt.mcp_dex_screener_pairs.__doc__)\n" +
		"print(tt.mcp_dex_screener_pairs('v', **{'dict': 1, 'locals': 2, '_args': 3, '_call': 4}))"
	out := runToolEnv(t, tool, code(src), visEnv("mcp_dex-screener_pairs"))
	want := `Get "pairs" """ of C:\dir\ "` + "\n" +
		`mcp_dex-screener_pairs {"_args":3,"_call":4,"dict":1,"locals":2,"q":"v"}` + "\n"
	if out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// TestScriptStubNameCollision checks that two tool names with one Python name get no stub,
// that the module docstring lists them, and that _call still reaches them.
func TestScriptStubNameCollision(t *testing.T) {
	pythonOrSkip(t)
	obj := `{"type":"object","properties":{"q":{"type":"string"}}}`
	reg := regWith(schemaTool{"mcp_a-b_x", "One.", obj}, schemaTool{"mcp_a_b_x", "Two.", obj}, schemaTool{"mcp_ok", "Three.", obj})
	tool := scriptTool(t, reg)
	tool.Callable = CallableAll
	src := "import tether_tools as tt\n" +
		"print(hasattr(tt, 'mcp_a_b_x'), hasattr(tt, 'mcp_ok'))\n" +
		"print('mcp_a-b_x' in tt.__doc__, 'mcp_a_b_x' in tt.__doc__)\n" +
		"print(tt._call('mcp_a-b_x', {'q': 'z'}))"
	out := runToolEnv(t, tool, code(src), visEnv("mcp_a-b_x", "mcp_a_b_x", "mcp_ok"))
	if out != "False True\nTrue True\nmcp_a-b_x {\"q\":\"z\"}\n" {
		t.Fatalf("%q", out)
	}
}

// TestScriptStubCoreHasNoMCP checks that the core tier writes no MCP stub.
func TestScriptStubCoreHasNoMCP(t *testing.T) {
	pythonOrSkip(t)
	reg := regWith(schemaTool{"mcp_ok", "Three.", `{"type":"object"}`}, fakeFetch(nil))
	src := "import tether_tools as tt\nprint(hasattr(tt, 'mcp_ok'), hasattr(tt, 'web_fetch'))"
	out := runToolEnv(t, scriptTool(t, reg), code(src), visEnv("mcp_ok", "web_fetch"))
	if out != "False True\n" {
		t.Fatalf("%q", out)
	}
}
