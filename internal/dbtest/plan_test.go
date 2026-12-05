package dbtest

import (
	"fmt"
	"strings"
	"testing"
)

// recTB records the failures of AssertNoScan and does not stop the test.
type recTB struct {
	testing.TB
	errs  []string
	fatal bool
}

func (r *recTB) Helper()                   {}
func (r *recTB) Errorf(f string, a ...any) { r.errs = append(r.errs, fmt.Sprintf(f, a...)) }
func (r *recTB) Fatalf(f string, a ...any) { r.fatal = true; r.Errorf(f, a...) }

func TestAssertNoScan(t *testing.T) {
	d := Open(t)
	cases := []struct {
		name       string
		query      string
		args       []any
		exceptions []string
		fail       bool
		text       string // part of the failure text
	}{
		{"index search", `SELECT id FROM messages WHERE session_id = ? ORDER BY id`, []any{"s1"}, nil, false, ""},
		{"covering index scan", `SELECT count(*) FROM messages`, nil, nil, false, ""},
		{"table name scan", `SELECT id FROM messages WHERE content = ?`, []any{"x"}, nil, true, "table messages"},
		{"alias m scan", `SELECT m.id FROM messages m WHERE m.content = ?`, []any{"x"}, nil, true, "alias m"},
		{"alias s scan in a join", `SELECT s.title FROM sessions s JOIN messages m ON m.session_id = s.id
			WHERE s.title = ?`, []any{"x"}, nil, true, "table sessions"},
		{"exception", `SELECT s.title FROM sessions s JOIN messages m ON m.session_id = s.id
			WHERE s.title = ?`, []any{"x"}, []string{"s"}, false, ""},
		{"alias u scan", `SELECT u.id FROM messages u JOIN messages a ON a.session_id = u.session_id
			WHERE u.content = ?`, []any{"x"}, nil, true, "alias u"},
		{"alias c of sessions", `SELECT c.id FROM sessions c WHERE c.title = ?`, []any{"x"}, nil, true, "alias c"},
		{"alias c of compactions", `SELECT count(*) FROM compactions c WHERE c.created_at >= ?`, []any{0}, nil, false, ""},
		{"other table", `SELECT id FROM cron_jobs WHERE name = ?`, []any{"x"}, nil, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &recTB{TB: t}
			AssertNoScan(r, d, c.query, c.args, c.exceptions...)
			if r.fatal {
				t.Fatalf("unexpected fatal: %v", r.errs)
			}
			if got := len(r.errs) > 0; got != c.fail {
				t.Fatalf("fail %v, want %v: %v", got, c.fail, r.errs)
			}
			if c.fail && !strings.Contains(strings.Join(r.errs, "\n"), c.text) {
				t.Fatalf("the failure text does not name %q: %v", c.text, r.errs)
			}
		})
	}
}

func TestAssertNoScanBadQuery(t *testing.T) {
	r := &recTB{TB: t}
	AssertNoScan(r, Open(t), `SELECT nope FROM nothing`, nil)
	if !r.fatal {
		t.Fatal("a query that does not compile must stop the test")
	}
}
