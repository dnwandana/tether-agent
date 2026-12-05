package sessions

import (
	"testing"

	"github.com/dnwandana/tether-agent/internal/dbtest"
)

// TestParentQueriesUseIndex checks that the readers of sessions.parent_id search the index
// sessions_parent and do not scan the sessions table.
func TestParentQueriesUseIndex(t *testing.T) {
	d := dbtest.Open(t)
	cases := []struct {
		name  string
		query string
		args  []any
	}{
		{"children of one parent", childrenQuery, []any{"p1", KindSubagent, KindReview, KindGoalJudge, KindTidy}},
		{"aux session of a parent", auxIDQuery(false), []any{KindAux, "p1"}},
		{"aux session with no parent", auxIDQuery(true), []any{KindAux, "", auxTitle, auxOrphanSource}},
		{"clear one parent", clearParentsQuery(1), []any{"p1"}},
		{"clear three parents", clearParentsQuery(3), []any{"p1", "p2", "p3"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dbtest.AssertNoScan(t, d, c.query, c.args)
		})
	}
}

// TestClearParentsQueryText checks the placeholders of the builder.
func TestClearParentsQueryText(t *testing.T) {
	if got, want := clearParentsQuery(3), `UPDATE sessions SET parent_id = '' WHERE parent_id IN (?,?,?)`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
