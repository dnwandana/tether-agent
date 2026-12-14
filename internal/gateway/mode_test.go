package gateway

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

const (
	modeHelpWant     = "Set the approval mode of this chat or topic: /mode [read-only | guarded | full]"
	guardedManual    = "the approval gate asks for dangerous commands (approvals.mode: manual)."
	modeConfirmWant  = "⚠️ **Full mode** runs dangerous commands in this topic with no question. A protected path that the gate can see still asks. Confirm?"
	modeAskWant      = "Full mode runs dangerous commands in this topic with no question. A protected path that the gate can see still asks. Confirm?"
	modeCLILine      = "\n\nSend /mode read-only, /mode guarded, or /mode full.\n"
	guardedSmart     = "the smart judge checks dangerous commands first, then asks you (approvals.mode: smart)."
	guardedOff       = "dangerous commands run with no question (approvals.mode: off). Hardline and human-only rules still apply."
	defaultLineOwner = "The default comes from approvals.chat_mode."
	defaultLineGroup = "A group or forum topic starts at guarded."
	saveFailWant     = "⚠️ Could not save the mode. This chat stays full. Set approvals.chat_mode: guarded in config.yaml and restart Tether Agent."
)

// fullLineWant returns the line of full in the menu for the guarded line of an approvals.mode
// value. With approvals.mode: off, the line names no exception.
func fullLineWant(guarded string) string {
	if guarded == guardedOff {
		return "no approval prompts in this topic. Hardline and human-only rules still apply."
	}
	return "no approval prompts in this topic. A protected path, a command that the gate cannot read, " +
		"and a request of a group member still ask. Hardline and human-only rules still apply."
}

// modeText returns the /mode reply for the title, the guarded line, and the default line.
// An empty defaultLine adds no default line.
func modeText(title, guarded, defaultLine string) string {
	text := "🧭 **Mode of this topic: " + title + "**\n\n" +
		"**read-only**: the agent reads, searches, and answers. It cannot write files, run commands, or change memory, skills, or cron jobs.\n" +
		"**guarded**: " + guarded + "\n" +
		"**full**: " + fullLineWant(guarded)
	if defaultLine != "" {
		text += "\n\n" + defaultLine
	}
	return text
}

// modeButtons returns the button row of the /mode reply. The current mode gets " ✓".
func modeButtons(current string) [][]Button {
	row := []Button{
		{Text: "👁 Read-only", Data: "/mode read-only"},
		{Text: "🛡 Guarded", Data: "/mode guarded"},
		{Text: "⚡ Full", Data: "/mode full"},
	}
	for i, m := range []string{"read-only", "guarded", "full"} {
		if m == current {
			row[i].Text += " ✓"
		}
	}
	return [][]Button{row}
}

// topicSession returns a session of the topic 7 of the group -100.
func topicSession(id string) *sessions.Session {
	return &sessions.Session{ID: id, Key: "telegram:group:-100:7", Source: "telegram", ChatID: "-100", ThreadID: "7"}
}

