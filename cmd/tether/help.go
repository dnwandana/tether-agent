package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/gateway"
)

// cmdHelp is the help of one command. It is the one source of the help text.
type cmdHelp struct {
	// Name is the command name, for example "chat".
	Name string
	// Group is the heading of the command in the main help.
	Group string
	// Summary is the one line of the command in the main help.
	Summary string
	// Usage is the usage line. It follows "usage: ".
	Usage string
	// Body is the text after the usage line, from the description to the examples.
	Body string
}

// chatCommandsMarker is the line in the chat help that chatCommandsHelp replaces.
const chatCommandsMarker = "{{chat-commands}}\n"

// commandHelps holds the help of each command, in the order of the main help. The hidden
// command gen-tools-doc is not in it.
var commandHelps = []cmdHelp{
	{
		Name:    "setup",
		Group:   "Start here",
		Summary: "Run the setup wizard: provider, Telegram, host programs, systemd.",
		Usage:   "tether setup [flags]",
		Body: `Run the interactive setup in five steps:
  1. The provider, from a list of presets.
  2. An optional list of fallback providers.
  3. An optional Telegram bot, with the owner pairing.
  4. The host programs.
  5. The systemd unit.

A second run shows the current values as the defaults. Before the setup changes
config.yaml or .env, it saves a .bak copy.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.
  --system             Write a system unit to /etc/systemd/system, not a user
                       unit. This needs root. Under sudo, the data folder and
                       its files belong to the user who called sudo.
  --allow-root         Let the unit run the gateway as root. Without it, setup
                       stops when the unit would run the gateway as root.

Examples:
  tether setup
  sudo tether setup --system
`,
	},
	{
		Name:    "doctor",
		Group:   "Start here",
		Summary: "Check the install. Each line shows ✓, ⚠, or ✗ and the next action.",
		Usage:   "tether doctor [flags]",
		Body: `Check the install. The checks are the config, .env, the providers, Telegram,
the dashboard, state.db, the copies of state.db, the cron jobs, the last stop,
the secrets, the data folder, the memory, the checkpoints, the provider of the
last answer, the host programs, the systemd unit, the MCP servers, the ACP
agents, the free disk space, and the newest release. Each line shows ✓, ⚠, or
✗ and the next action. The exit code is 1 when a check fails. A running gateway
does not stop the checks.

With --issues, doctor runs no check. It shows the repeated tool failures, the
stopped turns, and the turns over $5 of the last days, the most important
first. It reads state.db only, also while the gateway runs. The exit code is
then always 0.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.
  --issues             Show the failure report, not the checks.
  --days N             --issues only: the number of days, 1 to 90. The default
                       is 7.

Examples:
  tether doctor
  tether doctor --issues --days 30
`,
	},
	{
		Name:    "chat",
		Group:   "Run the agent",
		Summary: "Start the interactive chat in this terminal.",
		Usage:   "tether chat [flags]",
		Body: `Start the interactive chat in this terminal. Type /exit or press Ctrl-D to stop.
Ctrl-C stops the running turn and pauses an active goal. At the prompt, Ctrl-C
ends the chat. A chat can run next to the gateway.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.
  --log-stderr         Write the logs to stderr instead of logs/tether.log.
  --log-level LEVEL    debug, info, warn, or error. The default is log.level.

Commands in the chat:
{{chat-commands}}

Examples:
  tether chat
  tether chat --log-stderr --log-level debug
`,
	},
	{
		Name:    "gateway",
		Group:   "Run the agent",
		Summary: "Run the Telegram channel and the cron scheduler.",
		Usage:   "tether gateway [flags]",
		Body: `Run the Telegram channel and the cron scheduler until SIGINT or SIGTERM. Only
one gateway can run for a data folder. A chat can run next to it.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.
  --log-stderr         Write the logs to stderr instead of logs/tether.log.
                       Use it under systemd.
  --log-level LEVEL    debug, info, warn, or error. The default is log.level.

Environment:
  TETHER_PPROF         A loopback address, for example 127.0.0.1:6060. The
                       gateway serves net/http/pprof on it.

Run it as a systemd user service (Linux):
  systemctl --user daemon-reload
  systemctl --user enable --now tether
  loginctl enable-linger $USER

Examples:
  tether gateway
  tether gateway --log-stderr --log-level debug
`,
	},
	{
		Name:    "sessions",
		Group:   "Manage data",
		Summary: "List the sessions, export one as JSONL, or trace one turn.",
		Usage:   "tether sessions <command> [flags]",
		Body: `Show the stored sessions, export one, or trace one turn. The command opens only
state.db.

Commands:
  list                 Show the 50 newest sessions.
  export <id>          Write the messages of a session as JSONL.
  trace <id>           Show the time, the cost, and each call of a finished
                       turn of a session.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.
  --out FILE           export only: the output file. The default is
                       <data dir>/exports/<id>.jsonl.
  --turn N             trace only: the turn to show, counted back from the last
                       finished turn. The default is 1.

Examples:
  tether sessions list
  tether sessions export 0199e2f6a1b2c4f9a1d --out chat.jsonl
  tether sessions trace 0199e2f6a1b2c4f9a1d --turn 2
`,
	},
	{
		Name:    "skills",
		Group:   "Manage data",
		Summary: "List, install, check, update, uninstall, and archive skills, and undo a skill change.",
		Usage:   "tether skills <command> [flags]",
		Body: `Show the skills, install a public skill, or restore the bootstrap skills that
come in the binary. The install scans the skill with the skill guard and asks
you to confirm. Read the files of a skill before you use it.

Commands:
  list                 Show each skill with its source: local, installed,
                       external, or builtin.
  list --available [WORD]
                       Show the skills in the index of the binary. A word
                       filters by name and description.
  install <source>     Fetch one skill, scan it, and put it into skills/.
  uninstall <name>     Remove an installed skill and its lockfile entry.
  check [name]         Compare the installed skills with their sources. It
                       changes nothing.
  update [name...]     Install the new version of the skills. With no name,
                       update each skill that check reports.
  reset [name]         Restore a bootstrap skill from the binary. With no name,
                       restore all of them.
  stale                Show the skills that the curator can archive, with
                       their last activity and their state.
  keep <name>          Mark a skill as kept. The curator never archives it.
  unkeep <name>        Remove the keep mark of a skill.
  restore <name>       Move an archived skill back to its folder.
  archived             Show the archived skills.
  log [name]           Show the last 10 skill copies with their copy ids.
  undo <copy id>       Undo one skill change from its copy.
  curate               Run the skill curator now, also when it is not due.

Exit codes of check:
  0 = nothing to do · 1 = an update is available · 2 = no skill could be checked

Sources of install:
  ./my-skills          A local folder. It starts with ., /, or ~.
  https://gitlab.com/org/repo
                       A git URL, or git@host:owner/repo.git.
  https://github.com/<owner>/<repo>/tree/<ref>/<path>
                       A GitHub tree URL: the repo, the ref, and the folder.
  openai/skills        A GitHub repo as owner/repo.
  jupyter-notebook     A skill name from the index.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.
  --skill NAME         install only: select the skill with this name when the
                       source has more than one skill.
  --ref REF            install only: a branch, a tag, or a full commit SHA. The
                       default is the default branch of the remote.
  --yes                install, uninstall, and update: confirm with no prompt.
                       It is necessary when stdin is not a terminal. It never
                       passes a guard block.
  --force              install: install a listed skill again. update: replace
                       a skill that the agent changed, after a backup to
                       skills/.hub/backup/. install and update: pass a caution
                       verdict on a community source. It never passes a
                       dangerous verdict.
  --available          list only: show the index of the binary.

Examples:
  tether skills list
  tether skills list --available pdf
  tether skills install pdf
  tether skills install openai/skills --skill playwright
  tether skills install ./my-skills --yes
  tether skills check
  tether skills update pdf
  tether skills uninstall pdf
  tether skills reset tether-memory
  tether skills stale
  tether skills restore graphkb-lightrag
`,
	},
	{
		Name:    "pairing",
		Group:   "Manage data",
		Summary: "Approve or revoke the Telegram users.",
		Usage:   "tether pairing <command> [flags]",
		Body: `Control who can talk to the bot. A new user sends a message to the bot and gets
a pairing code. You approve the code here. The default platform is telegram.

Commands:
  list [platform]              Show the pending requests and the approved users.
  approve [platform] <code>    Approve a pairing code.
  revoke [platform] <user id>  Remove the access of a user.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.

Examples:
  tether pairing list
  tether pairing approve K7Q2MXRP
  tether pairing revoke 123456789
`,
	},
	{
		Name:    "dashboard",
		Group:   "Manage data",
		Summary: "Make a sign-in link for the web dashboard, or end its sessions.",
		Usage:   "tether dashboard <command> [flags]",
		Body: `Sign in a device to the web dashboard of the gateway, and control the
signed-in devices. Run these commands in a terminal on the host. The agent
cannot run them.

Commands:
  link          Print a sign-in link with a one-time code. The code expires
                in 5 minutes. Use it when no signed-in device can approve a
                new device.
  devices       Show the signed-in devices.
  signout-all   End the session of each device.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.

Examples:
  tether dashboard link
  tether dashboard devices
  tether dashboard signout-all
`,
	},
	{
		Name:    "usage",
		Group:   "Manage data",
		Summary: "Show the calls, the tokens, and the cost of each model.",
		Usage:   "tether usage [today|7d|30d|all] [flags]",
		Body: `Show the calls, the tokens, the cached tokens, the cache writes, the cache hit
rate, the speed, and the cost of each model, for all chats. The default range
is today. The range all shows all the stored usage. The cost comes from the
stored price of each call.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.

Examples:
  tether usage
  tether usage 7d
  tether usage all
`,
	},
	{
		Name:    "backup",
		Group:   "Manage data",
		Summary: "Save the state to one archive, without the secrets.",
		Usage:   "tether backup [flags]",
		Body: `Save state.db, the memory, the skills, the scripts, and config.yaml to one
.tar.gz archive. The command runs while the gateway runs. The archive never
holds .env. A literal key in config.yaml becomes a ${NAME} reference, and the
known secret values of 8 or more characters are masked. The archive holds
your messages, so keep it private.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.
  --out PATH           Write the archive to PATH. "-" writes it to stdout.
                       The default is <data dir>/backups/.

Examples:
  tether backup
  tether backup --out - | ssh nas 'cat > tether.tar.gz'
`,
	},
	{
		Name:    "restore",
		Group:   "Manage data",
		Summary: "Put an archive from tether backup back into the data folder.",
		Usage:   "tether restore [flags] FILE",
		Body: `Put an archive from tether backup back into the data folder. The command
checks the whole archive first. It moves the current data to
<data dir>/pre-restore-<time>/, so you can undo the restore by hand. Stop the
gateway and close tether chat first. FILE "-" reads the archive from stdin and
needs --yes.

Flags:
  --data-dir DIR       The data folder. The default is TETHER_HOME, then
                       ~/.tether.
  --yes                Do not ask for the confirmation.

Examples:
  tether restore ~/tether-backup-20261028-174210.tar.gz
  ssh vps tether backup --out - | tether restore --yes -
`,
	},
	{
		Name:    "update",
		Group:   "Maintain",
		Summary: "Replace this binary with the newest release from GitHub.",
		Usage:   "tether update [flags]",
		Body: `Replace this binary with the newest release from GitHub. The command downloads
the archive for this platform, checks its SHA-256 against checksums.txt, runs
the new binary once, and then replaces the old file in one step. It keeps the
old file as tether.prev. A running gateway keeps the old version until you
restart it. On a terminal, the command asks if it should restart the running
gateway with systemctl.

Under systemd, a new release that fails 3 starts goes back to tether.prev, and
Telegram tells you. The update then skips that release until you install it
with --tag.

Flags:
  --check              Report a newer release. Do not download.
  --tag vX.Y.Z         Install this release instead of the newest one.
  --force              Install also when the version is the same or a dev build.
  --rollback           Put tether.prev back. Keep this binary as tether.failed.
  --restart            Restart the running gateway with no question.
  --no-restart         Do not restart the gateway. Print the restart command.
  --data-dir DIR       The data folder of the gateway and of the update files.

Examples:
  tether update --check
  tether update
  tether update --tag v0.3.0 --force
  tether update --rollback
  sudo tether update            # when the binary is in /usr/local/bin
`,
	},
	{
		Name:    "version",
		Group:   "Maintain",
		Summary: "Print the version.",
		Usage:   "tether version",
		Body: `Print the version of this binary.

Examples:
  tether version
`,
	},
	{
		Name:    "help",
		Group:   "Maintain",
		Summary: "Print this help, or the help of one command.",
		Usage:   "tether help [command]",
		Body: `Print the main help, or the help of one command.

Examples:
  tether help
  tether help update
`,
	},
}

