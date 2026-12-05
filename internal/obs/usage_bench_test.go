package obs

import (
	"context"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
)

// usageBenchDB opens the seeded DB and returns it with the seed end time.
func usageBenchDB(tb testing.TB) (*db.DB, time.Time) {
	tb.Helper()
	d := dbtest.Open(tb, dbtest.Seeded())
	var max *int64
	if err := d.QueryRowContext(context.Background(), `SELECT max(timestamp) FROM messages`).Scan(&max); err != nil {
		tb.Fatalf("read the seed end: %v", err)
	}
	if max == nil {
		tb.Fatal("the seed has no messages")
	}
	return d, time.UnixMilli(*max).Add(time.Minute)
}

func TestUsageBenchFixture(t *testing.T) {
	d, end := usageBenchDB(t)
	rows, _, err := UsageReport(context.Background(), d, end.Add(-7*24*time.Hour), "")
	if err != nil || len(rows) == 0 {
		t.Fatalf("the 7-day report of the seed is empty: %d rows, %v", len(rows), err)
	}
}

// BenchmarkUsageReport7d reads the usage report of 7 days on the seeded DB.
func BenchmarkUsageReport7d(b *testing.B) {
	d, end := usageBenchDB(b)
	ctx := context.Background()
	since := end.Add(-7 * 24 * time.Hour)
	for b.Loop() {
		if _, _, err := UsageReport(ctx, d, since, ""); err != nil {
			b.Fatal(err)
		}
	}
}
