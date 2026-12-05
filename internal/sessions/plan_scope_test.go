package sessions

import (
	"context"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
)

// planUses reports whether the query plan of q searches the index.
func planUses(t *testing.T, d *db.DB, q string, args []any, index string) bool {
	t.Helper()
	rows, err := d.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "USING INDEX "+index+" ") || strings.Contains(detail, "USING COVERING INDEX "+index+" ") {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

// TestScopeFilterUsesParentIndex checks that the walk from a session to its forks searches
// sessions_parent.
func TestScopeFilterUsesParentIndex(t *testing.T) {
	d := dbtest.Open(t)
	cases := []struct {
		name       string
		sc         Scope
		exceptions []string
	}{
		{"keys", Scope{Keys: []string{"telegram:dm:1", "cli:user"}}, nil},
		// No index serves LIKE with ESCAPE, so the anchor reads each sessions row once.
		{"prefix", Scope{Prefixes: []string{"telegram:group:-100:"}}, []string{"sessions"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cond, args := scopeFilter("m.session_id", c.sc)
			q := "SELECT m.id FROM messages m WHERE 1" + cond
			dbtest.AssertNoScan(t, d, q, args, c.exceptions...)
			if !planUses(t, d, q, args, "sessions_parent") {
				t.Fatal("the walk to the forks must search the index sessions_parent")
			}
		})
	}
}

// TestTraceChildrenQueryUsesParentIndex checks that the child sessions of one turn come from
// a search of sessions_parent, not from a full read of an index.
func TestTraceChildrenQueryUsesParentIndex(t *testing.T) {
	d := dbtest.Open(t)
	args := []any{"s1", int64(0), int64(0), int64(0)}
	dbtest.AssertNoScan(t, d, traceChildrenQuery, args)
	if !planUses(t, d, traceChildrenQuery, args, "sessions_parent") {
		t.Fatal("the child query of the trace must search the index sessions_parent")
	}
}