// findHelp returns the help of the command name.
func findHelp(name string) (cmdHelp, bool) {
	for _, h := range commandHelps {
		if h.Name == name {
			return h, true
		}
	}
	return cmdHelp{}, false
}

// mainHelpHead is the start of the main help, before the command groups.
const mainHelpHead = `Tether Agent: a personal AI agent

Usage:
  tether <command> [flags]

`

// mainHelpTail is the end of the main help, after the command groups. The %s is the data
// folder.
const mainHelpTail = `Flags for most commands:
  --data-dir DIR    The data folder. The default is TETHER_HOME, then ~/.tether.

Data folder (%s):
  config.yaml       The settings. See docs/CONFIG.md.
  .env              The API keys and the bot token.
  state.db          The sessions, the messages, and the usage.
  logs/tether.log   The log of chat and gateway.
  backups/          The archives of tether backup.

Environment:
  TETHER_HOME       The data folder, when --data-dir is not set.
  TETHER_PPROF      A loopback address for net/http/pprof in the gateway.

Run "tether help <command>" or "tether <command> --help" for the flags
of a command.
Docs: https://github.com/dnwandana/tether-agent
`

// mainHelp returns the main help. dataDir is the resolved data folder.
func mainHelp(dataDir string) string {
	var b strings.Builder
	b.WriteString(mainHelpHead)
	group := ""
	for _, h := range commandHelps {
		if h.Group != group {
			if group != "" {
				b.WriteString("\n")
			}
			group = h.Group
			b.WriteString(group)
			b.WriteString(":\n")
		}
		writeSummary(&b, h.Name, h.Summary)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, mainHelpTail, dataDir)
	return b.String()
}

