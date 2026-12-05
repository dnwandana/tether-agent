package dashboard

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// seedEnd returns the end of the seed: the newest message time plus one minute.
func seedEnd(tb testing.TB, d *db.DB) time.Time {
	tb.Helper()
	var ms int64
	if err := d.QueryRowContext(context.Background(), `SELECT max(timestamp) FROM messages`).Scan(&ms); err != nil {
		tb.Fatal(err)
	}
	return time.UnixMilli(ms).Add(time.Minute)
}

// newSessionsBench opens the DB with opts and serves the sessions routes on a new mux.
func newSessionsBench(tb testing.TB, opts ...dbtest.Option) (*db.DB, *http.ServeMux) {
	tb.Helper()
	d := dbtest.Open(tb, opts...)
	log := slog.New(slog.DiscardHandler)
	api := &SessionsAPI{D: Deps{Sessions: sessions.New(d), Log: log}}
	mux := http.NewServeMux()
	api.Register(mux)
	return d, mux
}

// newJobsBench opens the seeded DB and serves the jobs routes on a new mux.
func newJobsBench(tb testing.TB) *http.ServeMux {
	tb.Helper()
	d := dbtest.Open(tb, dbtest.Seeded())
	end := seedEnd(tb, d)
	api := NewJobsAPI(JobsDeps{
		Jobs:     &cron.Store{DB: d, Loc: time.UTC, RunHistory: 50},
		Held:     &cron.HeldStore{DB: d},
		Goals:    &goals.Store{DB: d},
		Sessions: sessions.New(d),
		DB:       d,
		Now:      func() time.Time { return end },
		Log:      slog.New(slog.DiscardHandler),
	})
	mux := http.NewServeMux()
	api.Register(mux)
	return mux
}

// benchGet serves one GET request and fails the test when the status is not 200.
func benchGet(tb testing.TB, mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	tb.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		tb.Fatalf("GET %s: status %d: %s", path, rec.Code, rec.Body.String())
	}
	return rec
}

func TestPagesBenchFixtures(t *testing.T) {
	_, sm := newSessionsBench(t, dbtest.Seeded())
	var page SessionPage
	if err := json.Unmarshal(benchGet(t, sm, "/api/sessions?limit=50").Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 50 || page.Total != 99 { // 87 chat and 12 cron sessions
		t.Fatalf("got %d rows of %d, want 50 of 99", len(page.Rows), page.Total)
	}
	var jobs []JobRow
	if err := json.Unmarshal(benchGet(t, newJobsBench(t), "/api/jobs").Body.Bytes(), &jobs); err != nil {
		t.Fatal(err)
	}
	if len(jobs) != dbtest.SeedJobs {
		t.Fatalf("got %d jobs, want %d", len(jobs), dbtest.SeedJobs)
	}
}

// BenchmarkSessionsPage50 serves the first page of 50 sessions. It reports the queries of
// one request.
func BenchmarkSessionsPage50(b *testing.B) {
	d, mux := newSessionsBench(b, dbtest.Seeded(), dbtest.Counted())
	dbtest.ResetCounts(d)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchGet(b, mux, "/api/sessions?limit=50")
	}
	b.StopTimer()
	b.ReportMetric(float64(dbtest.Counts(d).Queries)/float64(b.N), "queries/op")
}

// BenchmarkJobsPage serves the jobs page with the seeded jobs.
func BenchmarkJobsPage(b *testing.B) {
	mux := newJobsBench(b)
	for b.Loop() {
		benchGet(b, mux, "/api/jobs")
	}
}
