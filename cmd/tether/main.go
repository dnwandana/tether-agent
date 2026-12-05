// Command tether is a personal AI agent for the CLI, Telegram, and cron.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/dashboard"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/setup"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	code := run(os.Args[1:], os.Stdout, os.Stderr)
	if code == exitExecRestart {
		// execSelf returns only when the exec fails.
		err := execSelf()
		fmt.Fprintf(os.Stderr, "gateway: cannot start the gateway again: %v. Start it again by hand.\n", err)
		code = 1
	}
	os.Exit(code)
}

// exitServiceRestart is the exit code of a restart under systemd. The unit lists it in
// RestartForceExitStatus and SuccessExitStatus (EX_TEMPFAIL, as in Hermes).
const exitServiceRestart = 75

// exitExecRestart is the value that run returns when the gateway must start itself again
// without a service manager. Only main acts on it.
const exitExecRestart = -75

// restartExitCode returns the exit code for a stop reason. A plain signal exits with 0.
// A reload or a restart exits with 75 under systemd (INVOCATION_ID is set). Else it asks
// main to exec the binary again.
func restartExitCode(reason string, getenv func(string) string) int {
	if reason != "reload" && reason != "restart" {
		return 0
	}
	if getenv("INVOCATION_ID") != "" {
		return exitServiceRestart
	}
	return exitExecRestart
}

// execSelf replaces the process with a new copy of the same binary. It returns only on
// failure. Hermes starts a detached copy here, and an exec is the simple form in Go. The
// lock file has close-on-exec, and runGateway already released it.
func execSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(exe, os.Args, os.Environ())
}

// run executes the subcommand in args and returns the process exit code. Bare tether prints
// the main help. It does not call os.Exit, so tests can call it.
func run(args []string, stdout, stderr io.Writer) int {
	// Each provider call names Tether Agent and its version. OpenCode Go asks each client to
	// send its own user agent. The updater sends the same string.
	provider.SetUserAgent("tether-agent/" + version)
	// "tether help" goes to runHelp in the switch, because "tether help X" needs it.
	if len(args) == 0 || args[0] == "-h" || args[0] == "-help" || args[0] == "--help" {
		fmt.Fprint(stdout, mainHelp(dataDir("")))
		return 0
	}
	if strings.HasPrefix(args[0], "-") {
		fmt.Fprintf(stderr, "tether: a command is needed\n%s\n", helpPointer)
		return 2
	}
	// The word help counts only directly after the command name. So "tether skills reset
	// help" still resets a skill with the name help.
	if len(args) >= 2 && isHelpWord(args[1]) {
		if _, ok := findHelp(args[0]); ok {
			fmt.Fprint(stdout, commandHelp(args[0]))
			return 0
		}
	}
	switch args[0] {
	case "chat":
		return runChat(args[1:], stdout, stderr)
	case "gateway":
		return runGateway(args[1:], stdout, stderr)
	case "version":
		return runVersion(args[1:], stdout, stderr)
	case "skills":
		return runSkills(args[1:], stdout, stderr)
	case "sessions":
		return runSessions(args[1:], stdout, stderr)
	case "pairing":
		return runPairing(args[1:], stdout, stderr)
	case "dashboard":
		return runDashboard(args[1:], stdout, stderr)
	case "usage":
		return runUsage(args[1:], stdout, stderr)
	case "backup":
		return runBackup(args[1:], stdout, stderr)
	case "restore":
		return runRestore(args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(args[1:], stdout, stderr)
	case "setup":
		return runSetup(args[1:], stdout, stderr)
	case "update":
		return runUpdate(args[1:], stdout, stderr)
	case "help":
		return runHelp(args[1:], stdout, stderr)
	case "gen-tools-doc":
		// A hidden command for the developers. It does not show in the help text.
		return runGenToolsDoc(args[1:], stdout, stderr)
	case "gen-dashboard-types":
		// A hidden command for the developers. It does not show in the help text.
		return runGenDashboardTypes(args[1:], stdout, stderr)
	case "gen-dashboard-hash":
		// A hidden command for make web. It does not show in the help text.
		return runGenDashboardHash(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command: %s\n", args[0])
		if s := suggestCommand(args[0]); s != "" {
			fmt.Fprintf(stderr, "Did you mean %q? ", s)
		}
		fmt.Fprintln(stderr, helpPointer)
		return 2
	}
}

// runVersion prints the version of this binary and returns the exit code. It takes no flag
// and no argument.
func runVersion(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("version", flag.ContinueOnError)
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) > 0 {
		return usageError(stderr, "version", "unexpected argument: "+rest[0])
	}
	fmt.Fprintf(stdout, "tether %s\n", version)
	return 0
}

// stdin is the input of the chat. Tests replace it.
var stdin io.Reader = os.Stdin

// notifyContext is signal.NotifyContext. Tests replace it.
var notifyContext = signal.NotifyContext

// telegramBaseURL replaces the Bot API root of the gateway. Tests set it.
var telegramBaseURL = ""

// doctorReleaseAPI replaces the GitHub API base of the doctor release check. Tests set it.
var doctorReleaseAPI = ""

// dataDir returns the data folder. The --data-dir flag wins, then
// TETHER_HOME, then ~/.tether.
func dataDir(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if env := os.Getenv("TETHER_HOME"); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".tether"
	}
	return filepath.Join(home, ".tether")
}

