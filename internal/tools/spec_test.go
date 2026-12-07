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
