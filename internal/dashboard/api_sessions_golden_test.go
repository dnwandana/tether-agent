package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

var updateSessionsGolden = flag.Bool("update-sessions-golden", false, "write the golden files of the sessions routes")

// goldenSessionsFixture writes a fixed set of sessions and messages. It returns the names
// that replace the random session ids in the JSON, and the id of the parent with children.
func goldenSessionsFixture(t *testing.T, st *sessions.Store, d *db.DB) (map[string]string, string) {
	t.Helper()
	ctx := context.Background()
	create := func(s sessions.Session) string {
		got, err := st.Create(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return got.ID
	}
	add := func(id string, role provider.Role, model string, cost float64) int64 {
		mid, err := st.Append(ctx, id, provider.Message{Role: role, Content: "x"}, sessions.MessageMeta{Model: model, CostUSD: priced(cost)})
		if err != nil {
			t.Fatal(err)
		}
		return mid
	}
	dash := create(sessions.Session{Key: SessionKey, Source: ChannelName, ChatID: OwnerChatID, Title: "Deploy sk-live-123"})
	tg := create(sessions.Session{Key: "telegram:42:7", Source: "telegram", ChatID: "42", ThreadID: "7", Title: "ops"})
	cli := create(sessions.Session{Key: "cli:user", Source: "cli", Title: "notes"})
	sub := create(sessions.Session{Source: ChannelName, Kind: sessions.KindSubagent, ParentID: dash, Title: "Child sk-live-123"})
	rev := create(sessions.Session{Source: ChannelName, Kind: sessions.KindReview, ParentID: dash, Title: "Review"})
	add(dash, provider.RoleUser, "", 0)
	add(dash, provider.RoleAssistant, "glm-4.7", 0.25)      // counts
	add(dash, provider.RoleAssistant, "", 9)                // no model: does not count
	add(dash, provider.RoleAssistant, "glm-4.7", 0)         // no price: NULL cost
	fork := add(dash, provider.RoleAssistant, "glm-4.7", 5) // made older than the session below
	add(sub, provider.RoleAssistant, "glm-4.7", 0.5)
	add(tg, provider.RoleAssistant, "glm-4.7", 1.5)
	// Fixed times give a fixed JSON and a fixed order. The messages keep the time of now, which
	// is after each start.
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	for i, id := range []string{dash, tg, cli, sub, rev} {
		start, active := base+int64(i)*60_000, base+int64(10-i)*3_600_000
		if _, err := d.ExecContext(ctx, `UPDATE sessions SET started_at = ?, last_active = ? WHERE id = ?`, start, active, id); err != nil {
			t.Fatal(err)
		}
	}
	// A row older than the start of the session is a fork copy, and it does not count.
	if _, err := d.ExecContext(ctx, `UPDATE messages SET timestamp = ? WHERE id = ?`, base-1, fork); err != nil {
		t.Fatal(err)
	}
	return map[string]string{dash: "S-dash", tg: "S-tg", cli: "S-cli", sub: "S-sub", rev: "S-rev"}, dash
}

// sessionsGolden compares body, with the names in place of the ids, with the golden file.
// The flag -update-sessions-golden writes the file.
func sessionsGolden(t *testing.T, file string, body []byte, names map[string]string) {
	t.Helper()
	text := string(body)
	for id, name := range names {
		text = strings.ReplaceAll(text, id, name)
	}
	var out bytes.Buffer
	if err := json.Indent(&out, []byte(text), "", "  "); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", file)
	if *updateSessionsGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("the JSON of %s changed:\n%s", file, out.String())
	}
}

// TestSessionsRoutesGolden checks that the list route and the one route give the JSON of the
// golden files, which the code before the batch change wrote.
func TestSessionsRoutesGolden(t *testing.T) {
	mux, st, d := sessionsTestMux(t)
	names, parent := goldenSessionsFixture(t, st, d)
	get := func(path string) []byte {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return rec.Body.Bytes()
	}
	list, one := get("/api/sessions?limit=50"), get("/api/sessions/"+parent)
	sessionsGolden(t, "sessions_list.golden.json", list, names)
	sessionsGolden(t, "sessions_one.golden.json", one, names)

	var page SessionPage
	if err := json.Unmarshal(list, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 3 || page.Rows[0].ID != parent || len(page.Rows[0].Children) != 2 ||
		page.Rows[0].Children[0].Title != "Child ***" || page.Rows[0].Children[0].CostUSD != 0.5 {
		t.Fatalf("%+v", page)
	}
	var row SessionRow
	if err := json.Unmarshal(one, &row); err != nil {
		t.Fatal(err)
	}
	if row.CostUSD != 0.25 || row.Title != "Deploy ***" || len(row.Children) != 2 || row.Children[0].Title != "Child ***" {
		t.Fatalf("%+v", row)
	}
}

// priced returns nil for a cost of 0, so the row stays unpriced.
func priced(cost float64) *float64 {
	if cost == 0 {
		return nil
	}
	return &cost
}
