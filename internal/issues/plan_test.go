package issues

import (
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// TestStoppedQueryUsesIndex checks that the read of the stopped turns uses the partial index
// of the assistant rows.
func TestStoppedQueryUsesIndex(t *testing.T) {
	if !strings.Contains(stoppedQuery, "m.role = 'assistant'") {
		t.Fatal("stoppedQuery needs the exact term m.role = 'assistant', or SQLite does not use the partial index")
	}
	d := dbtest.Open(t)
	dbtest.AssertNoScan(t, d, stoppedQuery, []any{sessions.FinishRoundLimit, int64(0)})
}

// TestCostsQueryUsesIndex checks that the child cost of each turn searches sessions_parent.
// The turns CTE reads all user rows once, so its alias t may scan.
func TestCostsQueryUsesIndex(t *testing.T) {
	d := dbtest.Open(t)
	dbtest.AssertNoScan(t, d, costsQuery, []any{int64(0)}, "t")
}