// writeSummary writes the line of one command in the main help. A summary
// that is too long for chatHelpWidth wraps under the summary column.
func writeSummary(b *strings.Builder, name, summary string) {
	const indent = 14 // two spaces and the name column of 12
	line := fmt.Sprintf("  %-12s", name)
	for i, word := range strings.Fields(summary) {
		if i > 0 && utf8.RuneCountInString(line)+1+utf8.RuneCountInString(word) > chatHelpWidth {
			b.WriteString(line)
			b.WriteByte('\n')
			line = strings.Repeat(" ", indent) + word
			continue
		}
		if i > 0 {
			line += " "
		}
		line += word
	}
	b.WriteString(line)
	b.WriteByte('\n')
}

// commandHelp returns the help of the command name. The chat help gets the commands of
// gateway.Commands() in place of chatCommandsMarker.
func commandHelp(name string) string {
	h, ok := findHelp(name)
	if !ok {
		return ""
	}
	body := h.Body
	// Only the chat help has the marker. Build the chat lines only for it.
	if before, after, ok := strings.Cut(body, chatCommandsMarker); ok {
		body = before + chatCommandsHelp(gateway.Commands()) + after
	}
	return "usage: " + h.Usage + "\n\n" + body
}

// usageError prints the three bad-usage lines of the command name and returns 2.
func usageError(stderr io.Writer, name, reason string) int {
	usage := ""
	if h, ok := findHelp(name); ok {
		usage = h.Usage
	}
	fmt.Fprintf(stderr, "%s: %s\nusage: %s\nRun \"tether %s help\" for the details.\n", name, reason, usage, name)
	return 2
}

