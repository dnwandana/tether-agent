package backup

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/dnwandana/tether-agent/internal/db"
)

var ctx = context.Background()

// newDataDir opens <tmp>/state.db with one session row and one message row. The rows stay in
// the WAL, because live stays open until the test ends.
func newDataDir(t *testing.T) (dir string, live *db.DB) {
	t.Helper()
	dir = t.TempDir()
	live, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { live.Close() })
	if _, err := live.Exec("INSERT INTO sessions(id, title) VALUES('s1', 'snapshot')"); err != nil {
		t.Fatal(err)
	}
	if _, err := live.Exec("INSERT INTO messages(session_id, role, content) VALUES('s1', 'user', 'hello snapshot')"); err != nil {
		t.Fatal(err)
	}
	return dir, live
}

func TestCheckDBAndStats(t *testing.T) {
	_, live := newDataDir(t)
	if err := live.Check(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := readStats(ctx, live)
	if err != nil || s.Messages != 1 || s.Sessions != 1 || s.CronJobs != 0 || s.SchemaVersion != db.LatestVersion() {
		t.Fatal(s, err)
	}
}
