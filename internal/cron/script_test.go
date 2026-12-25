package cron

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// script writes body to a new file name in a temporary folder and returns its absolute path.
func script(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStdoutVerbatim(t *testing.T) {
	p := script(t, "a.sh", "echo 'allsaints: 4120/9000'")
	txt, send := ScriptJobMessage(Job{Name: "rl"}, RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: 120 * time.Second}, ""), ScriptLimits{})
	if !send || txt != "allsaints: 4120/9000\n" {
		t.Fatalf("%q", txt)
	}
}

func TestEmptyStdoutSilent(t *testing.T) {
	p := script(t, "q.sh", "true")
	if _, send := ScriptJobMessage(Job{Name: "q"}, RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, ""), ScriptLimits{}); send {
		t.Fatal("empty → nothing sent")
	}
	p = script(t, "ws.sh", "echo '   '")
	if txt, send := ScriptJobMessage(Job{Name: "q"}, RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, ""), ScriptLimits{}); send {
		t.Fatalf("white space only → nothing sent, got %q", txt)
	}
}

func TestFailureAlerts(t *testing.T) {
	p := script(t, "f.sh", "echo boom 1>&2; exit 3")
	txt, send := ScriptJobMessage(Job{Name: "f"}, RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, ""), ScriptLimits{})
	if !send || !strings.HasPrefix(txt, "⚠ Cron job f failed (exit 3)") || !strings.Contains(txt, "boom") {
		t.Fatal(txt)
	}
}

func TestFailureAlertKeepsLast20StderrLines(t *testing.T) {
	p := script(t, "many.sh", "for i in $(seq 1 30); do echo line$i 1>&2; done; exit 1")
	r := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, "")
	txt, send := ScriptJobMessage(Job{Name: "many"}, r, ScriptLimits{})
	if !send || strings.Contains(txt, "line10\n") || !strings.Contains(txt, "line11\n") || !strings.Contains(txt, "line30") {
		t.Fatal(txt)
	}
	if n := strings.Count(r.StderrTail, "\n"); n > 20 {
		t.Fatal("tail has too many lines", n)
	}
}

func TestFailureWithOutputStillAlerts(t *testing.T) {
	p := script(t, "fo.sh", "echo partial; exit 2")
	txt, send := ScriptJobMessage(Job{Name: "fo"}, RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, ""), ScriptLimits{})
	if !send || !strings.HasPrefix(txt, "⚠ Cron job fo failed (exit 2)") || !strings.Contains(txt, "partial") {
		t.Fatal(txt)
	}
}

func TestTimeoutAlerts(t *testing.T) {
	p := script(t, "slow.sh", "sleep 5")
	start := time.Now()
	r := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Second}, "")
	if time.Since(start) > 4*time.Second {
		t.Fatal("timeout did not stop the script", time.Since(start))
	}
	txt, send := ScriptJobMessage(Job{Name: "slow"}, r, ScriptLimits{})
	if !r.TimedOut || !send || !strings.HasPrefix(txt, "⚠ Cron job slow failed (timed out after 1s)") {
		t.Fatal(r, txt)
	}
}

func TestTimeoutKillsProcessGroup(t *testing.T) {
	// The background child keeps stdout open. Only a kill of the whole group ends the run.
	p := script(t, "grp.sh", "sleep 30 &\nsleep 30")
	start := time.Now()
	r := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Second}, "")
	if !r.TimedOut || time.Since(start) > 5*time.Second {
		t.Fatal(r, time.Since(start))
	}
}

func TestPythonByExtension(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	p := script(t, "p.py", "import sys\nprint('py', sys.version_info[0])")
	txt, send := ScriptJobMessage(Job{Name: "py"}, RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, ""), ScriptLimits{})
	if !send || txt != "py 3\n" {
		t.Fatalf("%q", txt)
	}
}

func TestBashExtension(t *testing.T) {
	// The ${BASH_VERSION} variable is set only by bash, not by sh.
	p := script(t, "b.bash", "[ -n \"${BASH_VERSION}\" ] && echo bash")
	if txt, _ := ScriptJobMessage(Job{Name: "b"}, RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, ""), ScriptLimits{}); txt != "bash\n" {
		t.Fatalf("%q", txt)
	}
}

