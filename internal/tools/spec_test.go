package tools

import (
	"slices"
	"strings"
	"testing"
)

// TestOutsideRows: the rows with Outside are web_search, web_fetch, and the 7 browser tools.
func TestOutsideRows(t *testing.T) {
	var got []string
	for name, sp := range builtinSpecs {
		if sp.Outside {
			got = append(got, name)
		}
	}
	slices.Sort(got)
	if len(got) != 9 {
		t.Fatal(got)
	}
	for _, name := range got {
		if name != "web_search" && name != "web_fetch" && !strings.HasPrefix(name, "browser_") {
			t.Errorf("unexpected outside row %s", name)
		}
	}
	if !slices.Contains(got, "web_search") || !slices.Contains(got, "web_fetch") {
		t.Error(got)
	}
}

func TestCallableOrderMatchesSpecs(t *testing.T) {
	wantCore := []string{"web_search", "web_fetch", "read_file", "write_file", "patch", "terminal", "session_search", "skills_list", "skill_view"}
	if !slices.Equal(coreCallableOrder, wantCore) || !slices.Equal(allCallableOrder, []string{"view_image"}) {
		t.Fatal(coreCallableOrder, allCallableOrder)
	}
	seen := map[string]CallableTier{}
	for _, n := range coreCallableOrder {
		seen[n] = CallableTierCore
	}
	for _, n := range allCallableOrder {
		seen[n] = CallableTierAll
	}
	for name, s := range builtinSpecs {
		if s.Callable != seen[name] {
			t.Errorf("%s: tier %d, order slice gives %d", name, s.Callable, seen[name])
		}
	}
	if len(seen) != len(coreCallableOrder)+len(allCallableOrder) {
		t.Fatal("a name is in both order slices")
	}
}

// TestTimerRows: only terminal, clarify, and request_secret have a time rule other than TimerShow.
func TestTimerRows(t *testing.T) {
	want := map[string]TimerRule{"terminal": TimerOwn, "clarify": TimerNone, "request_secret": TimerNone}
	for name, sp := range builtinSpecs {
		if sp.Timer != want[name] {
			t.Errorf("%s: Timer %d, want %d", name, sp.Timer, want[name])
		}
	}
	if TimerShow != 0 {
		t.Fatal("TimerShow must be the zero value, so a new row and an MCP tool show the time")
	}
}

func TestTimerOf(t *testing.T) {
	for name, want := range map[string]TimerRule{
		"terminal":          TimerOwn,
		"clarify":           TimerNone,
		"request_secret":    TimerNone,
		"execute_code":      TimerShow,
		"acp_delegate":      TimerShow,
		"delegate_task":     TimerShow,
		"web_search":        TimerShow,
		"mcp_github_search": TimerShow,
		"":                  TimerShow,
	} {
		if got := TimerOf(name); got != want {
			t.Errorf("TimerOf(%q) = %d, want %d", name, got, want)
		}
	}
}
