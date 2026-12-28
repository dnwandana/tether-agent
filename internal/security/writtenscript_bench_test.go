package security_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

// writtenScript returns a command that writes a script of about size bytes with a
// here-document, runs it, and then has parts more simple commands. No line of the script
// matches a rule.
func writtenScript(size, parts int) string {
	const line = "npm run build -- --mode production --out dist/app\n"
	return "cat > build.sh <<'EOF'\n" + strings.Repeat(line, size/len(line)+1) + "EOF\nbash build.sh" + strings.Repeat("\ntrue", parts)
}

// writtenScripts holds the four commands of the benchmark.
var writtenScripts = []struct {
	name        string
	size, parts int
}{
	{"4KB/1part", 4 << 10, 1},
	{"4KB/100parts", 4 << 10, 100},
	{"25KB/1part", 25 << 10, 1},
	{"25KB/100parts", 25 << 10, 100},
}

// writtenScriptPolicy sets the protected paths of a new home and returns the work folder.
func writtenScriptPolicy(tb testing.TB) string {
	tb.Helper()
	home := tb.TempDir()
	tb.Setenv("HOME", home)
	tb.Cleanup(security.ResetPolicy)
	security.UpdatePolicy(func(p *security.Policy) {
		p.ProtectedPaths = security.ProtectedPaths(filepath.Join(home, ".tether"), home)
	})
	return filepath.Join(home, "work")
}

// BenchmarkClassifyWrittenScript measures Classify for a command that writes a script and runs
// it. The other parts have no argument, so the word limit does not stop them.
func BenchmarkClassifyWrittenScript(b *testing.B) {
	work := writtenScriptPolicy(b)
	for _, c := range writtenScripts {
		cmd := writtenScript(c.size, c.parts)
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				security.Classify(cmd, security.ClassifyOpts{Workdir: work})
			}
		})
	}
}

// TestWrittenScriptBenchCommands checks that the gate reads each command of the benchmark in
// full and that no rule matches it.
func TestWrittenScriptBenchCommands(t *testing.T) {
	work := writtenScriptPolicy(t)
	for _, c := range writtenScripts {
		cmd := writtenScript(c.size, c.parts)
		got := security.Classify(cmd, security.ClassifyOpts{Workdir: work})
		if got.Stage != security.StageSafe || !got.Parsed.Read || len(got.Parsed.Cmds) != 2+c.parts {
			t.Errorf("%s: stage %d, read %v, %d parts", c.name, got.Stage, got.Parsed.Read, len(got.Parsed.Cmds))
		}
		if n := len(cmd); n < c.size || n > security.MaxCommandBytes {
			t.Errorf("%s: %d bytes", c.name, n)
		}
	}
}
