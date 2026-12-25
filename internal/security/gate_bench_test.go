package security_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/security"
)

// benchPrompter answers "once" to each question. Once saves no grant, so each op asks again.
type benchPrompter struct {
	mu   sync.Mutex
	n    int
	last security.ApprovalRequest
}

func (p *benchPrompter) PromptApproval(_ context.Context, req security.ApprovalRequest) (security.Scope, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	p.last = req
	return security.ScopeOnce, nil
}

// gateBenchCommands returns 8 safe commands, 8 commands with a general dangerous rule, and
// 4 commands with a protected path rule, for the home folder home.
func gateBenchCommands(home string) []struct{ cmd, class string } {
	return []struct{ cmd, class string }{
		{"ls -la", "safe"},
		{"git status", "safe"},
		{"go test ./...", "safe"},
		{"cat README.md", "safe"},
		{"grep -rn TODO internal", "safe"},
		{"echo hello", "safe"},
		{"pwd", "safe"},
		{"wc -l go.mod", "safe"},
		{"rm -rf build", "dangerous"},
		{"rm -rf /tmp/bench-x", "dangerous"},
		{"chmod 777 /srv/www", "dangerous"},
		{"git reset --hard HEAD~1", "dangerous"},
		{"git push --force origin main", "dangerous"},
		{"git clean -fdx", "dangerous"},
		{"find . -name '*.tmp' -delete", "dangerous"},
		{"pkill -9 node", "dangerous"},
		{"cp a " + home + "/.ssh/config", "protected"},
		{"cp evil " + home + "/.tether/.env", "protected"},
		{"sed -i s/a/b/ " + home + "/.tether/.env", "protected"},
		{"echo x > " + home + "/.tether/skills/a/SKILL.md", "protected"},
	}
}

func benchRequest(cmd, workdir string) security.ApprovalRequest {
	return security.ApprovalRequest{SessionID: "bench", SessionKey: "cli:bench", Kind: "chat", Command: cmd, Workdir: workdir}
}

// newBenchGate returns a gate with the real protected paths of a new home, its Prompter,
// and the home.
func newBenchGate(tb testing.TB) (g *security.Gate, p *benchPrompter, home string) {
	tb.Helper()
	home = tb.TempDir()
	tb.Setenv("HOME", home)
	security.UpdatePolicy(func(pol *security.Policy) {
		pol.ProtectedPaths = security.ProtectedPaths(filepath.Join(home, ".tether"), home)
	})
	tb.Cleanup(security.ResetPolicy)
	g = &security.Gate{Mode: "manual", CronMode: "deny", Timeout: 5 * time.Second, DB: dbtest.Open(tb)}
	return g, &benchPrompter{}, home
}

// BenchmarkGateCheck checks 20 commands in each op. Production pays one more fsync for each
// logged decision. This benchmark shows the CPU cost only, because the dbtest default is
// synchronous(OFF).
func BenchmarkGateCheck(b *testing.B) {
	g, p, home := newBenchGate(b)
	cmds, work := gateBenchCommands(home), filepath.Join(home, "work")
	ctx := context.Background()
	for b.Loop() {
		for _, c := range cmds {
			if err := g.Check(ctx, benchRequest(c.cmd, work), p); err != nil {
				b.Fatal(c.cmd, err)
			}
		}
	}
}

// TestGateBenchCommands checks the class of each command of the benchmark, so the
// benchmark measures the three paths of the gate: no rule, a dangerous rule, and a
// protected path rule.
func TestGateBenchCommands(t *testing.T) {
	g, p, home := newBenchGate(t)
	cmds, work := gateBenchCommands(home), filepath.Join(home, "work")
	if len(cmds) != 20 {
		t.Fatalf("want 20 commands, got %d", len(cmds))
	}
	counts := map[string]int{}
	for _, c := range cmds {
		before := p.n
		if err := g.Check(context.Background(), benchRequest(c.cmd, work), p); err != nil {
			t.Fatalf("%q: %v", c.cmd, err)
		}
		asked := p.n - before
		switch c.class {
		case "safe":
			if asked != 0 {
				t.Errorf("%q: a safe command must not ask", c.cmd)
			}
		case "dangerous":
			if asked != 1 || security.IsProtectedPatternID(p.last.PatternID) {
				t.Errorf("%q: want one question for a general rule, got %d (%s)", c.cmd, asked, p.last.PatternID)
			}
		case "protected":
			if asked != 1 || !strings.HasPrefix(p.last.PatternID, "protected_path_") {
				t.Errorf("%q: want one question for a protected path rule, got %d (%s)", c.cmd, asked, p.last.PatternID)
			}
		default:
			t.Fatalf("%q: unknown class %q", c.cmd, c.class)
		}
		counts[c.class]++
	}
	if counts["safe"] != 8 || counts["dangerous"] != 8 || counts["protected"] != 4 {
		t.Fatalf("want 8 safe, 8 dangerous, and 4 protected commands, got %v", counts)
	}
}

