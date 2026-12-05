package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/learn"
	"github.com/dnwandana/tether-agent/internal/skills"
)

// skillsCommandFlags names the flags that each skills command uses, in
// addition to --data-dir. A command that is not in the map is unknown.
var skillsCommandFlags = map[string][]string{
	"install":   {"skill", "ref", "yes", "force"},
	"list":      {"available"},
	"reset":     {},
	"uninstall": {"yes"},
	"check":     {},
	"update":    {"yes", "force"},
	"stale":     {},
	"keep":      {},
	"unkeep":    {},
	"restore":   {},
	"archived":  {},
	"log":       {},
	"undo":      {},
	"curate":    {},
}

// skillsFlagCheck returns false and prints the bad-usage lines when a flag
// is set that the skills command cmd does not use.
func skillsFlagCheck(fl *flag.FlagSet, cmd string, stderr io.Writer) (code int, ok bool) {
	allowed := map[string]bool{"data-dir": true}
	for _, name := range skillsCommandFlags[cmd] {
		allowed[name] = true
	}
	var bad string
	fl.Visit(func(f *flag.Flag) {
		if bad == "" && !allowed[f.Name] {
			bad = f.Name
		}
	})
	if bad != "" {
		return usageError(stderr, "skills", "flag --"+bad+" is not used by skills "+cmd), false
	}
	return 0, true
}

