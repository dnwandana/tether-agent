package security_test

import (
	"context"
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

// gateBenchCommands holds 8 safe commands, 8 commands with a general dangerous rule, and
// 4 commands with a protected path rule.
var gateBenchCommands = []struct{ cmd, class string }{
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
	{"cp a /home/bench/.ssh/config", "protected"},
	{"cp evil /home/bench/.tether/.env", "protected"},
	{"sed -i s/a/b/ /home/bench/.tether/.env", "protected"},
	{"echo x > /home/bench/.tether/skills/a/SKILL.md", "protected"},
}

func benchRequest(cmd string) security.ApprovalRequest {
	return security.ApprovalRequest{SessionID: "bench", SessionKey: "cli:bench", Kind: "chat", Command: cmd}
}

func newBenchGate(tb testing.TB) (*security.Gate, *benchPrompter) {
	tb.Helper()
	security.UpdatePolicy(func(p *security.Policy) {
		p.ProtectedPaths = []string{
			"/home/bench/.ssh/",
			"/home/bench/.tether/.env",
			"/home/bench/.tether/state.db",
			"/home/bench/.tether/skills/",
		}
	})
	tb.Cleanup(security.ResetPolicy)
	g := &security.Gate{Mode: "manual", CronMode: "deny", Timeout: 5 * time.Second, DB: dbtest.Open(tb)}
	return g, &benchPrompter{}
}

// BenchmarkGateCheck checks 20 commands in each op. Production pays one more fsync for each
// logged decision. This benchmark shows the CPU cost only, because the dbtest default is
// synchronous(OFF).
func BenchmarkGateCheck(b *testing.B) {
	g, p := newBenchGate(b)
	ctx := context.Background()
	for b.Loop() {
		for _, c := range gateBenchCommands {
			if err := g.Check(ctx, benchRequest(c.cmd), p); err != nil {
				b.Fatal(c.cmd, err)
			}
		}
	}
}

// TestGateBenchCommands checks the class of each command of the benchmark, so the
// benchmark measures the three paths of the gate: no rule, a dangerous rule, and a
// protected path rule.
func TestGateBenchCommands(t *testing.T) {
	g, p := newBenchGate(t)
	if len(gateBenchCommands) != 20 {
		t.Fatalf("want 20 commands, got %d", len(gateBenchCommands))
	}
	counts := map[string]int{}
	for _, c := range gateBenchCommands {
		before := p.n
		if err := g.Check(context.Background(), benchRequest(c.cmd), p); err != nil {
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
