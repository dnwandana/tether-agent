package tools

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// draftAllowTools are the built-in tools that a draft-only run can call.
var draftAllowTools = []string{"generate_image", "memory", "patch", "read_file", "session_search", "skill_manage",
	"skill_view", "skills_list", "text_to_speech", "todo_list", "transcribe_audio", "view_image", "web_search",
	"write_file"}

// draftDenyTools are the built-in tools that a draft-only run hides and refuses.
var draftDenyTools = []string{"acp_delegate", "browser_click", "browser_cookies", "browser_fill", "browser_navigate",
	"browser_read", "browser_run_js", "browser_take_screenshot", "clarify", "cronjob", "delegate_task", "execute_code",
	"request_secret", "terminal", "web_fetch"}

// TestEachSpecHasDraftRule: a new row of builtinSpecs fails this test until it has a draft-only rule.
func TestEachSpecHasDraftRule(t *testing.T) {
	var allow, deny []string
	for name, sp := range builtinSpecs {
		switch sp.Draft {
		case DraftAllow:
			allow = append(allow, name)
		case DraftDeny:
			deny = append(deny, name)
		default:
			t.Errorf("%s has no draft-only rule; set Draft in its row of builtinSpecs in internal/tools/spec.go", name)
		}
	}
	slices.Sort(allow)
	slices.Sort(deny)
	if !reflect.DeepEqual(allow, draftAllowTools) || !reflect.DeepEqual(deny, draftDenyTools) {
		t.Fatalf("allow %v\ndeny %v", allow, deny)
	}
}

func TestDraftOnlyHidden(t *testing.T) {
	if got := DraftOnlyHidden(); !reflect.DeepEqual(got, draftDenyTools) {
		t.Fatalf("got %v", got)
	}
}

func TestDraftOnlyAllowed(t *testing.T) {
	for _, c := range []struct {
		tool Tool
		want bool
	}{
		{fakeTool{name: "read_file"}, true},
		{fakeTool{name: "view_image"}, true},
		{fakeTool{name: "web_search"}, true},
		{fakeTool{name: "web_fetch"}, false},
		{fakeTool{name: "terminal"}, false},
		// A built-in tool with no row has the zero value.
		{fakeTool{name: "new_tool"}, false},
		// An MCP tool is not a built-in tool. The approval gate decides for it.
		{mcpStub{fakeTool{name: "mcp_gmail_create_draft"}, "write"}, true},
		{mcpStub{fakeTool{name: "mcp_gmail_send_email"}, "send"}, true},
	} {
		if got := DraftOnlyAllowed(c.tool); got != c.want {
			t.Errorf("%s: got %v, want %v", c.tool.Name(), got, c.want)
		}
	}
}

func TestDispatchRefusesInDraftOnly(t *testing.T) {
	const tail = ". Put what you need into a draft or into your final response."
	env := &Env{DraftOnly: true}
	res := dispatch(t, fakeTool{name: "web_fetch", out: "page"}, `{}`, env)
	if !res.IsError || res.Outside || res.Text != "This job is draft-only. It cannot call web_fetch"+tail {
		t.Fatalf("%+v", res)
	}
	// The refused call did not run, so it does not mark the run and has no count.
	if f := Outside(env); f.Sources != nil || f.ToolCounts != nil {
		t.Fatalf("%+v", f)
	}
	res = dispatch(t, fakeTool{name: "new_tool", out: "ok"}, `{}`, &Env{DraftOnly: true})
	if !res.IsError || res.Text != "This job is draft-only. It cannot call new_tool"+tail {
		t.Fatalf("%+v", res)
	}
	// An allowed built-in tool and an MCP tool run.
	for _, tool := range []Tool{fakeTool{name: "read_file", out: "ok"},
		mcpStub{fakeTool{name: "mcp_gmail_create_draft", out: "ok"}, "write"}} {
		if res := dispatch(t, tool, `{}`, &Env{DraftOnly: true}); res.IsError || res.Text != "ok" {
			t.Fatalf("%s: %+v", tool.Name(), res)
		}
	}
	// A run that is not draft-only does not use the rule.
	if res := dispatch(t, fakeTool{name: "web_fetch", out: "page"}, `{}`, &Env{}); res.IsError {
		t.Fatalf("%+v", res)
	}
	// A hidden tool keeps the present text.
	r := NewRegistry()
	r.Register(fakeTool{name: "web_fetch", out: "page"})
	res = r.Dispatch(ctx, "web_fetch", json.RawMessage(`{}`), &Env{DraftOnly: true}, map[string]bool{})
	if !res.IsError || res.Text != `tool "web_fetch" is not available in this session` {
		t.Fatalf("%+v", res)
	}
}
