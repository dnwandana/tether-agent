package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// newRedactor returns a redactor that replaces each .env value and each secret value of the
// process environment with the label «NAME».
func newRedactor(dotenv map[string]string) *security.Redactor { return app.NewNamedRedactor(dotenv) }

// runSessions runs the sessions subcommand and returns the exit code. It opens state.db
// and nothing else.
func runSessions(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("sessions", flag.ContinueOnError)
	dataFlag := fl.String("data-dir", "", "data folder (default: TETHER_HOME, then ~/.tether)")
	outFlag := fl.String("out", "", "export file (default: <data dir>/exports/<id>.jsonl)")
	turnFlag := fl.Int("turn", 1, "trace only: the turn to show, counted back from the last finished turn")
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) == 0 {
		return usageError(stderr, "sessions", "a command is needed: list, export, or trace")
	}
	switch rest[0] {
	case "list":
		if len(rest) > 1 {
			return usageError(stderr, "sessions", "unexpected argument: "+rest[1])
		}
	case "export":
		if len(rest) < 2 {
			return usageError(stderr, "sessions", "export needs a session id")
		}
		if len(rest) > 2 {
			return usageError(stderr, "sessions", "unexpected argument: "+rest[2])
		}
	case "trace":
		if len(rest) < 2 {
			return usageError(stderr, "sessions", "trace needs a session id")
		}
		if len(rest) > 2 {
			return usageError(stderr, "sessions", "unexpected argument: "+rest[2])
		}
	default:
		return usageError(stderr, "sessions", "unknown command: "+rest[0])
	}
	turnSet := false
	fl.Visit(func(f *flag.Flag) {
		if f.Name == "turn" {
			turnSet = true
		}
	})
	if turnSet && rest[0] != "trace" {
		return usageError(stderr, "sessions", "--turn needs trace")
	}
	if *turnFlag < 1 {
		return usageError(stderr, "sessions", "--turn must be 1 or more")
	}
	dir := dataDir(*dataFlag)
	dbPath := filepath.Join(dir, "state.db")
	if _, err := os.Stat(dbPath); err != nil {
		fmt.Fprintf(stderr, "sessions: cannot open %s: %v\n", dbPath, err)
		return 1
	}
	d, err := db.Open(dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "sessions: %v\n", err)
		return 1
	}
	defer d.Close()
	st := sessions.New(d)
	ctx := context.Background()
	if rest[0] == "list" {
		return sessionsList(ctx, st, stdout, stderr)
	}
	dotenv, err := security.LoadDotEnv(filepath.Join(dir, ".env"))
	if err != nil {
		fmt.Fprintf(stderr, "sessions %s: %v\n", rest[0], err)
		return 1
	}
	st.Redactor = newRedactor(dotenv)
	if rest[0] == "trace" {
		return sessionsTrace(ctx, st, rest[1], *turnFlag, stdout, stderr)
	}
	id := rest[1]
	out := *outFlag
	if out == "" {
		out = filepath.Join(dir, "exports", id+".jsonl")
	}
	n, err := sessionsExport(ctx, st, id, out)
	if err != nil {
		fmt.Fprintf(stderr, "sessions export: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %d messages to %s\n", n, out)
	return 0
}

