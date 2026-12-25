package ctxmgr

import (
	"testing"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
)

func TestUsableSummary(t *testing.T) {
	nine := "## Active Task\nx\n\n## Goal\nx\n\n## Constraints and Preferences\nx\n\n## Completed Actions\n1. x\n\n" +
		"## Active State\nx\n\n## Open Problems\nx\n\n## Pending User Asks\nNone.\n\n## Relevant Files\nx\n\n## Critical Context\nx"
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"nine headings", nine, true},
		{"three headings in Indonesian", "## Tugas Aktif\nPerbaiki skrip.\n## Tujuan\nRilis baru.\n## Konteks Penting\nPort 8080.", true},
		{"three bold lines, one with a colon", "**Goal**\nx\n**Active State**:\nx\n**Critical Context**\nx", true},
		{"levels 1, 3, and 6", "# Goal\nx\n### State\nx\n###### Context\nx", true},
		{"headings and a snapshot", nine + "\n\n" + TodoSnapshotHeader + "\n- [ ] 1. x (pending)", true},
		{"lines that end with CRLF", "## Goal\r\nx\r\n**State**\r\nx\r\n## Context\r\nx", true},
		{"two headings", "## Goal\nx\n## Active State\nx", false},
		{"only the marker", "##", false},
		{"markers with no text", "##\n## \n##\t", false},
		{"the marker and a snapshot with three headings",
			"##\n\n" + TodoSnapshotHeader + "\n## One\n- [ ] 1. x\n## Two\n- [ ] 2. y\n## Three\n- [ ] 3. z", false},
		{"the text of a tool call", "<｜DSML｜function_calls>\n<｜DSML｜invoke name=\"terminal\">\n" +
			"<｜DSML｜parameter name=\"command\" string=\"true\">ls -la</｜DSML｜parameter>\n</｜DSML｜invoke>\n</｜DSML｜function_calls>", false},
		{"a script with one comment", "#!/bin/sh\n# comment\nset -e\necho done", false},
		{"no white space after the marker", "#nospace\n##nospace\n###nospace", false},
		{"seven markers", "####### A\n####### B\n####### C", false},
		{"lines that are bold in part", "**a** and **b**\n**Goal** x\nx **State**", false},
		{"empty bold lines", "****\n** **\n****:", false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UsableSummary(tc.text); got != tc.want {
				t.Fatalf("UsableSummary(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

// The view of a seeded session uses a seeded compaction, so the benchmarks measure a view with
// a summary only when the summary is usable.
func TestSeededCompactionsAreUsable(t *testing.T) {
	comps, err := LoadCompactions(ctx, dbtest.Open(t, dbtest.Seeded()), dbtest.SeedBigSessionID)
	if err != nil || len(comps) != 2 {
		t.Fatal(len(comps), err)
	}
	for _, c := range comps {
		if !UsableSummary(c.Summary) {
			t.Errorf("the seeded summary %d has fewer than 3 headings: %.60q", c.ID, c.Summary)
		}
	}
}

func TestCheckSummary(t *testing.T) {
	res := func(text, finish string, out int) provider.Result {
		return provider.Result{Text: text, FinishReason: finish, Usage: provider.Usage{OutputTokens: out}}
	}
	for _, tc := range []struct {
		name  string
		res   provider.Result
		limit int
		text  string
		cause error
	}{
		{"good", res("\n"+okSummary+"\n ", "stop", 40), 2600, okSummary, nil},
		{"the finish reason length", res(okSummary, "length", 40), 2600, "", causeOutputLimit},
		{"the tokens at the limit", res(okSummary, "stop", 2600), 2600, "", causeOutputLimit},
		{"the tokens above the limit", res(okSummary, "stop", 2601), 2600, "", causeOutputLimit},
		{"one token below the limit", res(okSummary, "stop", 2599), 2600, okSummary, nil},
		{"no limit", res(okSummary, "stop", 40), 0, okSummary, nil},
		{"the provider filter", res(okSummary, "content_filter", 40), 2600, "", causeBlocked},
		{"empty", res(" \n ", "stop", 1), 2600, "", causeEmpty},
		{"no headings", res("##", "stop", 40), 2600, "", causeNoHeadings},
		// The order of the checks gives the cause.
		{"the limit comes first", res("", "content_filter", 2600), 2600, "", causeOutputLimit},
		{"the filter comes before the empty text", res("", "content_filter", 0), 2600, "", causeBlocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, err := checkSummary(tc.res, tc.limit)
			if text != tc.text || err != tc.cause {
				t.Fatalf("got %q, %v; want %q, %v", text, err, tc.text, tc.cause)
			}
		})
	}
}

func TestSummaryCauseTexts(t *testing.T) {
	for cause, want := range map[summaryCause]string{
		causeOutputLimit: "the summary reached the output limit",
		causeBlocked:     "the provider blocked the summary",
		causeEmpty:       "the model sent an empty summary",
		causeNoHeadings:  "the summary has no headings",
	} {
		if cause.Error() != want {
			t.Errorf("got %q, want %q", cause.Error(), want)
		}
	}
}
