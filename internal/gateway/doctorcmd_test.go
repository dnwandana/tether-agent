package gateway

import (
	"context"
	"errors"
	"testing"
	"time"
)

var doctorTestLines = []DoctorCheck{
	{Status: "ok", Name: "config", Detail: "uses the running config"},
	{Status: "warn", Name: "cron backup", Detail: "paused after 3 failed runs in a row: exit_status *1*", Next: "send /jobs"},
	{Status: "fail", Name: "provider primary", Detail: "HTTP 401 [bad key]"},
}

const doctorTestBody = "✅ config: uses the running config\n" +
	"⚠️ cron backup: paused after 3 failed runs in a row: exit\\_status \\*1\\* → send /jobs\n" +
	"❌ provider primary: HTTP 401 \\[bad key\\]"

// doctorCtx returns a Telegram command context of key with a fake doctor. The replies go
// to the returned channel.
func doctorCtx(t *testing.T, key string, cached bool, at time.Time) (*CommandCtx, chan Reply) {
	t.Helper()
	c, _ := cmdCtx(t, key)
	c.Source = "telegram"
	got := make(chan Reply, 4)
	c.Send = func(r Reply) { got <- r }
	c.Deps.Doctor = func(context.Context) ([]DoctorCheck, time.Time, bool) { return doctorTestLines, at, cached }
	return c, got
}

// nextReply returns the next reply, or fails the test after 5 s.
func nextReply(t *testing.T, ch chan Reply) Reply {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no reply")
	}
	return Reply{}
}

func TestDoctorCommandFields(t *testing.T) {
	cmd, ok := Commands()["doctor"]
	if !ok || !cmd.WhileBusy || cmd.MemberOK || cmd.Help != "Run the doctor checks of the gateway" {
		t.Fatalf("%+v", cmd)
	}
}

// The owner gets each check with its mark, and each text is escaped.
func TestDoctorCommandReply(t *testing.T) {
	setNow(t, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
	c, got := doctorCtx(t, "telegram:dm:1", false, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
	run(t, c, "/doctor")
	if r := nextReply(t, got); r.Text != "**Doctor**\n"+doctorTestBody || r.Buttons != nil {
		t.Fatalf("%q", r.Text)
	}
}

// A second run within a minute gets the last result and its age.
func TestDoctorCommandCachedReply(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 35, 0, time.UTC)
	setNow(t, now)
	c, got := doctorCtx(t, "telegram:dm:1", true, now.Add(-35*time.Second))
	run(t, c, "/doctor")
	want := "**Doctor**\nThis is the result from 35 s ago. Doctor runs at most once a minute.\n" + doctorTestBody
	if r := nextReply(t, got); r.Text != want {
		t.Fatalf("%q", r.Text)
	}
}

// A run that is in progress, with no earlier result, asks for a later try.
func TestDoctorCommandRunning(t *testing.T) {
	c, got := doctorCtx(t, "telegram:dm:1", true, time.Time{})
	c.Deps.Doctor = func(context.Context) ([]DoctorCheck, time.Time, bool) { return nil, time.Time{}, true }
	run(t, c, "/doctor")
	if r := nextReply(t, got); r.Text != "⏳ Doctor runs now. Send /doctor again in a minute." {
		t.Fatalf("%q", r.Text)
	}
}

// In a group, the result goes to the private chat of the owner, and the group gets a short
// line.
func TestDoctorCommandGroupGoesPrivate(t *testing.T) {
	c, got := doctorCtx(t, "telegram:-100:7", false, time.Now())
	private := make(chan Reply, 1)
	c.Deps.Learn = &LearnDeps{SendPrivate: func(_ context.Context, key string, r Reply) error {
		if key != "telegram:-100:7" {
			t.Errorf("key %q", key)
		}
		private <- r
		return nil
	}}
	run(t, c, "/doctor")
	if r := nextReply(t, private); r.Text != "**Doctor**\n"+doctorTestBody {
		t.Fatalf("%q", r.Text)
	}
	if r := nextReply(t, got); r.Text != "Sent to your private chat." {
		t.Fatalf("%q", r.Text)
	}
}

// A group with no private send gets no result, because the lines can name private data.
func TestDoctorCommandGroupNoPrivateSend(t *testing.T) {
	c, got := doctorCtx(t, "telegram:-100:7", false, time.Now())
	ran := false
	c.Deps.Doctor = func(context.Context) ([]DoctorCheck, time.Time, bool) { ran = true; return nil, time.Time{}, false }
	run(t, c, "/doctor")
	if r := nextReply(t, got); r.Text != "Send /doctor in your private chat with the bot." {
		t.Fatalf("%q", r.Text)
	}
	if ran {
		t.Fatal("the doctor must not run")
	}

	c2, got2 := doctorCtx(t, "telegram:-100:7", false, time.Now())
	c2.Deps.Learn = &LearnDeps{SendPrivate: func(context.Context, string, Reply) error { return errors.New("blocked") }}
	run(t, c2, "/doctor")
	if r := nextReply(t, got2); r.Text != "⚠️ Cannot send the result to your private chat. Send /doctor there." {
		t.Fatalf("%q", r.Text)
	}
}

// With no doctor (the chat CLI), the command says so. The CLI gets the same texts as plain
// lines.
func TestDoctorCommandCLI(t *testing.T) {
	c, out := cmdCtx(t, "cli:t")
	run(t, c, "/doctor")
	if out.String() != "Doctor is not available here. Run `tether doctor` in a terminal.\n" {
		t.Fatalf("%q", out.String())
	}
	c2, _ := cmdCtx(t, "cli:t")
	got := make(chan string, 1)
	c2.Reply = func(s string) { got <- s }
	c2.Deps.Doctor = func(context.Context) ([]DoctorCheck, time.Time, bool) { return doctorTestLines, time.Now(), false }
	run(t, c2, "/doctor")
	select {
	case s := <-got:
		if s != "**Doctor**\n"+doctorTestBody {
			t.Fatalf("%q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no reply")
	}
}

// A member gets the owner-only refusal, and the doctor does not run.
func TestDoctorCommandRefusesMember(t *testing.T) {
	g, _ := gatewayWithSlowProvider(t, 0)
	ran := false
	g.Deps.Doctor = func(context.Context) ([]DoctorCheck, time.Time, bool) { ran = true; return nil, time.Time{}, false }
	r := &replyRenderer{}
	in := inb("telegram:dm:2", "/doctor")
	in.Owner = false
	if err := g.Handle(context.Background(), in, func() Renderer { return r }); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.replies) != 1 || r.replies[0].Text != "⛔ Only the owner can use /doctor." || ran {
		t.Fatalf("%+v ran=%v", r.replies, ran)
	}
}

// A doctor hook that reports off gives the text "unavailable", as a nil hook does.
func TestDoctorOffReplies(t *testing.T) {
	c, got := doctorCtx(t, "telegram:dm:1", false, time.Now())
	c.Deps.Doctor = func(context.Context) ([]DoctorCheck, time.Time, bool) { return nil, time.Time{}, false }
	run(t, c, "/doctor")
	if r := nextReply(t, got); r.Text != doctorUnavailable {
		t.Fatalf("%q", r.Text)
	}
}