func TestWorkdirIsCwd(t *testing.T) {
	dir := t.TempDir()
	p := script(t, "pwd.sh", "pwd")
	r := RunScriptSpill(ctx, p, dir, nil, ScriptLimits{Timeout: time.Minute}, "")
	want, _ := filepath.EvalSymlinks(dir)
	if got, _ := filepath.EvalSymlinks(strings.TrimSpace(r.Stdout)); got != want {
		t.Fatal(got, want)
	}
	// With no workdir, the script runs in its own folder (Hermes).
	r = RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, "")
	want, _ = filepath.EvalSymlinks(filepath.Dir(p))
	if got, _ := filepath.EvalSymlinks(strings.TrimSpace(r.Stdout)); got != want {
		t.Fatal(got, want)
	}
}

func TestStdoutCappedWithSpill(t *testing.T) {
	spill := t.TempDir()
	p := script(t, "big.sh", "head -c 60000 /dev/zero | tr '\\0' 'x'")
	r := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, spill)
	if r.ExitCode != 0 || len(r.Stdout) > 50000+500 || !strings.Contains(r.Stdout, "chars omitted") {
		t.Fatal(len(r.Stdout), r.ExitCode, r.StderrTail)
	}
	files, _ := os.ReadDir(spill)
	if len(files) != 1 {
		t.Fatal("spill files", len(files))
	}
}

func TestRelativePathUnderScriptsDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.sh"), []byte("true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveScript("x.sh", dir)
	if err != nil || got != filepath.Join(dir, "x.sh") {
		t.Fatal(got, err)
	}
	if got, err := ResolveScript(filepath.Join(dir, "x.sh"), dir); err != nil || got != filepath.Join(dir, "x.sh") {
		t.Fatal("absolute path in the scripts folder", got, err)
	}
	_, err = ResolveScript("missing.sh", dir)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "missing.sh")) {
		t.Fatal(err)
	}
}

func TestScriptOutsideScriptsDirRefused(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "scripts")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "evil.sh")
	if err := os.WriteFile(outside, []byte("true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.sh")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../evil.sh", outside, "link.sh"} {
		if _, err := ResolveScript(p, dir); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Fatal(p, err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveScript("sub", dir); err == nil {
		t.Fatal("a folder is not a script")
	}
}

func TestScriptSymlinkOutsideNamesTarget(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "scripts")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "evil.sh")
	if err := os.WriteFile(outside, []byte("true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.sh")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	target, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ResolveScript("link.sh", dir)
	want := "cron: script " + link + " is a symlink to " + target + ", which is outside the scripts folder " + dir +
		". Put the script file itself in that folder"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %s", err, want)
	}
	// A path that is not a symlink keeps the text of today.
	_, err = ResolveScript("../evil.sh", dir)
	want = "cron: script " + outside + " is outside the scripts folder " + dir + ". Put the script in that folder"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %s", err, want)
	}
	// A symlink to a file in the folder is valid.
	inside := filepath.Join(dir, "real.sh")
	if err := os.WriteFile(inside, []byte("true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, filepath.Join(dir, "ok.sh")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveScript("ok.sh", dir); err != nil {
		t.Fatal("a symlink in the folder must stay valid:", err)
	}
}

func TestEnvHasNoSecrets(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test-not-for-children")
	t.Setenv("TETHER_TEST_PLAIN", "visible")
	p := script(t, "env.sh", "env")
	r := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, "")
	if strings.Contains(r.Stdout, "sk-test-not-for-children") || !strings.Contains(r.Stdout, "TETHER_TEST_PLAIN=visible") {
		t.Fatal(r.Stdout)
	}
	// A caller env replaces the default env.
	r = RunScriptSpill(ctx, p, "", []string{"ONLY=1", "PATH=" + os.Getenv("PATH")}, ScriptLimits{Timeout: time.Minute}, "")
	if !strings.Contains(r.Stdout, "ONLY=1") || strings.Contains(r.Stdout, "TETHER_TEST_PLAIN") {
		t.Fatal(r.Stdout)
	}
}

func TestStartFailureAlerts(t *testing.T) {
	r := RunScriptSpill(ctx, filepath.Join(t.TempDir(), "gone.sh"), "", nil, ScriptLimits{Timeout: time.Minute}, "")
	txt, send := ScriptJobMessage(Job{Name: "gone"}, r, ScriptLimits{})
	if !send || !strings.HasPrefix(txt, "⚠ Cron job gone failed") {
		t.Fatal(r, txt)
	}
}

func TestScriptLimitsCapOutput(t *testing.T) {
	spill := t.TempDir()
	p := script(t, "big.sh", "head -c 5000 /dev/zero | tr '\\0' 'x'")
	r := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute, OutputMaxChars: 1000}, spill)
	if r.ExitCode != 0 || len(r.Stdout) > 1000+500 || !strings.Contains(r.Stdout, "chars omitted") {
		t.Fatal(len(r.Stdout), r.ExitCode, r.StderrTail)
	}
	r = RunScriptSpill(ctx, p, "", nil, ScriptLimits{}, spill)
	if len(r.Stdout) != 5000 {
		t.Fatal("a zero limit keeps 50000 chars:", len(r.Stdout))
	}
}

