package dbtest

import (
	"strings"
	"testing"
)

// TestAssertNoScanSharedAlias checks that an alias that names sessions in one clause and
// another table in another clause gives a clear failure, not a wrong table name.
func TestAssertNoScanSharedAlias(t *testing.T) {
	q := `SELECT (SELECT COUNT(*) FROM compactions c), (SELECT COUNT(*) FROM sessions c WHERE c.kind = 'chat')`
	r := &recTB{TB: t}
	AssertNoScan(r, Open(t), q, nil)
	if r.fatal {
		t.Fatalf("unexpected fatal: %v", r.errs)
	}
	if len(r.errs) == 0 || !strings.Contains(strings.Join(r.errs, "\n"), "names both") {
		t.Fatalf("want a failure that names both tables, got %v", r.errs)
	}
}
