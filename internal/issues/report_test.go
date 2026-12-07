package issues

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

// at returns a Unix ms time on a day of December 2026, UTC.
func at(day, hour, minute int) int64 {
	return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC).UnixMilli()
}

// fixture writes a state.db with each case of the report and returns its path.
//
// Session a (chat) has an old patch error before the window, a turn on Dec 12 with 3
// terminal errors of one signature, a NULL row, a row with the flag 0, and a subagent child
// with $7.00, and a turn on Dec 13 with a patch error of the old signature. Session f is a
// fork of a with copies of the errors. Session c (cron) has a turn that stopped at the round
// limit.
func fixture(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "state.db")
	d, err := db.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	session := func(id, title, parent, kind string, started int64) {
		exec(`INSERT INTO sessions (id, title, parent_id, kind, started_at) VALUES (?, ?, ?, ?, ?)`,
			id, title, parent, kind, started)
	}
	msg := func(sess, role string, ts int64, content, tool string, cost, isErr any, finish string) {
		exec(`INSERT INTO messages (session_id, role, content, tool_name, cost_usd, is_error, finish_reason, timestamp)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, sess, role, content, tool, cost, isErr, finish, ts)
	}
	session("a", "Deploy plan", "", "chat", at(9, 10, 0))
	session("k", "", "a", "subagent", at(12, 10, 5))
	session("f", "Deploy plan (fork)", "a", "chat", at(13, 9, 0))
	session("c", "nightly", "", "cron", at(14, 1, 0))
	msg("a", "user", at(5, 10, 0), "old", "", nil, nil, "")
	msg("a", "tool", at(5, 10, 1), "old_string not found in /home/u/p/main.go", "patch", nil, 1, "")
	msg("a", "user", at(12, 10, 0), "deploy", "", nil, nil, "")
	msg("a", "assistant", at(12, 10, 1), "", "", 0.40, nil, "tool_calls")
	msg("a", "tool", at(12, 10, 2), "exit code 1: go test /home/u/p/x\nmore output", "terminal", nil, 1, "")
	msg("a", "tool", at(12, 10, 3), "exit code 2: go test /home/u/p/y", "terminal", nil, 1, "")
	msg("a", "tool", at(12, 10, 4), "exit code 1: go test /srv/z/w", "terminal", nil, 1, "")
	msg("a", "tool", at(12, 10, 5), "no such file /x/y", "read_file", nil, nil, "")
	msg("a", "tool", at(12, 10, 6), "ok", "read_file", nil, 0, "")
	msg("a", "user", at(13, 10, 0), "fix", "", nil, nil, "")
	msg("a", "tool", at(13, 10, 1), "old_string not found in /home/u/q/other.go", "patch", nil, 1, "")
	msg("k", "user", at(12, 10, 5), "task", "", nil, nil, "")
	msg("k", "assistant", at(12, 10, 30), "", "", 7.00, nil, "stop")
	msg("f", "user", at(13, 9, 1), "deploy", "", nil, nil, "")
	for i := range 3 {
		msg("f", "tool", at(13, 9, 2+i), "exit code 1: go test /home/u/p/x", "terminal", nil, 1, "")
	}
	msg("f", "assistant", at(13, 9, 10), "", "", 50.0, nil, "stop")
	msg("c", "user", at(14, 1, 0), "run", "", nil, nil, "")
	msg("c", "assistant", at(14, 1, 30), "summary", "", 0.10, nil, "round_limit")
	return p
}

var reportNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func TestBuildCases(t *testing.T) {
	ctx := context.Background()
	// The read-only handle shows that Build only reads.
	d, err := db.OpenReadOnly(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	r, err := Build(ctx, d, 7, reportNow)
	if err != nil {
		t.Fatal(err)
	}
	if r.NoData || r.Days != 7 || !r.Since.Equal(time.UnixMilli(at(12, 10, 2))) {
		t.Fatalf("%+v", r)
	}
	want := []Item{
		{Kind: "terminal", Text: "exit code <n>: go test <path>", Count: 3, Rank: 6, New: true, SessionID: "a"},
		{Kind: "repeat loop", Text: "terminal failed 3 or more times in one turn", Count: 1, Rank: 3, SessionID: "a"},
		{Kind: "turn over $5", Text: `session "Deploy plan", $7.40 with subagents`, Count: 1, Rank: 2, SessionID: "a"},
		{Kind: "turn stopped", Text: "max tool rounds reached", Count: 1, Rank: 2, SessionID: "c"},
		{Kind: "patch", Text: "old_string not found in <path>", Count: 1, Rank: 1, SessionID: "a"},
	}
	if !reflect.DeepEqual(r.Items, want) {
		t.Fatalf("got  %+v\nwant %+v", r.Items, want)
	}
}

func TestBuildDaysLimits(t *testing.T) {
	ctx := context.Background()
	d, err := db.OpenReadOnly(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, c := range []struct{ in, want int }{{0, 7}, {-3, 7}, {1, 1}, {90, 90}, {120, 90}} {
		r, err := Build(ctx, d, c.in, reportNow)
		if err != nil || r.Days != c.want {
			t.Fatalf("days %d: %+v %v", c.in, r, err)
		}
	}
	// The window of 1 day holds no flagged row and no case, so Since is zero and the list is empty.
	r, err := Build(ctx, d, 1, reportNow)
	if err != nil || !r.Since.IsZero() || len(r.Items) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	// The window of 30 days holds the old patch row too. No row of the signature is older than
	// the window, so it counts 2 times, it is new, and its rank doubles.
	r, err = Build(ctx, d, 30, reportNow)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range r.Items {
		if it.Kind == "patch" {
			found = true
			if it.Count != 2 || !it.New || it.Rank != 4 {
				t.Fatalf("%+v", it)
			}
		}
	}
	if !found {
		t.Fatalf("no patch item: %+v", r.Items)
	}
}

func TestBuildSchemaUnder16(t *testing.T) {
	ctx := context.Background()
	p := fixture(t)
	w, err := db.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ExecContext(ctx, `DELETE FROM schema_version WHERE version >= 16`); err != nil {
		t.Fatal(err)
	}
	w.Close()
	d, err := db.OpenReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	r, err := Build(ctx, d, 7, reportNow)
	if err != nil || !r.NoData || len(r.Items) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestFormat(t *testing.T) {
	since := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	// Each line ends with the session of the newest case. A kind over 13 runes is cut, so the
	// columns stay in place.
	r := Report{Since: since, Days: 7, Items: []Item{
		{Kind: "terminal", Text: "exit code <n>: go test <path>", Count: 12, Rank: 24, New: true, SessionID: "019ad3c1f2a0b7c4e15"},
		{Kind: "patch", Text: "old_string not found in <path>", Count: 4, Rank: 4, SessionID: "019ad3c1f2a0b7c4e15"},
		{Kind: "turn stopped", Text: "max tool rounds reached", Count: 3, Rank: 6, SessionID: "019ad2aa01b2c3d4e56"},
		{Kind: "turn over $5", Text: `session "Deploy plan", $7.40 with subagents`, Count: 2, Rank: 4, SessionID: "019ad3c1f2a0b7c4e15"},
		{Kind: "mcp_github_create_issue", Text: "MCP error -<n>: invalid params", Count: 2, Rank: 4, New: true, SessionID: "019ad40011aa22bb337"},
		{Kind: "repeat loop", Text: "cronjob failed 3 or more times in one turn", Count: 1, Rank: 3, SessionID: "019ad2aa01b2c3d4e56"},
	}}
	want := "Failures since 2026-12-10 (the first row with an error flag), last 7 days:\n\n" +
		"  12×  terminal       exit code <n>: go test <path>                new  019ad3c1f2a0b7c4e15\n" +
		"   4×  patch          old_string not found in <path>                    019ad3c1f2a0b7c4e15\n" +
		"   3×  turn stopped   max tool rounds reached                           019ad2aa01b2c3d4e56\n" +
		"   2×  turn over $5   session \"Deploy plan\", $7.40 with subagents       019ad3c1f2a0b7c4e15\n" +
		"   2×  mcp_github_c…  MCP error -<n>: invalid params               new  019ad40011aa22bb337\n" +
		"   1×  repeat loop    cronjob failed 3 or more times in one turn        019ad2aa01b2c3d4e56\n\n" +
		"The last column is the session of the newest case.\n" +
		"Run tether sessions trace <id> for one turn.\n"
	if got := Format(r); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	// With no session and no new item, a line has no space at the end, and the report has no
	// line about the last column.
	r = Report{Since: since, Days: 7, Items: []Item{
		{Kind: "terminal", Text: "exit code <n>: go test <path>", Count: 12},
		{Kind: "turn over $5", Text: `session "Deploy plan", $7.40 with subagents`, Count: 2},
	}}
	want = "Failures since 2026-12-10 (the first row with an error flag), last 7 days:\n\n" +
		"  12×  terminal       exit code <n>: go test <path>\n" +
		"   2×  turn over $5   session \"Deploy plan\", $7.40 with subagents\n\n" +
		"Run tether sessions trace <id> for one turn.\n"
	if got := Format(r); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := Format(Report{Days: 7, NoData: true}); got != "No data yet. The error flag of tool calls starts with schema 16. Start the gateway of this release once.\n" {
		t.Fatalf("%q", got)
	}
	if got := Format(Report{Days: 1}); got != "Failures of the last 1 day (no row with an error flag yet):\n\nNo failures.\n" {
		t.Fatalf("%q", got)
	}
}

func TestFormatCutsLongKind(t *testing.T) {
	out := Format(Report{Days: 1, Items: []Item{{Kind: strings.Repeat("k", 20), Text: "t", Count: 1}}})
	if !strings.Contains(out, "   1×  "+strings.Repeat("k", 12)+"…  t") {
		t.Fatalf("%q", out)
	}
}
