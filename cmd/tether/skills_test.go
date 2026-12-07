package main

import (
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/skills"
)

// The curator text reads the days of the report.
func TestCuratorTextReadsReport(t *testing.T) {
	got := curatorText(skills.CuratorReport{StaleAfterDays: 21, ArchiveAfterDays: 45, Archived: []skills.Flag{{Name: "old"}}})
	for _, want := range []string{"Archived (no read in 45 days):", "• old", "Stale (no read in 21 days): 0 skills."} {
		if !strings.Contains(got, want) {
			t.Fatalf("no %q in %q", want, got)
		}
	}
}