// skillsConfig loads the config of the data folder dir for the skills
// commands. On an error it returns the default config and the error.
func skillsConfig(dir string) (config.Config, error) {
	dotenv, err := security.LoadDotEnv(filepath.Join(dir, ".env"))
	if err != nil {
		return config.Default(), err
	}
	loaded, err := config.Load(filepath.Join(dir, "config.yaml"), security.EnvLookup(dotenv))
	if err != nil {
		return config.Default(), err
	}
	return *loaded, nil
}

// stdioIsTerminal is true when stdin and stdout are terminals. Tests replace it.
var stdioIsTerminal = func() bool {
	return setup.IsTerminal(int(os.Stdin.Fd())) && setup.IsTerminal(int(os.Stdout.Fd()))
}

// termPrompter asks the skills questions on the terminal. It reads the
// answers from r and prints the questions to out. When ctx ends, a question
// that waits for an answer returns ctx.Err(), so an interrupt at the prompt
// stops the command.
type termPrompter struct {
	ctx context.Context
	r   *bufio.Reader
	out io.Writer
}

// Terminal returns true when stdin and stdout are terminals.
func (p *termPrompter) Terminal() bool { return stdioIsTerminal() }

// Confirm prints the question with " [y/N] " and returns true only for the
// answer y or yes. An end of input is a no.
func (p *termPrompter) Confirm(question string) (bool, error) {
	fmt.Fprint(p.out, question+" [y/N] ")
	line, err := p.readLine()
	if err != nil {
		return false, err
	}
	answer := strings.ToLower(line)
	return answer == "y" || answer == "yes", nil
}

// ConfirmYes prints the question with " [Y/n] " and returns true for an empty answer, y, or
// yes, and false for n or no. Another answer asks again. An end of input or an interrupt is
// a no.
func (p *termPrompter) ConfirmYes(question string) (bool, error) {
	type result struct {
		line string
		err  error
	}
	ctx := p.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		fmt.Fprint(p.out, question+" [Y/n] ")
		// The read runs apart, like readLine, because a terminal read does not see ctx.
		// readLine is not used here: it gives "" at an end of input, and "" is a yes here.
		done := make(chan result, 1)
		go func() {
			line, err := p.r.ReadString('\n')
			done <- result{line, err}
		}()
		var line string
		var err error
		select {
		case <-ctx.Done():
			fmt.Fprintln(p.out)
			return false, nil
		case r := <-done:
			line, err = r.line, r.err
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if err != nil && strings.TrimSpace(line) == "" {
			return false, nil
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "", "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		if err != nil {
			return false, nil
		}
	}
}

