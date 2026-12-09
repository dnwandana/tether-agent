package security_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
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
