package cron

import (
	"testing"

	"github.com/dnwandana/tether-agent/internal/dbtest"
)

// TestCostByJobQueryUsesIndex checks that the cost of the cron jobs reads the assistant rows
// through messages_assistant_at and does not scan messages or sessions.
func TestCostByJobQueryUsesIndex(t *testing.T) {
	d := dbtest.Open(t)
	dbtest.AssertNoScan(t, d, costByJobQuery, []any{int64(0)})
}
