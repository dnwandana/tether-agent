package app

import (
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/dbtest"
)

// The 24-hour spend of the dashboard status reads messages through messages_assistant_at.
func TestDashboardSpendPlan(t *testing.T) {
	dbtest.AssertNoScan(t, dbtest.Open(t), dashboardSpendQuery, []any{int64(0)})
	if !strings.Contains(dashboardSpendQuery, "role='assistant'") {
		t.Fatalf("the query must keep the term of the partial index:\n%s", dashboardSpendQuery)
	}
}