// autoBenchCommand matches the general rule of a recursive delete, which is a check case in
// an auto chat.
const autoBenchCommand = "rm -rf build"

// autoBenchChecker allows each check case. It counts the calls and keeps the last input.
type autoBenchChecker struct {
	n    atomic.Int64
	last atomic.Pointer[security.AutoInput]
}

func (c *autoBenchChecker) Check(_ context.Context, in security.AutoInput) (allow bool, reason string, ok bool, cause string) {
	c.n.Add(1)
	c.last.Store(&in)
	return true, "a usual step of the work", true, ""
}

func autoBenchRequest(cmd, workdir string) security.ApprovalRequest {
	req := benchRequest(cmd, workdir)
	req.Scope, req.Tool, req.RootSessionID = "cli", "terminal", "bench"
	return req
}

// newAutoBenchGate returns the gate of newBenchGate with a stored auto row for the scope cli,
// a chat session of 200 messages, a checker that allows, and an owner words function that
// reads the last 10 user rows of that session.
func newAutoBenchGate(tb testing.TB) (g *security.Gate, p *benchPrompter, c *autoBenchChecker, home string) {
	tb.Helper()
	g, p, home = newBenchGate(tb)
	ctx := context.Background()
	if err := g.SetMode(ctx, "cli", security.ModeAuto); err != nil {
		tb.Fatal(err)
	}
	if _, err := g.DB.ExecContext(ctx, `INSERT INTO sessions (id, session_key, source, kind) VALUES ('bench', 'cli:bench', 'cli', 'chat')`); err != nil {
		tb.Fatal(err)
	}
	for i := range 200 {
		role := "assistant"
		if i%2 == 0 {
			role = "user"
		}
		text := fmt.Sprintf("message %d: build the project and remove the old build folder", i)
		if _, err := g.DB.ExecContext(ctx, `INSERT INTO messages (session_id, role, content) VALUES ('bench', ?, ?)`, role, text); err != nil {
			tb.Fatal(err)
		}
	}
	c = &autoBenchChecker{}
	g.AutoCheck = c
	g.OwnerWords = func(ctx context.Context, root string) ([]string, int64, error) {
		rows, err := g.DB.QueryContext(ctx, `SELECT id, content FROM messages WHERE session_id = ? AND role = 'user' AND observed = 0 AND member = 0 ORDER BY id DESC LIMIT 10`, root)
		if err != nil {
			return nil, 0, err
		}
		var words []string
		var newest int64
		for rows.Next() {
			var id int64
			var text string
			if err := rows.Scan(&id, &text); err != nil {
				rows.Close()
				return nil, 0, err
			}
			newest = max(newest, id)
			words = append([]string{text}, words...)
		}
		err = rows.Err()
		// The gate writes its log row after this call, and state.db has one connection.
		rows.Close()
		return words, newest, err
	}
	return g, p, c, home
}

// BenchmarkAutoCheck checks one check case of an auto chat in each op: the query of the owner
// words in a session of 200 messages, one call of a checker that allows, and one log row. It
// shows the cost of the gate only, because the checker makes no model call.
func BenchmarkAutoCheck(b *testing.B) {
	g, p, _, home := newAutoBenchGate(b)
	req := autoBenchRequest(autoBenchCommand, filepath.Join(home, "work"))
	ctx := context.Background()
	for b.Loop() {
		if err := g.Check(ctx, req, p); err != nil {
			b.Fatal(err)
		}
	}
}

// TestAutoBenchIsCheckCase checks that the command of BenchmarkAutoCheck is a check case: the
// checker gets one call with the last 10 owner entries, and the owner gets no card.
func TestAutoBenchIsCheckCase(t *testing.T) {
	g, p, c, home := newAutoBenchGate(t)
	ctx := context.Background()
	words, newest, err := g.OwnerWords(ctx, "bench")
	if err != nil || len(words) != 10 || newest != 199 {
		t.Fatalf("owner words: %d entries, newest %d, err %v; want 10 entries and newest 199", len(words), newest, err)
	}
	if !strings.HasPrefix(words[0], "message 180:") || !strings.HasPrefix(words[9], "message 198:") {
		t.Fatalf("want the oldest entry first, got %q ... %q", words[0], words[9])
	}
	req := autoBenchRequest(autoBenchCommand, filepath.Join(home, "work"))
	if err := g.Check(ctx, req, p); err != nil {
		t.Fatalf("%q: %v", autoBenchCommand, err)
	}
	if got := c.n.Load(); got != 1 || p.n != 0 {
		t.Fatalf("want 1 check call and 0 cards, got %d and %d", got, p.n)
	}
	if got := len(c.last.Load().OwnerWords); got != 10 {
		t.Fatalf("the checker got %d owner entries, want 10", got)
	}
}