func TestModeCommandTelegram(t *testing.T) {
	ctx := context.Background()
	const scope = "telegram:-100:7"
	gate := &security.Gate{DB: openTestDB(t)}
	registerTestCommand(t, ModeCommand(gate))
	c, sent := interactiveCtx(t)
	c.Session = topicSession("s1")
	check := func(text string, buttons [][]Button) {
		t.Helper()
		r := lastSent(t, sent)
		if r.Text != text || !reflect.DeepEqual(r.Buttons, buttons) || !r.Edit {
			t.Fatalf("got:\n%s\n%+v edit=%v", r.Text, r.Buttons, r.Edit)
		}
	}

	run(t, c, "/mode")
	check(modeText("guarded (default)", guardedSmart, defaultLineGroup), modeButtons("guarded"))

	run(t, c, "/mode read-only")
	check(modeText("read-only", guardedSmart, ""), modeButtons("read-only"))
	if got := gate.ModeOf(ctx, scope); got != security.ModeReadOnly {
		t.Fatal(got)
	}

	// The mode belongs to the topic, so a new session of the topic keeps it.
	c.Session = topicSession("s2")
	run(t, c, "/mode")
	check(modeText("read-only", guardedSmart, ""), modeButtons("read-only"))

	// Full needs a confirm tap. Cancel is alone on the top row.
	run(t, c, "/mode full")
	check(modeConfirmWant, [][]Button{
		{{Text: "❌ Cancel", Data: "/mode"}},
		{{Text: "⚡ Confirm full", Data: "/mode full confirm"}},
	})
	if got := gate.ModeOf(ctx, scope); got != security.ModeReadOnly {
		t.Fatal("/mode full must wait for the confirm tap:", got)
	}
	run(t, c, "/mode full confirm")
	check(modeText("full", guardedSmart, ""), modeButtons("full"))
	if got := gate.ModeOf(ctx, scope); got != security.ModeFull {
		t.Fatal(got)
	}

	run(t, c, "/mode guarded")
	check(modeText("guarded", guardedSmart, ""), modeButtons("guarded"))
	if got := gate.ModeOf(ctx, scope); got != "" {
		t.Fatal(got)
	}
	if got, isDefault := gate.ModeInfo(ctx, scope); got != "" || isDefault {
		t.Fatal("/mode guarded stores a row:", got, isDefault)
	}

	run(t, c, "/mode loud")
	if r := lastSent(t, sent); r.Text != modeHelpWant || r.Buttons != nil {
		t.Fatalf("%q %+v", r.Text, r.Buttons)
	}
}

func TestModeCommandCLI(t *testing.T) {
	ctx := context.Background()
	gate := &security.Gate{DB: openTestDB(t)}
	registerTestCommand(t, ModeCommand(gate))
	c, out := cmdCtx(t, "cli:t")
	c.Session = &sessions.Session{ID: "s1", Key: "cli:t", Source: "cli"}

	run(t, c, "/mode")
	if want := modeText("guarded (default)", guardedSmart, defaultLineOwner) + modeCLILine; out.String() != want {
		t.Fatalf("got:\n%s", out)
	}

	// With no Confirm, the reply gives the typed command.
	out.Reset()
	run(t, c, "/mode full")
	if want := modeConfirmWant + "\nSend /mode full confirm to confirm.\n"; out.String() != want {
		t.Fatalf("got:\n%s", out)
	}
	if got := gate.ModeOf(ctx, "cli"); got != "" {
		t.Fatal(got)
	}

	// The y/N question: no keeps the mode, yes sets full.
	var asked []string
	answer := false
	c.Confirm = func(p string) bool { asked = append(asked, p); return answer }
	out.Reset()
	run(t, c, "/mode full")
	if got := gate.ModeOf(ctx, "cli"); got != "" || out.String() != modeText("guarded (default)", guardedSmart, defaultLineOwner)+modeCLILine {
		t.Fatalf("%q\n%s", got, out)
	}
	answer = true
	out.Reset()
	run(t, c, "/mode full")
	if got := gate.ModeOf(ctx, "cli"); got != security.ModeFull || out.String() != modeText("full", guardedSmart, "")+modeCLILine {
		t.Fatalf("%q\n%s", got, out)
	}
	const q = modeAskWant
	if !slices.Equal(asked, []string{q, q}) {
		t.Fatalf("%q", asked)
	}
}

func TestModeGuardedLineFollowsApprovalsMode(t *testing.T) {
	registerTestCommand(t, ModeCommand(&security.Gate{DB: openTestDB(t)}))
	for mode, line := range map[string]string{
		"manual": "the approval gate asks for dangerous commands (approvals.mode: manual).",
		"smart":  "the smart judge checks dangerous commands first, then asks you (approvals.mode: smart).",
		"off":    guardedOff,
	} {
		c, sent := interactiveCtx(t)
		c.Session = topicSession("s1")
		c.Deps.Cfg.Approvals.Mode = mode
		run(t, c, "/mode")
		if r := lastSent(t, sent); r.Text != modeText("guarded (default)", line, defaultLineGroup) {
			t.Fatalf("%s:\n%s", mode, r.Text)
		}
	}
}