// parseCommand parses the flags and the positional arguments of the command fl.Name(),
// in any order. When ok is false, the caller returns code at once. A request for help
// prints the command help to stdout with code 0. A bad flag prints the bad-usage lines to
// stderr with code 2.
func parseCommand(fl *flag.FlagSet, args []string, stdout, stderr io.Writer) (rest []string, code int, ok bool) {
	// The flag package must not print its own error text or its own usage.
	fl.SetOutput(io.Discard)
	fl.Usage = func() {}
	rest, err := parseInterleaved(fl, args)
	if err == nil {
		return rest, 0, true
	}
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, commandHelp(fl.Name()))
		return nil, 0, false
	}
	return nil, usageError(stderr, fl.Name(), flagReason(err)), false
}

// flagReason turns a parse error of the flag package into a bad-usage reason.
func flagReason(err error) string {
	msg := err.Error()
	if name, ok := strings.CutPrefix(msg, "flag provided but not defined: -"); ok {
		return "unknown flag --" + name
	}
	if name, ok := strings.CutPrefix(msg, "flag needs an argument: -"); ok {
		return "flag --" + name + " needs a value"
	}
	return msg
}

// The layout of the lines in "Commands in the chat".
const (
	chatHelpWidth  = 80 // the maximum line width, in runes
	chatHelpLeft   = 18 // the width of the left column
	chatHelpIndent = 20 // the indent of a wrapped line
)

