package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// countedSessionsMux returns a mux with the sessions routes on a DB that counts its queries.
func countedSessionsMux(t *testing.T) (*http.ServeMux, *sessions.Store, *db.DB) {
	t.Helper()
	d := dbtest.Open(t, dbtest.Counted())
	st := sessions.New(d)
	api := &SessionsAPI{D: Deps{DB: d, Sessions: st, Redact: sessRedact}}
	mux := http.NewServeMux()
	api.Register(mux)
	return mux, st, d
}

// TestSessionsListThreeQueries checks that one page of the list runs the count, the page, and
// the children, and no query for each row.
func TestSessionsListThreeQueries(t *testing.T) {
	mux, st, d := countedSessionsMux(t)
	goldenSessionsFixture(t, st, d)
	dbtest.ResetCounts(d)
	var page SessionPage
	if code := sessGet(t, mux, "/api/sessions?limit=50", &page); code != http.StatusOK || len(page.Rows) != 3 {
		t.Fatal(code, page)
	}
	if got := dbtest.Counts(d).Queries; got != 3 {
		t.Fatalf("GET /api/sessions ran %d queries, want 3: the count, the page, and the children", got)
	}
}

// TestSessionsListEmptyPage checks that ChildrenOf with no ids runs no query, and that an
// empty page gives the JSON list [].
func TestSessionsListEmptyPage(t *testing.T) {
	mux, st, d := countedSessionsMux(t)
	dbtest.ResetCounts(d)
	kids, err := st.ChildrenOf(context.Background(), nil)
	if err != nil || len(kids) != 0 {
		t.Fatal(kids, err)
	}
	if got := dbtest.Counts(d).Queries; got != 0 {
		t.Fatalf("ChildrenOf with no ids ran %d queries, want 0", got)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"rows":[]`) {
		t.Fatal(rec.Code, rec.Body)
	}
	if got := dbtest.Counts(d).Queries; got != 1 {
		t.Fatalf("an empty page ran %d queries, want 1: the count", got)
	}
}

// TestSessionsOneTwoQueries checks that the detail route runs Row and ChildrenOf, and no
// query for each child.
func TestSessionsOneTwoQueries(t *testing.T) {
	mux, st, d := countedSessionsMux(t)
	_, parent := goldenSessionsFixture(t, st, d)
	dbtest.ResetCounts(d)
	var row SessionRow
	if code := sessGet(t, mux, "/api/sessions/"+parent, &row); code != http.StatusOK {
		t.Fatal(code, row)
	}
	if got := dbtest.Counts(d).Queries; got != 2 {
		t.Fatalf("GET /api/sessions/<id> ran %d queries, want 2: the row and the children", got)
	}
}