func TestModeFullTextsFollowApprovalsMode(t *testing.T) {
	const (
		confirmOff = "⚠️ **Full mode** runs dangerous commands in this topic with no question. Confirm?"
		askOff     = "Full mode runs dangerous commands in this topic with no question. Confirm?"
	)
	registerTestCommand(t, ModeCommand(&security.Gate{DB: openTestDB(t)}))
	for mode, want := range map[string]struct{ confirm, ask, guarded string }{
		"manual": {modeConfirmWant, modeAskWant, guardedManual},
		"smart":  {modeConfirmWant, modeAskWant, guardedSmart},
		"off":    {confirmOff, askOff, guardedOff},
	} {
		c, sent := interactiveCtx(t)
		c.Session = topicSession("s1")
		c.Deps.Cfg.Approvals.Mode = mode
		run(t, c, "/mode full")
		if r := lastSent(t, sent); r.Text != want.confirm {
			t.Fatalf("%s confirm:\n%s", mode, r.Text)
		}
		run(t, c, "/mode")
		if r := lastSent(t, sent); r.Text != modeText("guarded (default)", want.guarded, defaultLineGroup) {
			t.Fatalf("%s menu:\n%s", mode, r.Text)
		}
		// The CLI with no Confirm hook gives the typed command after the confirm text.
		cli, out := cmdCtx(t, "cli:t")
		cli.Session = &sessions.Session{ID: "s1", Key: "cli:t", Source: "cli"}
		cli.Deps.Cfg.Approvals.Mode = mode
		run(t, cli, "/mode full")
		if got := out.String(); got != want.confirm+"\nSend /mode full confirm to confirm.\n" {
			t.Fatalf("%s CLI confirm: %q", mode, got)
		}
		// The y/N question of the CLI.
		var asked string
		cli.Confirm = func(p string) bool { asked = p; return false }
		run(t, cli, "/mode full")
		if asked != want.ask {
			t.Fatalf("%s ask: %q", mode, asked)
		}
	}
}

func TestModeOwnerOnlyAndWhileBusy(t *testing.T) {
	cmd := ModeCommand(nil)
	if cmd.Name != "mode" || cmd.MemberOK || cmd.MemberOwnSession || !cmd.WhileBusy || cmd.Help != modeHelpWant {
		t.Fatalf("%+v", cmd)
	}
	registerTestCommand(t, ModeCommand(&security.Gate{DB: openTestDB(t)}))
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	r := &recRenderer{}
	_ = g.Handle(context.Background(), member("k", "/mode full confirm"), func() Renderer { return r })
	if len(r.acks) != 1 || r.acks[0] != "⛔ Only the owner can use /mode." {
		t.Fatalf("%q", r.acks)
	}

	// A nil gate cannot read or set a mode.
	registerTestCommand(t, ModeCommand(nil))
	c, sent := interactiveCtx(t)
	c.Session = topicSession("s1")
	run(t, c, "/mode read-only")
	if r := lastSent(t, sent); r.Text != "⚠️ /mode is not available here." || r.Buttons != nil {
		t.Fatalf("%q %+v", r.Text, r.Buttons)
	}
}