// Ask prints the question and returns the trimmed answer.
func (p *termPrompter) Ask(question string) (string, error) {
	fmt.Fprint(p.out, question+" ")
	return p.readLine()
}

// readLine returns the next line without the spaces at its ends. An end of
// input gives the text before it and no error.
func (p *termPrompter) readLine() (string, error) {
	type result struct {
		line string
		err  error
	}
	// A read from the terminal does not see the context, so it runs apart.
	// After an interrupt the command returns, so the read that still waits
	// does no harm.
	done := make(chan result, 1)
	go func() {
		line, err := p.r.ReadString('\n')
		done <- result{line, err}
	}()
	ctx := p.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		fmt.Fprintln(p.out)
		return "", ctx.Err()
	case r := <-done:
		if r.err != nil && !errors.Is(r.err, io.EOF) {
			return "", r.err
		}
		return strings.TrimSpace(r.line), nil
	}
}

// parseInterleaved parses the flags of fl in args and returns the other arguments in order.
// Unlike fl.Parse, it also accepts flags after the first positional argument.
func parseInterleaved(fl *flag.FlagSet, args []string) ([]string, error) {
	var rest []string
	for {
		if err := fl.Parse(args); err != nil {
			return nil, err
		}
		args = fl.Args()
		if len(args) == 0 {
			return rest, nil
		}
		rest = append(rest, args[0])
		args = args[1:]
	}
}

// defaultPairPlatform is the platform of approve and revoke when the command gives none.
const defaultPairPlatform = "telegram"

// runGenToolsDoc writes docs/TOOLS.md to stdout. The registry has every built-in tool,
// also when Chrome, python3, or the media programs are not on this host. It has no MCP
// tools. Run: go run ./cmd/tether gen-tools-doc > docs/TOOLS.md
func runGenToolsDoc(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: tether gen-tools-doc > docs/TOOLS.md")
		return 2
	}
	r, done, err := setup.ToolsDocRegistry(context.Background())
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer done()
	if _, err := io.WriteString(stdout, tools.GenerateMarkdown(r)); err != nil {
		fmt.Fprintf(stderr, "gen-tools-doc: %v\n", err)
		return 1
	}
	return 0
}

// runGenDashboardTypes writes web/src/api/types.gen.ts from the API structs of the dashboard.
// Run: go run ./cmd/tether gen-dashboard-types
func runGenDashboardTypes(args []string, _, stderr io.Writer) int {
	const name = "gen-dashboard-types"
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: tether "+name)
		return 2
	}
	if !inRepoRoot(name, stderr) {
		return 1
	}
	return writeGenFile(name, filepath.Join("web", "src", "api", "types.gen.ts"), dashboard.GenerateTypes(), stderr)
}

// runGenDashboardHash writes internal/dashboard/dist/.source-hash. make web runs it.
func runGenDashboardHash(args []string, _, stderr io.Writer) int {
	const name = "gen-dashboard-hash"
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: tether "+name)
		return 2
	}
	if !inRepoRoot(name, stderr) {
		return 1
	}
	h, err := dashboard.SourceHash(".")
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	return writeGenFile(name, filepath.Join("internal", "dashboard", "dist", ".source-hash"), h+"\n", stderr)
}

// writeGenFile makes the parent folder of path and writes text to it.
func writeGenFile(name, path, text string, stderr io.Writer) int {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

// inRepoRoot reports whether the current folder is the root of the tether-agent module. It
// writes "<name>: run this command in the repository root." to stderr when it is not.
func inRepoRoot(name string, stderr io.Writer) bool {
	data, err := os.ReadFile("go.mod")
	first, _, _ := strings.Cut(string(data), "\n")
	if err != nil || strings.TrimSpace(first) != "module github.com/dnwandana/tether-agent" {
		fmt.Fprintf(stderr, "%s: run this command in the repository root.\n", name)
		return false
	}
	return true
}
