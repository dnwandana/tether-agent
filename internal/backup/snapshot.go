package backup

import (
	"context"
	"fmt"

	"github.com/dnwandana/tether-agent/internal/db"
)

// DBStats holds the schema version and the row counts of a state.db for the reports.
type DBStats struct {
	SchemaVersion, Messages, Sessions, CronJobs int
}

// readStats reads the schema version and the row counts that the reports show.
func readStats(ctx context.Context, d *db.DB) (DBStats, error) {
	var s DBStats
	v, err := d.SchemaVersion(ctx)
	if err != nil {
		return DBStats{}, err
	}
	s.SchemaVersion = v
	counts := []struct {
		table string
		dst   *int
	}{
		{"messages", &s.Messages},
		{"sessions", &s.Sessions},
		{"cron_jobs", &s.CronJobs},
	}
	for _, c := range counts {
		// The table name comes from the fixed list above, not from input.
		if err := d.QueryRowContext(ctx, "SELECT count(*) FROM "+c.table).Scan(c.dst); err != nil {
			return DBStats{}, fmt.Errorf("count the rows in %s: %w", c.table, err)
		}
	}
	return s, nil
}
