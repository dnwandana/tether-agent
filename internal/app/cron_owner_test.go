package app

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// ownerBot starts a fake Bot API. calls returns one line for each call: the method, and for
// sendMessage also the JSON body.
func ownerBot(t *testing.T) (url string, calls func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		raw, _ := io.ReadAll(r.Body)
		line := method
		if method == "sendMessage" {
			line += " " + string(raw)
		}
		mu.Lock()
		got = append(got, line)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "getMe":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":99,"is_bot":true,"username":"tether_bot"}}`))
		case "sendMessage", "sendDocument":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7,"chat":{"id":5}}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

const ownerTelegram = "telegram:\n  enabled: true\n  bot_token: T\n"

// The owner check of the scheduler is the rule that authorizes a message.
func TestSchedulerOwnerCheckWiring(t *testing.T) {
	url, _ := ownerBot(t)
	a := gatewayApp(t, url, ownerTelegram+"  allowed_users: [\"5\"]\n  group_allowed_users: [\"8\"]\n")
	if a.Sched.IsOwner != nil || a.Sched.OwnerAlert != nil {
		t.Fatal("with no Telegram channel, the scheduler has no owner check and no owner alert")
	}
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Sched.IsOwner == nil || a.Sched.OwnerAlert == nil {
		t.Fatal("AddTelegram must set the owner check and the owner alert")
	}
	code, _, err := a.Telegram.Pair.Request(ctx, "telegram", "6", "ana")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Telegram.Pair.Approve(ctx, "telegram", code); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		user        string
		group, want bool
	}{
		{"5", false, true},  // allowed_users
		{"5", true, true},   // allowed_users, group origin
		{"6", false, true},  // pairing
		{"8", true, true},   // group_allowed_users counts for a group origin
		{"8", false, false}, // and not for a private chat
		{"7", false, false}, // no list and no pairing
	} {
		if got, err := a.Sched.IsOwner(ctx, c.user, c.group); err != nil || got != c.want {
			t.Errorf("user %s, group %v: %v %v, want %v", c.user, c.group, got, err, c.want)
		}
	}
	// A database error of the pairing query reaches the scheduler as an error.
	if _, err := a.DB.Exec(`DROP TABLE pairing`); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Sched.IsOwner(ctx, "7", false); ok || err == nil {
		t.Fatal("the scheduler must get the error:", ok, err)
	}
	// A user of a list needs no query, so the error does not apply.
	if ok, err := a.Sched.IsOwner(ctx, "5", false); !ok || err != nil {
		t.Fatal(ok, err)
	}
}

// The owner check of a limit wait is the rule that authorizes a message.
func TestLimitOwnerWiring(t *testing.T) {
	url, _ := ownerBot(t)
	a := gatewayApp(t, url, ownerTelegram+"  allowed_users: [\"5\"]\n  group_allowed_users: [\"8\"]\n")
	if a.Gateway().Deps.LimitOwner != nil {
		t.Fatal("with no Telegram channel, the hook is nil")
	}
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	check := a.Gateway().Deps.LimitOwner
	tg := func(chat string) *sessions.Session { return &sessions.Session{Source: "telegram", ChatID: chat} }
	for name, c := range map[string]struct {
		sess *sessions.Session
		user string
		want bool
	}{
		"dm owner":           {tg("5"), "5", true},
		"dm with no user":    {tg("5"), "", true},
		"dm of a lost user":  {tg("6"), "6", false},
		"group user in a dm": {tg("8"), "8", false},
		"topic owner":        {tg("-100"), "5", true},
		"topic group user":   {tg("-100"), "8", true},
		"topic other user":   {tg("-100"), "6", false},
		"topic with no user": {tg("-100"), "", false},
		"dashboard":          {&sessions.Session{Source: "dashboard", ChatID: "owner"}, "", true},
		"no session":         {nil, "", true},
	} {
		if got, err := check(ctx, c.sess, c.user); err != nil || got != c.want {
			t.Errorf("%s: %v %v, want %v", name, got, err, c.want)
		}
	}
	if _, err := a.DB.Exec(`DROP TABLE pairing`); err != nil {
		t.Fatal(err)
	}
	if ok, err := check(ctx, tg("6"), "6"); ok || err == nil {
		t.Fatal("the gateway must get the error:", ok, err)
	}
}

