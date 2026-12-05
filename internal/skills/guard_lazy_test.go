package skills

import "testing"

// TestThreatPatternsBuiltOnce checks that ThreatPatterns builds the 121 rules once and gives
// the same slice to each caller.
func TestThreatPatternsBuiltOnce(t *testing.T) {
	a, b := ThreatPatterns(), ThreatPatterns()
	if len(a) != 121 || len(b) != 121 {
		t.Fatalf("%d and %d rules, want 121", len(a), len(b))
	}
	if &a[0] != &b[0] {
		t.Fatal("each call built the rules again")
	}
	for _, p := range a {
		if p.Re == nil {
			t.Fatalf("rule %s has no regex", p.ID)
		}
	}
}