// runSkills runs the skills subcommand and returns the exit code.
func runSkills(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("skills", flag.ContinueOnError)
	dataFlag := fl.String("data-dir", "", "data folder (default: TETHER_HOME, then ~/.tether)")
	skillFlag := fl.String("skill", "", "install: the skill to select by its frontmatter name")
	refFlag := fl.String("ref", "", "install: a branch, a tag, or a full commit SHA")
	yesFlag := fl.Bool("yes", false, "confirm with no prompt")
	forceFlag := fl.Bool("force", false, "accept the risk of a caution verdict or a new install")
	availableFlag := fl.Bool("available", false, "list: show the curated index")
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) == 0 {
		return usageError(stderr, "skills", "a command is needed: list, install, check, update, uninstall, reset, stale, keep, unkeep, restore, archived, log, undo, or curate")
	}
	if _, known := skillsCommandFlags[rest[0]]; !known {
		return usageError(stderr, "skills", "unknown command: "+rest[0])
	}
	if code, ok := skillsFlagCheck(fl, rest[0], stderr); !ok {
		return code
	}
	dir := dataDir(*dataFlag)
	skillsDir := filepath.Join(dir, "skills")
	switch rest[0] {
	case "install":
		if len(rest) < 2 {
			return usageError(stderr, "skills", "install needs a source")
		}
		if len(rest) > 2 {
			return usageError(stderr, "skills", "unexpected argument: "+rest[2])
		}
		// An interrupt cancels the fetch, and the installer then removes its staging folder.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		req := skills.InstallRequest{Source: rest[1], Skill: *skillFlag, Ref: *refFlag, Yes: *yesFlag, Force: *forceFlag}
		in, err := newInstaller(ctx, dir, stdout, stderr)
		if err != nil {
			return skillsError(stderr, "install", err)
		}
		if _, err := in.Install(ctx, req); err != nil {
			return skillsError(stderr, "install", err)
		}
		return 0
	case "list":
		if *availableFlag {
			if len(rest) > 2 {
				return usageError(stderr, "skills", "unexpected argument: "+rest[2])
			}
			word := ""
			if len(rest) == 2 {
				word = rest[1]
			}
			return skillsListAvailable(skillsDir, word, stdout, stderr)
		}
		if len(rest) > 1 {
			return usageError(stderr, "skills", "unexpected argument: "+rest[1])
		}
		return skillsList(dir, skillsDir, stdout, stderr)
	case "reset":
		if len(rest) > 2 {
			return usageError(stderr, "skills", "unexpected argument: "+rest[2])
		}
		names := skills.BootstrapNames()
		if len(rest) == 2 {
			names = rest[1:]
		}
		for _, name := range names {
			if err := skills.Reset(skillsDir, name); err != nil {
				fmt.Fprintf(stderr, "skills reset: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "reset %s\n", name)
		}
		return 0
	case "uninstall":
		if len(rest) < 2 {
			return usageError(stderr, "skills", "uninstall needs a skill name")
		}
		if len(rest) > 2 {
			return usageError(stderr, "skills", "unexpected argument: "+rest[2])
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		req := skills.UninstallRequest{Name: rest[1], Yes: *yesFlag}
		in, err := newInstaller(ctx, dir, stdout, stderr)
		if err != nil {
			return skillsError(stderr, "uninstall", err)
		}
		if err := in.Uninstall(ctx, req); err != nil {
			return skillsError(stderr, "uninstall", err)
		}
		return 0
	case "check":
		if len(rest) > 2 {
			return usageError(stderr, "skills", "unexpected argument: "+rest[2])
		}
		name := ""
		if len(rest) == 2 {
			name = rest[1]
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		cfg, cfgErr := skillsConfig(dir)
		if cfgErr != nil {
			fmt.Fprintf(stderr, "warning: the config did not load, so the check uses the default git time limit: %v\n", cfgErr)
		}
		checker, err := skills.NewInstaller(dir, &cfg, nil, io.Discard, nil)
		if err != nil {
			return skillsError(stderr, "check", err)
		}
		rows, err := skills.Check(ctx, skillsDir, checker.FindGit, name)
		if err != nil {
			// A bad lockfile or an unknown name means that no skill was
			// checked. Exit code 1 means "an update is available", so a
			// script must not see it here.
			skillsError(stderr, "check", err)
			return 2
		}
		skills.FormatCheck(stdout, rows)
		return skills.CheckExitCode(rows)
	case "update":
		// A local source needs no git, so a missing git is not an error here.
		// The installer reports it for each skill that needs it.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		req := skills.UpdateRequest{Names: rest[1:], Yes: *yesFlag, Force: *forceFlag}
		in, err := newInstaller(ctx, dir, stdout, stderr)
		if err != nil {
			return skillsError(stderr, "update", err)
		}
		if err := in.Update(ctx, req); err != nil {
			return skillsError(stderr, "update", err)
		}
		return 0
	case "stale", "archived", "curate", "log", "keep", "unkeep", "restore", "undo":
		return runSkillsCurator(rest, dir, stdout, stderr)
	default:
		return usageError(stderr, "skills", "unknown command: "+rest[0])
	}
}

// skillsDB opens <dir>/state.db. write uses db.Open, which applies the migrations. Else the
// handle is read-only, because the gateway can have the database open.
func skillsDB(dir string, write bool) (*db.DB, error) {
	path := filepath.Join(dir, "state.db")
	if write {
		return db.Open(path)
	}
	return db.OpenReadOnly(path)
}

// skillTablesReady reports whether state.db has the tables of the skill history.
func skillTablesReady(ctx context.Context, d *db.DB) (bool, error) {
	var n int
	err := d.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table'
		AND name IN ('skill_reads', 'skill_flags', 'skill_copies')`).Scan(&n)
	return n == 3, err
}

// skillsUndoError reports a failed tether skills undo. An unknown copy id names the command
// that lists the ids.
func skillsUndoError(stderr io.Writer, id int64, err error) int {
	if errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintf(stderr, "skills undo: no skill copy has the id %d. Run tether skills log.\n", id)
		return 1
	}
	return skillsError(stderr, "undo", err)
}

// newCurator returns the skill curator of the data folder dir over d.
func newCurator(dir string, d *db.DB, cfg config.Config) *skills.Curator {
	return &skills.Curator{
		Dir:      filepath.Join(dir, "skills"),
		External: cfg.Skills.ExternalDirs,
		Store:    learn.NewSkillLog(d),
		CronUsers: func(ctx context.Context, names []string) (map[string][]string, error) {
			return cron.SkillUsers(ctx, &cron.Store{DB: d, Loc: time.Local}, names)
		},
		Cfg: cfg.Skills.Curator,
		Now: time.Now,
	}
}

// curatorText returns the text of a curator run for the terminal, with no Markdown escapes.
func curatorText(rep skills.CuratorReport, cfg config.CuratorConfig) string {
	stale, archive := cfg.StaleAfterDays, cfg.ArchiveAfterDays
	if stale <= 0 {
		stale = 14
	}
	if archive <= 0 {
		archive = 30
	}
	if archive < stale {
		archive = stale
	}
	var b strings.Builder
	b.WriteString("🗂 Skill curator\n")
	if len(rep.Archived) == 0 {
		b.WriteString("Archived: none.\n")
	} else {
		fmt.Fprintf(&b, "Archived (no read in %d days):\n", archive)
		for _, f := range rep.Archived {
			fmt.Fprintf(&b, "• %s\n", skills.Sanitize(f.Name))
		}
	}
	fmt.Fprintf(&b, "Stale (no read in %d days): %d skills. tether skills stale\n", stale, len(rep.Stale))
	fmt.Fprintf(&b, "Kept: %d · Skipped: %d bundled, %d from the hub\n", rep.Kept, rep.SkippedBundled, rep.SkippedHub)
	return b.String()
}

// runSkillsCurator runs the curator, log, and undo commands of the skills subcommand.
func runSkillsCurator(rest []string, dir string, stdout, stderr io.Writer) int {
	cmd := rest[0]
	args := rest[1:]
	needsName := cmd == "keep" || cmd == "unkeep" || cmd == "restore" || cmd == "undo"
	if needsName && len(args) == 0 {
		what := "a skill name"
		if cmd == "undo" {
			what = "a copy id"
		}
		return usageError(stderr, "skills", cmd+" needs "+what)
	}
	maxArgs := 0
	if needsName || cmd == "log" {
		maxArgs = 1
	}
	if len(args) > maxArgs {
		return usageError(stderr, "skills", "unexpected argument: "+args[maxArgs])
	}
	var id int64
	var stamp string
	if cmd == "undo" {
		idText, st, _ := strings.Cut(args[0], ".")
		n, err := strconv.ParseInt(idText, 10, 64)
		if err != nil || n <= 0 {
			return usageError(stderr, "skills", "undo needs a copy id, for example 12 or 12.a3f1")
		}
		id, stamp = n, st
	}
	cfg, cfgErr := skillsConfig(dir)
	if cfgErr != nil {
		fmt.Fprintf(stderr, "warning: the config did not load, so the curator uses the default values: %v\n", cfgErr)
	}
	write := cmd != "stale" && cmd != "archived" && cmd != "log"
	if !write {
		// A read form does not make state.db. A new install has no skill history yet.
		if _, err := os.Stat(filepath.Join(dir, "state.db")); errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintln(stdout, "No skill history yet. Start tether gateway or tether chat one time, then try again.")
			return 0
		}
	}
	d, err := skillsDB(dir, write)
	if err != nil {
		return skillsError(stderr, cmd, err)
	}
	defer d.Close()
	if !write {
		// A read-only open does not migrate, so a state.db of an older version has no skill
		// tables until the gateway or the chat starts one time.
		ok, err := skillTablesReady(context.Background(), d)
		if err != nil {
			return skillsError(stderr, cmd, err)
		}
		if !ok {
			fmt.Fprintf(stderr, "skills %s: state.db is older than this version. Start tether gateway or tether chat one time to update it, then try again.\n", cmd)
			return 1
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cur := newCurator(dir, d, cfg)
	switch cmd {
	case "stale":
		rows, err := cur.Stale(ctx)
		if err != nil {
			return skillsError(stderr, cmd, err)
		}
		if len(rows) == 0 {
			fmt.Fprintln(stdout, "No candidate skills.")
		}
		for _, r := range rows {
			fmt.Fprintf(stdout, "%-32s %-6s %s\n", skills.Sanitize(r.Name), r.State, r.LastActivity.Local().Format("2006-01-02"))
		}
	case "keep", "unkeep":
		if err := cur.SetKept(ctx, args[0], cmd == "keep"); err != nil {
			return skillsError(stderr, cmd, err)
		}
		verb := "kept"
		if cmd == "unkeep" {
			verb = "unkept"
		}
		fmt.Fprintf(stdout, "%s %s\n", verb, skills.Sanitize(args[0]))
	case "restore":
		if err := cur.Restore(ctx, args[0]); err != nil {
			return skillsError(stderr, cmd, err)
		}
		fmt.Fprintf(stdout, "restored %s\n", skills.Sanitize(args[0]))
	case "archived":
		flags, err := cur.Archived(ctx)
		if err != nil {
			return skillsError(stderr, cmd, err)
		}
		if len(flags) == 0 {
			fmt.Fprintln(stdout, "No archived skills.")
		}
		for _, f := range flags {
			fmt.Fprintf(stdout, "%-32s %s %s\n", skills.Sanitize(f.Name), f.ArchivedAt.Local().Format("2006-01-02"), skills.Sanitize(f.RelDir))
		}
	case "log":
		name := ""
		if len(args) == 1 {
			name = args[0]
		}
		log := learn.NewSkillLog(d)
		copies, err := log.ListCopies(name, 10)
		if err != nil {
			return skillsError(stderr, cmd, err)
		}
		if len(copies) == 0 {
			fmt.Fprintln(stdout, "No skill copies.")
		}
		// A copy that an Undo reversed and a Redo did again is not undone.
		m := &skills.Manager{Copies: log}
		for _, c := range copies {
			undone := ""
			if m.CopyUndone(c) {
				undone = " (undone)"
			}
			fmt.Fprintf(stdout, "%d.%s  %s  %-6s %-10s %s%s\n", c.ID, c.Stamp, c.At.Local().Format("2006-01-02 15:04"),
				skills.Sanitize(c.Source), c.Action, skills.Sanitize(c.Name), undone)
		}
	case "undo":
		log := learn.NewSkillLog(d)
		if stamp == "" {
			c, err := log.GetCopy(id)
			if err != nil {
				return skillsUndoError(stderr, id, err)
			}
			stamp = c.Stamp
		}
		m := &skills.Manager{Dir: filepath.Join(dir, "skills"), Guard: cfg.Skills.Guard,
			SkillMDMaxChars: cfg.Skills.SkillMDMaxChars, SupportFileMaxBytes: cfg.Skills.SupportFileMaxBytes,
			Copies: log, HistoryKeep: cfg.Skills.HistoryKeep}
		c, err := m.UndoCopy(skills.Origin{Source: "owner"}, id, stamp)
		if err != nil {
			return skillsUndoError(stderr, id, err)
		}
		fmt.Fprintf(stdout, "undone %d: %s %s\n", id, c.Action, skills.Sanitize(c.Name))
	case "curate":
		rep, _, err := cur.Run(ctx, true, time.Time{})
		if err != nil {
			return skillsError(stderr, cmd, err)
		}
		fmt.Fprint(stdout, curatorText(rep, cfg.Skills.Curator))
		for _, f := range rep.Archived {
			fmt.Fprintf(stdout, "Restore: tether skills restore %s\n", skills.Sanitize(f.Name))
		}
	}
	return 0
}

// cronUsers returns a function that names the cron jobs that use each skill. The map key is
// the skill name. Each line is `"<job name>" (<job id>)`. The function reads the jobs of
// <dir>/state.db. The line is only a warning, so a missing state.db or a failed query gives
// nil and no error.
func cronUsers(dir string) func(ctx context.Context) (map[string][]string, error) {
	return func(ctx context.Context) (map[string][]string, error) {
		// The gateway can have this database open, and the query only reads, so
		// the handle neither creates the file nor applies the migrations.
		d, err := db.OpenReadOnly(filepath.Join(dir, "state.db"))
		if err != nil {
			return nil, nil
		}
		defer d.Close()
		users, err := cron.SkillUsers(ctx, &cron.Store{DB: d}, nil)
		if err != nil {
			return nil, nil
		}
		return users, nil
	}
}

// skillsList prints the skills that a session loads. A config error is a
// warning, because the local skills do not need the config.
func skillsList(dir, skillsDir string, stdout, stderr io.Writer) int {
	cfg, err := skillsConfig(dir)
	if err != nil {
		fmt.Fprintf(stderr, "warning: the config did not load, so the list has no external skills: %v\n", err)
	}
	list, warns, err := skills.Load(skillsDir, cfg.Skills.ExternalDirs, cfg.Skills.Guard)
	if err != nil {
		fmt.Fprintf(stderr, "skills list: %v\n", err)
		return 1
	}
	for _, w := range warns {
		fmt.Fprintf(stderr, "warning: %s: %s\n", w.Path, w.Text)
	}
	installed := map[string]skills.LockEntry{}
	if lock, err := skills.ReadLock(skillsDir); err != nil {
		fmt.Fprintf(stderr, "warning: the lockfile did not load, so no skill shows as installed: %v\n", err)
	} else {
		installed = lock.Installed
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSOURCE\tDESCRIPTION")
	for _, s := range list {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", skills.Sanitize(s.Name), skillSource(s, installed),
			skills.Sanitize(shortText(s.Description, 100)))
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	return 0
}

// skillsListAvailable prints the curated index, filtered by word when word
// is not empty.
func skillsListAvailable(skillsDir, word string, stdout, stderr io.Writer) int {
	entries, err := skills.LoadIndex()
	if err != nil {
		fmt.Fprintf(stderr, "skills list: %v\n", err)
		return 1
	}
	entries = skills.FilterIndex(entries, word)
	if len(entries) == 0 {
		fmt.Fprintf(stdout, "No skill in the index matches %q.\n", skills.Sanitize(word))
		return 0
	}
	installed := map[string]skills.LockEntry{}
	if lock, err := skills.ReadLock(skillsDir); err != nil {
		fmt.Fprintf(stderr, "warning: the lockfile did not load, so no skill shows as installed: %v\n", err)
	} else {
		installed = lock.Installed
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tINSTALLED\tREPO\tDESCRIPTION")
	for _, e := range entries {
		mark := "-"
		if _, ok := installed[e.Name]; ok {
			mark = "yes"
		}
		repo, ok := skills.GitHubRepo(e.URL)
		if !ok {
			repo = e.URL
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", skills.Sanitize(e.Name), mark, skills.Sanitize(repo),
			skills.Sanitize(shortText(e.Description, 100)))
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	fmt.Fprint(stdout, "\nInstall one with: tether skills install <name>\n")
	return 0
}

// skillSource names where a skill comes from. A skill folder in skills/ that
// the lockfile lists is "installed", else it is "local".
func skillSource(s skills.Skill, installed map[string]skills.LockEntry) string {
	_, inLock := installed[s.Name]
	switch {
	case s.Trust == skills.TrustBuiltin:
		return "builtin"
	case s.External:
		return "external"
	case inLock:
		return "installed"
	default:
		return "local"
	}
}

// newInstaller returns an installer for the data folder dir. It asks its
// questions on stdin and stdout, and a question stops when ctx ends. A config
// error is a warning on stderr, because the install needs the config only for
// the external skill folders.
func newInstaller(ctx context.Context, dir string, stdout, stderr io.Writer) (*skills.Installer, error) {
	cfg, err := skillsConfig(dir)
	if err != nil {
		fmt.Fprintf(stderr, "warning: the config did not load, so the install does not check the external skills: %v\n", err)
	}
	in, err := skills.NewInstaller(dir, &cfg, &termPrompter{ctx: ctx, r: bufio.NewReader(stdin), out: stdout}, stdout, cronUsers(dir))
	if err != nil {
		return nil, err
	}
	in.Err = stderr
	return in, nil
}

// skillsError prints err of the skills command cmd and returns the exit
// code. A usage error gives 2. Every other error gives 1. The text goes
// through skills.Sanitize, because it can hold text from a skill or a remote.
func skillsError(stderr io.Writer, cmd string, err error) int {
	var usage *skills.UsageError
	var many *skills.ManySkillsError
	switch {
	case errors.As(err, &usage):
		return usageError(stderr, "skills", skills.Sanitize(usage.Msg))
	case errors.Is(err, skills.ErrCancelled):
		// The installer has already printed "Cancelled.".
		return 1
	case errors.Is(err, context.Canceled):
		// An interrupt stopped the command, and the installer removed its
		// staging folder.
		fmt.Fprintln(stderr, "Cancelled.")
		return 1
	case errors.As(err, &many):
		fmt.Fprintf(stderr, "skills %s: %s\n", cmd, skills.Sanitize(many.Error()))
		tw := tabwriter.NewWriter(stderr, 0, 0, 2, ' ', 0)
		for _, f := range many.Found {
			fmt.Fprintf(tw, "  %s\t%s\n", skills.Sanitize(f.Name), skills.Sanitize(f.RelDir))
		}
		_ = tw.Flush()
		if len(many.Found) > 0 {
			src := "<source>"
			if many.Source != "" {
				src = shellQuote(skills.Sanitize(many.Source))
			}
			fmt.Fprintf(stderr, "Example: tether skills install %s --skill %s\n", src, shellQuote(skills.Sanitize(many.Found[0].Name)))
		}
		return 1
	default:
		fmt.Fprintf(stderr, "skills %s: %s\n", cmd, skills.Sanitize(err.Error()))
		return 1
	}
}

// shellSafe matches a word that a POSIX shell reads as it is.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9@%_+=:,./~-]+$`)

// shellQuote returns s in a form that the owner can paste into a shell.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shortText returns the first line of s, cut to max runes.
func shortText(s string, max int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}