func TestModeMenuDefaultMark(t *testing.T) {
	ctx := context.Background()
	newGate := func() *security.Gate {
		return &security.Gate{
			DB:               openTestDB(t),
			ChatMode:         security.ModeFull,
			OwnerPrivateChat: func(context.Context, int64) bool { return true },
		}
	}
	gate := newGate()
	registerTestCommand(t, ModeCommand(gate))
	c, sent := interactiveCtx(t)
	check := func(text string, buttons [][]Button) {
		t.Helper()
		r := lastSent(t, sent)
		if r.Text != text || !reflect.DeepEqual(r.Buttons, buttons) || !r.Edit {
			t.Fatalf("got:\n%s\n%+v edit=%v", r.Text, r.Buttons, r.Edit)
		}
	}

	c.Session = &sessions.Session{ID: "p1", Key: "telegram:123:0", Source: "telegram", ChatID: "123", ThreadID: "0"}
	run(t, c, "/mode")
	check(modeText("full (default)", guardedSmart, defaultLineOwner), modeButtons("full"))

	c.Session = topicSession("g1")
	run(t, c, "/mode")
	check(modeText("guarded (default)", guardedSmart, defaultLineGroup), modeButtons("guarded"))

	// A stored row shows no mark and no default line.
	run(t, c, "/mode read-only")
	check(modeText("read-only", guardedSmart, ""), modeButtons("read-only"))

	// The CLI reply has the mark, the default line, and the typed commands.
	cliGate := newGate()
	registerTestCommand(t, ModeCommand(cliGate))
	cc, out := cmdCtx(t, "cli:t")
	cc.Session = &sessions.Session{ID: "s1", Key: "cli:t", Source: "cli"}
	run(t, cc, "/mode")
	want := modeText("full (default)", guardedSmart, defaultLineOwner) + modeCLILine
	if out.String() != want || !strings.HasSuffix(out.String(), modeMenuTail+"\n") {
		t.Fatalf("got:\n%s", out)
	}

	// Full in a default full chat still asks, and the confirm stores a row.
	registerTestCommand(t, ModeCommand(gate))
	c.Session = &sessions.Session{ID: "p1", Key: "telegram:123:0", Source: "telegram", ChatID: "123", ThreadID: "0"}
	run(t, c, "/mode full")
	check(modeConfirmWant, [][]Button{
		{{Text: "❌ Cancel", Data: "/mode"}},
		{{Text: "⚡ Confirm full", Data: "/mode full confirm"}},
	})
	run(t, c, "/mode full confirm")
	if got, isDefault := gate.ModeInfo(ctx, "telegram:123:0"); got != security.ModeFull || isDefault {
		t.Fatal(got, isDefault)
	}
}

// TestModeGuardedSaveFails: a failed write of /mode guarded in a default full chat tells the
// owner that the chat stays full. In a chat with a stored mode, the command returns the error.
func TestModeGuardedSaveFails(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	gate := &security.Gate{DB: d, ChatMode: security.ModeFull}
	if err := gate.SetMode(ctx, "telegram:-100:0", security.ModeReadOnly); err != nil {
		t.Fatal(err)
	}
	if err := gate.SetMode(ctx, "dashboard", security.ModeFull); err != nil {
		t.Fatal(err)
	}
	// The reads work, and each write of chat_modes fails.
	for _, q := range []string{
		"CREATE TRIGGER no_mode_insert BEFORE INSERT ON chat_modes BEGIN SELECT RAISE(ABORT, 'disk full'); END",
		"CREATE TRIGGER no_mode_update BEFORE UPDATE ON chat_modes BEGIN SELECT RAISE(ABORT, 'disk full'); END",
	} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	registerTestCommand(t, ModeCommand(gate))

	c, out := cmdCtx(t, "cli:t")
	c.Session = &sessions.Session{ID: "s1", Key: "cli:t", Source: "cli"}
	run(t, c, "/mode guarded")
	if out.String() != saveFailWant+"\n" {
		t.Fatalf("got:\n%s", out)
	}
	if got, isDefault := gate.ModeInfo(ctx, "cli"); got != security.ModeFull || !isDefault {
		t.Fatal(got, isDefault)
	}

	g, gout := cmdCtx(t, "telegram:-100:0")
	g.Session = &sessions.Session{ID: "s2", Key: "telegram:-100:0", Source: "telegram", ChatID: "-100", ThreadID: "0"}
	if err := Commands()["mode"].Run(ctx, g, "guarded"); err == nil {
		t.Fatal("a failed write in a read-only chat must return the error")
	}
	if strings.Contains(gout.String(), "stays full") {
		t.Fatalf("got:\n%s", gout)
	}

	// A stored full row does not follow approvals.chat_mode, so the reply does not apply.
	f, fout := cmdCtx(t, "dashboard")
	f.Session = &sessions.Session{ID: "s3", Key: "dashboard", Source: "dashboard"}
	if err := Commands()["mode"].Run(ctx, f, "guarded"); err == nil {
		t.Fatal("a failed write in a stored full chat must return the error")
	}
	if strings.Contains(fout.String(), "stays full") {
		t.Fatalf("got:\n%s", fout)
	}
}