func TestScriptLimitsStderrTail(t *testing.T) {
	p := script(t, "many.sh", "for i in $(seq 1 30); do echo line$i 1>&2; done; exit 1")
	lim := ScriptLimits{Timeout: time.Minute, StderrTailLines: 5}
	r := RunScriptSpill(ctx, p, "", nil, lim, "")
	if n := strings.Count(r.StderrTail, "\n"); n != 5 || !strings.Contains(r.StderrTail, "line26\n") ||
		strings.Contains(r.StderrTail, "line25\n") {
		t.Fatalf("%d lines: %q", n, r.StderrTail)
	}
	// With no stderr, the alert shows the tail of stdout with the same limit.
	p = script(t, "out.sh", "for i in $(seq 1 30); do echo out$i; done; exit 1")
	txt, send := ScriptJobMessage(Job{Name: "o"}, RunScriptSpill(ctx, p, "", nil, lim, ""), lim)
	if !send || !strings.Contains(txt, "stdout:\nout26\n") || strings.Contains(txt, "out25\n") {
		t.Fatal(txt)
	}
}

func TestLongStdoutSpillNameIsCronSource(t *testing.T) {
	p := script(t, "long.sh", "yes abcdefghij | head -n 500")
	spill := t.TempDir()
	r := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute, OutputMaxChars: 200}, spill)
	files, err := filepath.Glob(filepath.Join(spill, "*.txt"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err, r.Stdout)
	}
	if !strings.HasPrefix(filepath.Base(files[0]), "cron_data_script-") {
		t.Fatalf("the spill file name has no source: %s", files[0])
	}
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestScriptHashAndLastLine(t *testing.T) {
	p := script(t, "h.sh", `printf 'a\n  last line  \n\n'`)
	r := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, "")
	if r.RawSHA256 != sha("a\n  last line  \n\n") || r.LastLine != "last line" {
		t.Fatalf("%+v", r)
	}
	p = script(t, "e.sh", "true")
	r = RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, "")
	if r.RawSHA256 != sha("") || r.LastLine != "" {
		t.Fatalf("%+v", r)
	}
}

// The cut marker names a new spill file on each run. The hash and the last line use the stdout
// before the cut, so they do not change.
func TestScriptHashIgnoresCutMarker(t *testing.T) {
	p := script(t, "big.sh", "seq 1 5000")
	lim := ScriptLimits{Timeout: time.Minute, OutputMaxChars: 1000}
	spill := t.TempDir()
	r1 := RunScriptSpill(ctx, p, "", nil, lim, spill)
	r2 := RunScriptSpill(ctx, p, "", nil, lim, spill)
	if r1.Stdout == r2.Stdout {
		t.Fatal("each cut must name its own spill file")
	}
	want, _ := exec.Command("seq", "1", "5000").Output()
	if r1.RawSHA256 != sha(string(want)) || r1.RawSHA256 != r2.RawSHA256 || r1.LastLine != "5000" {
		t.Fatalf("%q %q %q", r1.RawSHA256, r2.RawSHA256, r1.LastLine)
	}
}

func TestHashScript(t *testing.T) {
	p := script(t, "h.sh", "echo hi") // the helper adds a line break
	sum := sha256.Sum256([]byte("echo hi\n"))
	if got, err := HashScript(p); err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatal(got, err)
	}
	if _, err := HashScript(filepath.Join(t.TempDir(), "missing.sh")); err == nil {
		t.Fatal("a file that does not exist must give an error")
	}
}

func TestScriptGetsTheStopScore(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the score is in /proc")
	}
	// The sleep gives the runner time to write the score before cat starts.
	p := script(t, "score.sh", "sleep 0.2\ncat /proc/self/oom_score_adj")
	res := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, "")
	if res.ExitCode != 0 || res.Stdout != "1000\n" {
		t.Fatalf("exit %d, score %q, want 1000", res.ExitCode, res.Stdout)
	}
}

// A script can end before the runner writes its score. The result stays the same.
func TestFastScriptKeepsItsResult(t *testing.T) {
	p := script(t, "fast.sh", "true")
	for range 20 {
		res := RunScriptSpill(ctx, p, "", nil, ScriptLimits{Timeout: time.Minute}, "")
		if res.ExitCode != 0 || res.Stdout != "" || res.StderrTail != "" {
			t.Fatalf("%+v", res)
		}
	}
}