// sessionsList prints the 50 newest sessions in tab-separated columns. It removes each
// control rune from a title, because the title can change the terminal.
func sessionsList(ctx context.Context, st *sessions.Store, stdout, stderr io.Writer) int {
	list, err := st.ListNewest(ctx, 50)
	if err != nil {
		fmt.Fprintf(stderr, "sessions list: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "id\ttitle\tkind\tlast_active\tmessages")
	for _, s := range list {
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%d\n", s.ID, security.CleanSummary(s.Title), s.Kind,
			s.LastActive.Local().Format(time.DateTime), s.MessageCount)
	}
	return 0
}

// sessionsTrace prints one finished turn of the session in tab-separated lines, with
// each model call and each tool call. It also prints each inner call of a script after its
// execute_code line. A turn that still runs is skipped. Each stored text goes through
// security.CleanSummary, so it prints no control rune. CleanSummary also cuts a text at
// 200 characters.
func sessionsTrace(ctx context.Context, st *sessions.Store, id string, back int, stdout, stderr io.Writer) int {
	markers, err := st.Markers(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "sessions trace: %v\n", err)
		return 1
	}
	running := false
	for _, m := range markers {
		if m.SessionID == id {
			running = true
		}
	}
	tr, err := st.Trace(ctx, id, back, running)
	switch {
	case errors.Is(err, sessions.ErrNotFound):
		return usageError(stderr, "sessions", err.Error())
	case errors.Is(err, sessions.ErrNoTurn):
		if back == 1 {
			fmt.Fprintln(stdout, "No finished turn in this session yet.")
			return 0
		}
		fmt.Fprintf(stderr, "sessions trace: the session has fewer than %d finished turns\n", back)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "sessions trace: %v\n", err)
		return 1
	}
	title := "New session"
	if sess, err := st.Get(ctx, id); err == nil {
		if t := security.CleanSummary(sess.Title); t != "" {
			title = t
		}
	}
	text := agent.OwnerWords(tr.UserText)
	if text == "" {
		text = tr.UserText
	}
	text, _, _ = strings.Cut(strings.TrimSpace(text), "\n")
	timeOr := func(d time.Duration) string {
		if d == 0 {
			return "—"
		}
		return obs.FormatElapsed(d)
	}
	w := func(format string, a ...any) { fmt.Fprintf(stdout, format, a...) }
	w("session\t%s\n", tr.SessionID)
	w("title\t%s\n", title)
	w("turn\t%d from the end\n", back)
	w("start\t%s\n", tr.Start.Local().Format(time.DateTime))
	w("time\t%s\n", obs.FormatElapsed(tr.End.Sub(tr.Start)))
	w("cost\t$%.2f\n", tr.Cost)
	w("message\t%s\n", security.CleanSummary(text))
	w("\npart\tcount\ttime\tcost\n")
	w("model\t%d\t%s\t$%.2f\n", tr.Model.Count, timeOr(tr.Model.Time), tr.Model.Cost)
	if tr.Subagents.Count > 0 {
		w("subagents\t%d\t%s\t$%.2f\n", tr.Subagents.Count, timeOr(tr.Subagents.Time), tr.Subagents.Cost)
	}
	if tr.Reviews.Count > 0 {
		w("reviews\t%d\t%s\t$%.2f\n", tr.Reviews.Count, timeOr(tr.Reviews.Time), tr.Reviews.Cost)
	}
	if len(tr.Tools) > 0 {
		w("\ntool\tcalls\terrors\ttime\n")
		for _, t := range tr.Tools {
			cell := timeOr(t.Time)
			if tr.NoTimes {
				cell = "no data"
			}
			w("%s\t%d\t%d\t%s\n", security.CleanSummary(t.Name), t.Count, t.Errors, cell)
		}
	}
	if len(tr.Approvals) > 0 {
		sources := make([]string, 0, len(tr.Approvals))
		for src := range tr.Approvals {
			sources = append(sources, src)
		}
		slices.SortFunc(sources, func(a, b string) int {
			if c := tr.Approvals[b] - tr.Approvals[a]; c != 0 {
				return c
			}
			return strings.Compare(a, b)
		})
		w("\napproval\tcount\n")
		for _, src := range sources {
			w("%s\t%d\n", src, tr.Approvals[src])
		}
	}
	w("\nat\tkind\tname\ttime\tcost\terror\n")
	for _, c := range tr.Calls {
		kind, name, cost := "tool", c.Name, ""
		if c.Role == "assistant" {
			kind, name, cost = "model", c.Model, fmt.Sprintf("$%.2f", c.Cost)
		}
		elapsed := "—"
		if c.HasTime {
			elapsed = obs.FormatElapsed(c.Time)
		}
		failed := ""
		if c.IsError {
			failed = "yes"
		}
		if c.Interrupted {
			failed = "interrupted"
		}
		w("%s\t", c.At.Local().Format("15:04:05"))
		fmt.Fprintln(stdout, strings.TrimRight(strings.Join([]string{kind, security.CleanSummary(name), elapsed, cost, failed}, "\t"), "\t"))
		for _, in := range c.Inner {
			failed := ""
			if in.IsError {
				failed = "yes"
			}
			w("%s\t", in.At.Local().Format("15:04:05"))
			fmt.Fprintln(stdout, strings.TrimRight(strings.Join([]string{"script", fmt.Sprintf("#%d %s", in.Seq, security.CleanSummary(in.Tool)),
				obs.FormatElapsed(time.Duration(in.DurationMS) * time.Millisecond), "", failed,
				security.CleanSummary(st.Redactor.Redact(in.ArgsHead))}, "\t"), "\t"))
		}
	}
	return 0
}

// sessionsExport writes the JSONL export of the session to path with mode 0600. It
// removes the file again when the export fails.
func sessionsExport(ctx context.Context, st *sessions.Store, id, path string) (int, error) {
	if _, err := st.Get(ctx, id); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	// O_CREATE does not change the mode of a file that exists.
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return 0, err
	}
	bw := bufio.NewWriter(f)
	n, err := st.ExportJSONL(ctx, id, bw)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return 0, err
	}
	return n, nil
}