// chatCommandsHelp returns the lines of the section "Commands in the chat". The lines come
// from the command table, so the help and the chat cannot disagree. /exit and /quit are not
// in the table, because the CLI handles them itself.
func chatCommandsHelp(cmds map[string]gateway.Command) string {
	names := make([]string, 0, len(cmds))
	for n := range cmds {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		help := cmds[name].Help
		if i := strings.Index(help, ". "); i >= 0 {
			help = help[:i]
		}
		left, right := "/"+name, help
		marker := ": /" + name
		if i := strings.Index(help, marker); i >= 0 {
			args := strings.TrimSpace(help[i+len(marker):])
			left, right = "/"+name+" "+args, help[:i]
			if utf8.RuneCountInString(left) > chatHelpLeft-2 {
				left, right = "/"+name+" ...", help[:i]+": "+args
			}
		}
		writeColumns(&b, left, right)
	}
	writeColumns(&b, "/exit, /quit", "End the chat")
	return b.String()
}

// writeColumns writes one line of the chat commands. It wraps the right column at
// chatHelpWidth.
func writeColumns(b *strings.Builder, left, right string) {
	width := max(chatHelpLeft, utf8.RuneCountInString(left)+2)
	line := "  " + left + strings.Repeat(" ", width-utf8.RuneCountInString(left))
	start := true
	for _, word := range strings.Fields(right) {
		switch {
		case start:
			line += word
			start = false
		case utf8.RuneCountInString(line)+1+utf8.RuneCountInString(word) > chatHelpWidth:
			b.WriteString(line)
			b.WriteByte('\n')
			line = strings.Repeat(" ", chatHelpIndent) + word
		default:
			line += " " + word
		}
	}
	b.WriteString(strings.TrimRight(line, " "))
	b.WriteByte('\n')
}

// suggestCommand returns the command name that is nearest to input, at a Levenshtein
// distance of 2 or less. On a tie, the first name in alphabetical order wins. It returns ""
// when no name is close.
func suggestCommand(input string) string {
	names := make([]string, 0, len(commandHelps))
	for _, h := range commandHelps {
		names = append(names, h.Name)
	}
	sort.Strings(names)
	best, bestDist := "", 3
	for _, n := range names {
		if d := editDistance(input, n); d < bestDist {
			best, bestDist = n, d
		}
	}
	return best
}

// editDistance returns the Levenshtein distance between a and b, counted in runes.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

// helpPointer is the last line of the output for an unknown command.
const helpPointer = `Run "tether help" for the commands.`

// isHelpWord reports whether arg asks for help.
func isHelpWord(arg string) bool {
	switch arg {
	case "help", "-h", "-help", "--help":
		return true
	}
	return false
}

// runHelp prints the main help, or the help of the one command in args, and returns the
// exit code.
func runHelp(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		fmt.Fprint(stdout, mainHelp(dataDir("")))
		return 0
	case len(args) > 1:
		return usageError(stderr, "help", "unexpected argument: "+args[1])
	}
	if _, ok := findHelp(args[0]); !ok {
		fmt.Fprintf(stderr, "help: unknown command: %s\n%s\n", args[0], helpPointer)
		return 2
	}
	fmt.Fprint(stdout, commandHelp(args[0]))
	return 0
}
