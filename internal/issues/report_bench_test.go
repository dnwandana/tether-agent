package issues

import (
	"context"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
)

// issuesBenchDB opens the seeded DB and returns it with the seed end time.
func issuesBenchDB(tb testing.TB) (*db.DB, time.Time) {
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

func TestIssuesBenchFixture(t *testing.T) {
	d, end := issuesBenchDB(t)
	if _, err := Build(context.Background(), d, 7, end); err != nil {
		t.Fatal(err)
	}
	if time.Since(end) > 25*time.Hour {
		t.Fatalf("the seed end %v is older than the template limit", end)
	}
}

// BenchmarkIssuesReport7d builds the issues report of 7 days on the seeded DB.
func BenchmarkIssuesReport7d(b *testing.B) {
	d, end := issuesBenchDB(b)
	ctx := context.Background()
	for b.Loop() {
		if _, err := Build(ctx, d, 7, end); err != nil {
			b.Fatal(err)
		}
	}
}
