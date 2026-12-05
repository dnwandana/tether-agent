package db

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var pre017Name = regexp.MustCompile(`^pre-017-\d{8}-\d{6}\.db$`)

// A database at schema version 16 gains the two read indexes of migration 017. The rows
// stay, the open copies the file first, and a time-window query uses the partial index.
func TestMigrationReadIndexesFrom016(t *testing.T) {
	ctx := context.Background()
	p := oldDB(t, 16)
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"messages_assistant_at": "ON messages(timestamp) WHERE role = 'assistant'",
		"sessions_parent":       "ON sessions(parent_id)",
	} {
		var text string
		if err := d.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`,
			name).Scan(&text); err != nil {
			t.Fatal(name, err)
		}
		if !strings.Contains(text, want) {
			t.Fatalf("index %s: got %q, want %q in it", name, text, want)
		}
	}
	var title string
	if err := d.QueryRowContext(ctx, `SELECT title FROM sessions WHERE id = 's1'`).Scan(&title); err != nil ||
		title != "before the migration" {
		t.Fatal("the migration must keep the rows:", title, err)
	}
	for q, index := range map[string]string{
		`SELECT COALESCE(SUM(cost_usd), 0) FROM messages WHERE role = 'assistant' AND model != '' AND timestamp >= ?`: "messages_assistant_at",
		`SELECT id FROM sessions WHERE parent_id = ?`:                                                                 "sessions_parent",
	} {
		if plan := planText(t, d, q); !strings.Contains(plan, "USING INDEX "+index) &&
			!strings.Contains(plan, "USING COVERING INDEX "+index) {
			t.Fatalf("%s: the plan does not use %s:\n%s", q, index, plan)
		}
	}
	if v, err := d.SchemaVersion(ctx); err != nil || v != LatestVersion() || LatestVersion() < 17 {
		t.Fatal(v, LatestVersion(), err)
	}
	d.Close()
	// A second open runs no migration, so it makes no second copy.
	d2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	d2.Close()
	files, err := ListSnapshots(SnapshotsDir(filepath.Dir(p)))
	if err != nil || len(files) != 1 || !pre017Name.MatchString(files[0].Name) {
		t.Fatal("want one pre-017 copy:", files, err)
	}
}

// planText returns the detail column of each line of EXPLAIN QUERY PLAN for q, with "?"
// bound to 0.
func planText(t *testing.T, d *DB, q string) string {
	t.Helper()
	args := make([]any, strings.Count(q, "?"))
	for i := range args {
		args[i] = 0
	}
	rows, err := d.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}