// allow_all_users and "*" make each user an owner, so no job of such a setup pauses.
func TestSchedulerOwnerCheckOpenLists(t *testing.T) {
	for name, lists := range map[string]string{
		"allow_all_users": "  allow_all_users: true\n",
		"star":            "  allowed_users: [\"*\"]\n",
	} {
		t.Run(name, func(t *testing.T) {
			url, _ := ownerBot(t)
			a := gatewayApp(t, url, ownerTelegram+lists)
			if _, err := a.AddTelegram(ctx); err != nil {
				t.Fatal(err)
			}
			if ok, err := a.Sched.IsOwner(ctx, "7", false); !ok || err != nil {
				t.Fatal(ok, err)
			}
		})
	}
}

// The alert goes to the owner with the Resume and the delete buttons. A changed script of at
// most 1 MB follows as a document.
func TestSchedulerOwnerAlertWiring(t *testing.T) {
	url, calls := ownerBot(t)
	a := gatewayApp(t, url, ownerTelegram+"  allowed_users: [\"5\"]\n")
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	count := func(method string) int {
		n := 0
		for _, c := range calls() {
			if c == method || strings.HasPrefix(c, method+" ") {
				n++
			}
		}
		return n
	}
	last := func() string { l := calls(); return l[len(l)-1] }
	j := cron.Job{ID: "3fa1c2d0", Name: "rss_check"}

	a.Sched.OwnerAlert(ctx, j, cron.PauseOwner, cron.OwnerGoneAlert(j), "")
	if msg := last(); count("sendMessage") != 1 || count("sendDocument") != 0 || !strings.Contains(msg, "is paused") ||
		!strings.Contains(msg, "/jobs resume 3fa1c2d0") || !strings.Contains(msg, "/jobs delete 3fa1c2d0") {
		t.Fatalf("%v", calls())
	}

	dir := t.TempDir()
	small := filepath.Join(dir, "check.sh")
	if err := os.WriteFile(small, []byte("echo hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.Sched.OwnerAlert(ctx, j, cron.PauseScript, cron.ScriptChangedAlert(j, true), small)
	if count("sendMessage") != 2 || count("sendDocument") != 1 || last() != "sendDocument" {
		t.Fatalf("the text goes first, then the file: %v", calls())
	}

	big := filepath.Join(dir, "big.sh")
	if err := os.WriteFile(big, make([]byte, 1<<20+1), 0o755); err != nil {
		t.Fatal(err)
	}
	a.Sched.OwnerAlert(ctx, j, cron.PauseScript, cron.ScriptChangedAlert(j, false), big)
	a.Sched.OwnerAlert(ctx, j, cron.PauseScript, cron.ScriptChangedAlert(j, false), filepath.Join(dir, "gone.sh"))
	a.Sched.OwnerAlert(ctx, j, cron.PauseScript, cron.ScriptChangedAlert(j, false), "")
	if count("sendMessage") != 5 || count("sendDocument") != 1 {
		t.Fatalf("a file above 1 MB, a file that is gone, and no path send no document: %v", calls())
	}

	// The size check reads at most 1 MB and one byte. A file that grows after its size check
	// sends no document. A pipe has the size 0 and gives more bytes than the limit.
	pipe := filepath.Join(dir, "grows.sh")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f, err := os.OpenFile(pipe, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer f.Close()
		// The write stops with an error when the reader closes the pipe.
		_, _ = f.Write(make([]byte, 2<<20))
	}()
	a.Sched.OwnerAlert(ctx, j, cron.PauseScript, cron.ScriptChangedAlert(j, true), pipe)
	<-done
	if count("sendMessage") != 6 || count("sendDocument") != 1 {
		t.Fatalf("a file that grows above 1 MB sends no document: %v", calls())
	}
}

// AddTelegram sets the cron target rule. It refuses only the origin group that a non-empty
// telegram.allowed_chats does not hold. The redirected output goes to the job maker first.
func TestCronTargetRuleWiring(t *testing.T) {
	url, _ := ownerBot(t)
	a := gatewayApp(t, url, ownerTelegram+"  allowed_users: [\"5\", \"6\"]\n  allowed_chats: [\"-200\"]\n")
	d := a.Sched.Deliver
	if d.TargetAllowed != nil || d.OwnerFor != nil || d.RefusedNote != nil {
		t.Fatal("with no Telegram channel, the deliverer has no target rule")
	}
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	if d.TargetAllowed == nil || d.OwnerFor == nil || d.RefusedNote == nil {
		t.Fatal("AddTelegram must set the target rule, the owner chat, and the note")
	}
	tg := func(chat string) cron.Target { return cron.Target{Source: "telegram", ChatID: chat} }
	for _, c := range []struct {
		name   string
		t      cron.Target
		origin string
		want   bool
	}{
		{"origin group out of the list", tg("-100"), "-100", false},
		{"origin group in the list", tg("-200"), "-200", true},
		{"explicit target, not the origin chat", tg("-100"), "-300", true},
		{"private chat", tg("5"), "5", true},
		{"not Telegram", cron.Target{Source: "cli", ChatID: "-100"}, "-100", true},
	} {
		if got := d.TargetAllowed(c.t, c.origin); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if got, ok := d.OwnerFor(ctx, "6"); !ok || got != tg("6") {
		t.Fatal("the job maker gets the output:", got, ok)
	}
	if got, ok := d.OwnerFor(ctx, ""); !ok || got != tg("5") {
		t.Fatal("a job with no user goes to the owner chat:", got, ok)
	}
	want := "⚠️ The job **news\\_digest** sends to the group -100, which is not in telegram.allowed_chats, " +
		"so this output comes to you. Add the group to telegram.allowed_chats and restart, or change the target " +
		"of the job on the dashboard. To stop the job, delete it with /jobs."
	if got := d.RefusedNote(ctx, cron.Job{ID: "j1", Name: "news_digest"}, tg("-100")); got != want {
		t.Fatalf("%q", got)
	}
}

// An empty telegram.allowed_chats and telegram.guest_mode permit the origin group.
func TestCronTargetRuleOpenCases(t *testing.T) {
	for name, lists := range map[string]string{
		"empty list": "",
		"guest mode": "  allowed_chats: [\"-200\"]\n  guest_mode: true\n",
	} {
		t.Run(name, func(t *testing.T) {
			url, _ := ownerBot(t)
			a := gatewayApp(t, url, ownerTelegram+"  allowed_users: [\"5\"]\n"+lists)
			if _, err := a.AddTelegram(ctx); err != nil {
				t.Fatal(err)
			}
			if !a.Sched.Deliver.TargetAllowed(cron.Target{Source: "telegram", ChatID: "-100"}, "-100") {
				t.Fatal("the rule must permit the origin group")
			}
		})
	}
}

// The note escapes the job name and the group title. The held text is plain, as the card.
func TestCronRefusedNoteEscapes(t *testing.T) {
	want := "⚠️ The job **news\\_digest\\*** sends to the group Ops \\`team\\`, which is not in " +
		"telegram.allowed_chats, so this output comes to you. Add the group to telegram.allowed_chats and " +
		"restart, or change the target of the job on the dashboard. To stop the job, delete it with /jobs."
	if got := cronRefusedNote("news_digest*", "Ops `team`"); got != want {
		t.Fatalf("%q", got)
	}
	if got := heldRefusedText("Ops_team"); got != "the group Ops_team is not in telegram.allowed_chats" {
		t.Fatalf("%q", got)
	}
}

// A held row for a group out of the list is refused for good. The row of a deleted job is
// checked by its target only. An explicit target of a job is sent.
func TestSendHeldChecksTheTarget(t *testing.T) {
	url, calls := ownerBot(t)
	a := gatewayApp(t, url, ownerTelegram+"  allowed_users: [\"5\"]\n  allowed_chats: [\"-200\"]\n")
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	j, err := a.Cron.Create(ctx, cron.Job{Name: "n", Schedule: "every 2h", Prompt: "p", Enabled: true,
		Origin: cron.Origin{Source: "telegram", ChatID: "-100", UserID: "5"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct{ id, job, target string }{
		{"h1", j.ID, "telegram:-100"},   // the origin group of the job
		{"h2", "gone", "telegram:-300"}, // a deleted job: checked by the target only
		{"h3", j.ID, "telegram:-300"},   // an explicit target of the job
	} {
		if err := a.Sched.Deliver.Held.Insert(ctx, cron.HeldSend{ID: r.id, Kind: "hold", JobID: r.job,
			Target: r.target, TargetTitle: "Family_ops", Text: "report", Reason: "r", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"h1", "h2"} {
		got, err := a.resolveHeld(ctx, id, "post")
		if !errors.Is(err, cron.ErrHeldRefused) ||
			got != "Not sent: the group Family_ops is not in telegram.allowed_chats. Drop it." {
			t.Fatalf("%s: %q %v", id, got, err)
		}
		if _, ok, err := a.Sched.Deliver.Held.Get(ctx, id); err != nil || !ok {
			t.Fatalf("%s: a refused row stays until Drop: %v %v", id, ok, err)
		}
	}
	for _, c := range calls() {
		if strings.Contains(c, `"chat_id":-100`) || strings.Contains(c, `"chat_id":-300`) {
			t.Fatal("a refused row must not go out:", c)
		}
	}
	if got, err := a.resolveHeld(ctx, "h3", "post"); err != nil || got != "Sent." {
		t.Fatal(got, err)
	}
}
