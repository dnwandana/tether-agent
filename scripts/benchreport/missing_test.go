package main

import (
	"math"
	"strings"
	"testing"
)

// TestMissingSide checks that a benchmark that ran on one side only gives a row with no
// result, and does not stop the report.
func TestMissingSide(t *testing.T) {
	csv := `,before,,after,,,
,sec/op,CI,sec/op,CI,vs base,P
CheckpointTake-8,0.25,,,,,
`
	rows, err := parseCSV(strings.NewReader(csv), 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Before != 0.25 || !math.IsNaN(rows[0].After) {
		t.Fatalf("%+v", rows)
	}
	if got := formatValue("sec/op", rows[0].After); got != "—" {
		t.Fatalf("formatValue(NaN) = %q, want —", got)
	}
}
