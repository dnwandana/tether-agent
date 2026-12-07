package sessions

import (
	"context"
	"testing"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
)

// TestChildrenOfMatchesChildren checks that one ChildrenOf call gives, for each parent, the
// hidden children with their message count and cost.
func TestChildrenOfMatchesChildren(t *testing.T) {
	d := dbtest.Open(t)
	st := New(d)
	ctx := context.Background()
	mk := func(s Session) string {
		got, err := st.Create(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return got.ID
	}
	p1, p2 := mk(Session{Key: "cli:a", Source: "cli"}), mk(Session{Key: "cli:b", Source: "cli"})
	a := mk(Session{Source: "cli", Kind: KindSubagent, ParentID: p1})
	mk(Session{Source: "cli", Kind: KindReview, ParentID: p1})
	mk(Session{Source: "cli", Kind: KindTidy, ParentID: p2})
	mk(Session{Source: "cli", Kind: "chat", ParentID: p2})  // a fork is not a hidden child
	mk(Session{Source: "cli", Kind: KindAux, ParentID: p2}) // ChildrenOf does not list aux sessions
	for _, meta := range []MessageMeta{{Model: "m", CostUSD: new(0.5)}, {Model: "m"}} {
		if _, err := st.Append(ctx, a, provider.Message{Role: provider.RoleAssistant, Content: "x"}, meta); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.ChildrenOf(ctx, []string{p1, p2})
	if err != nil {
		t.Fatal(err)
	}
	if len(got[p1]) != 2 || len(got[p2]) != 1 {
		t.Fatalf("parent 1 has %d children, parent 2 has %d, want 2 and 1", len(got[p1]), len(got[p2]))
	}
	// Children created in the same millisecond sort by id, so find the child by its id.
	found := false
	for _, c := range got[p1] {
		if c.ID != a {
			continue
		}
		found = true
		if c.MessageCount != 2 || c.CostUSD != 0.5 || !c.Unpriced {
			t.Fatalf("%+v", c)
		}
	}
	if !found {
		t.Fatalf("child %s is missing in %+v", a, got[p1])
	}
	dbtest.AssertNoScan(t, d, childrenOfQuery(2), []any{p1, p2, KindSubagent, KindReview, KindGoalJudge, KindTidy})
}
