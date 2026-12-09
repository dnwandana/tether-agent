package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/tools"
)

const outboundTG = "telegram:\n  enabled: true\n  bot_token: T\n  allowed_users: [\"5\"]\n" +
	"outbound:\n  private_chats: [\"-1007\"]\n"

func TestCronDelivererWiring(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, outboundTG)
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	d := a.Sched.Deliver
	if d.IsPrivate == nil || d.Scan == nil || d.Hold == nil || d.Note == nil || d.TargetInfo == nil ||
		d.LogDecision == nil || d.Held == nil || a.Sched.Sweep == nil || d.Guard == nil || a.Gate.Guard == nil {
		t.Fatalf("%+v", d)
	}
	// SendGuard holds a func field, so the two interface values cannot use ==.
	if reflect.TypeOf(d.Guard) != reflect.TypeOf(a.Gate.Guard) {
		t.Fatalf("guard %T, gate %T", d.Guard, a.Gate.Guard)
	}
	for _, tc := range []struct {
		t    cron.Target
		want bool
	}{
		{cron.Target{Source: "telegram", ChatID: "5"}, true},
		{cron.Target{Source: "telegram", ChatID: "6"}, false},
		{cron.Target{Source: "telegram", ChatID: "-100", ThreadID: "9"}, false},
		{cron.Target{Source: "telegram", ChatID: "-1007"}, true},
		{cron.Target{}, false},
		{cron.Target{ChatID: "5"}, false},
	} {
		if got := d.IsPrivate(ctx, tc.t); got != tc.want {
			t.Errorf("deliverer %+v: %v", tc.t, got)
		}
		if got := a.Cron.IsPrivate(ctx, tc.t); got != tc.want {
			t.Errorf("store %+v: %v", tc.t, got)
		}
	}
	masked, f := d.Scan("Card 4111 1111 1111 1111 for the hotel.", nil)
	if len(f) != 1 || f[0].Kind != "card" || !strings.Contains(masked, "[card ••••1111]") || strings.Contains(masked, "4111 1111") {
		t.Fatal(masked, f)
	}
	// The fake API answers getChat with "true", so the title is the chat id.
	if got := d.TargetInfo(ctx, cron.Target{Source: "telegram", ChatID: "-100", ThreadID: "9"}); got != (cron.TargetInfo{Kind: "topic", Title: "-100"}) {
		t.Fatalf("%+v", got)
	}
	if got := d.TargetInfo(ctx, cron.Target{Source: "telegram", ChatID: "6"}); got != (cron.TargetInfo{Kind: "private chat of a member", Title: "6"}) {
		t.Fatalf("%+v", got)
	}
}

func TestTelegramOutboundWiring(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n  allowed_users: [\"5\"]\n"+
		"outbound:\n  private_chats: [\"-1001234567890\"]\n")
	ch, err := a.AddTelegram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Outbound == nil || ch.Partial == nil || ch.HeldCards == nil {
		t.Fatalf("%+v", ch)
	}
	masked, f := ch.Outbound("", -100, "Card 4111 1111 1111 1111.")
	if len(f) != 1 || !strings.Contains(masked, "[card ••••1111]") {
		t.Fatal(masked, f)
	}
	if !ch.PrivateChat(-1001234567890) || !ch.PrivateChat(5) || ch.PrivateChat(-100) {
		t.Fatal("private chat rule")
	}
	off := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n  allowed_users: [\"5\"]\noutbound:\n  scan: false\n")
	ch2, err := off.AddTelegram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ch2.Outbound != nil {
		t.Fatal("outbound.scan false needs a nil Outbound")
	}
}

func TestCronDelivererScanOff(t *testing.T) {
	a := gatewayApp(t, "", "outbound:\n  scan: false\n  guard: false\n")
	if a.Sched.Deliver.Scan != nil || a.Sched.Deliver.Guard != nil {
		t.Fatalf("%+v", a.Sched.Deliver)
	}
}

func TestStoreIsPrivateInChatRole(t *testing.T) {
	a := newApp(t)
	if a.Cron.IsPrivate == nil {
		t.Fatal("the chat role needs the draft-only check too")
	}
	if !a.Cron.IsPrivate(ctx, cron.Target{Source: "cli"}) || !a.Cron.IsPrivate(ctx, cron.Target{Source: "local"}) ||
		a.Cron.IsPrivate(ctx, cron.Target{}) ||
		a.Cron.IsPrivate(ctx, cron.Target{Source: "telegram", ChatID: "-100"}) {
		t.Fatal("cli and local are private; a group and an empty source are not")
	}
}

func TestChatTitlesCache(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":-100,"type":"supergroup","title":"Family"}}`))
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	c := telegram.NewChatTitles(&telegram.Client{Token: "T", BaseURL: srv.URL}, nil)
	c.Now = func() time.Time { return now }
	for range 2 {
		if got := targetInfo(ctx, cron.Target{Source: "telegram", ChatID: "-100"}, c); got != (cron.TargetInfo{Kind: "group", Title: "Family"}) {
			t.Fatalf("%+v", got)
		}
	}
	if n.Load() != 1 {
		t.Fatalf("%d getChat calls in 1 h, want 1", n.Load())
	}
	now = now.Add(61 * time.Minute)
	targetInfo(ctx, cron.Target{Source: "telegram", ChatID: "-100"}, c)
	if n.Load() != 2 {
		t.Fatalf("an old title must be fetched again: %d calls", n.Load())
	}
}

func TestCronNoteText(t *testing.T) {
	n := cron.Note{Job: cron.Job{Name: "spend-report"}, Target: cron.Target{Source: "telegram", ChatID: "-100"},
		TargetTitle: "Family", Findings: []security.Finding{{Kind: "card", Label: "[card ••••1111]"}}}
	if got, want := cronNoteText(n), "🛡️ Job \"spend-report\": I masked 1 item in the delivery to \"Family\":\n• card ••••1111"; got != want {
		t.Fatalf("%q", got)
	}
	n.TargetTitle = ""
	n.Findings = append(n.Findings, security.Finding{Kind: "secret", Label: "«PYPI_TOKEN»"},
		security.Finding{Kind: "phone", Label: "[phone +94•••••4567]"})
	want := "🛡️ Job \"spend-report\": I masked 3 items in the delivery to \"-100\":\n" +
		"• card ••••1111\n• secret «PYPI_TOKEN»\n• phone +94•••••4567"
	if got := cronNoteText(n); got != want {
		t.Fatalf("%q", got)
	}
}

func TestCronLogDecision(t *testing.T) {
	a := gatewayApp(t, "", "")
	j := cron.Job{Name: "competitor-prices", Origin: cron.Origin{Source: "telegram", ChatID: "-100", ThreadID: "9"}}
	a.Sched.Deliver.LogDecision(ctx, j, security.DecisionBlocked, "the run read pastebin.com")
	rows, err := a.Gate.ListLog(ctx, "", true, 10)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	r := rows[0]
	if r.Source != "model-guard" || r.Decision != "blocked" || r.Tool != "cron_delivery" ||
		r.Preview != "the run read pastebin.com" || r.Scope != gateway.ScopeFor("telegram", "-100", "9") {
		t.Fatalf("%+v", r)
	}
}

func TestSweepHeldExpires(t *testing.T) {
	url, calls, mu := fakeBotAPI(t, true)
	a := gatewayApp(t, url, outboundTG)
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	j, err := a.Cron.Create(ctx, cron.Job{Name: "n", Schedule: "every 2h", Prompt: "p", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := a.Cron.MarkRun(ctx, j.ID, cron.RunRecord{Status: "ok", LastStatus: "ok", Delivery: cron.DeliveryHeld,
		RanAt: now, FinishedAt: now}); err != nil {
		t.Fatal(err)
	}
	runs, err := a.Cron.Runs(ctx, j.ID, 1, 0)
	if err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	held := a.Sched.Deliver.Held
	if err := held.Insert(ctx, cron.HeldSend{ID: "h1", Kind: "hold", JobID: j.ID, RunID: runs[0].ID,
		Target: "telegram:-100", TargetTitle: "Family", Text: "report", Reason: "r", CardChat: "5", CardMsgID: 7,
		CreatedAt: now.Add(-25 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	a.Sched.Sweep(context.Background())
	if _, ok, err := held.Claim(ctx, "h1"); ok || err != nil {
		t.Fatal("the sweep must claim the old row:", ok, err)
	}
	if runs, _ := a.Cron.Runs(ctx, j.ID, 1, 0); runs[0].Delivery != cron.DeliveryExpired {
		t.Fatalf("%+v", runs[0])
	}
	mu.Lock()
	sent := strings.Join(*calls, " ")
	mu.Unlock()
	if !strings.Contains(sent, "editMessageText") {
		t.Fatal(sent)
	}
}

func TestDraftOnlyAppWiring(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, outboundTG)
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	to, ok := a.Sched.Deliver.OwnerHome(ctx)
	if !ok || to != (cron.Target{Source: "telegram", ChatID: "5"}) {
		t.Fatal(to, ok)
	}
	ct, _ := a.Registry.Get("cronjob")
	pt := ct.(tools.CronJobTool).PrivateTarget
	if pt == nil {
		t.Fatal("the cronjob tool has no PrivateTarget")
	}
	dm, err := a.Store.Create(ctx, sessions.Session{Key: "telegram:dm:5", Source: "telegram", ChatID: "5", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	group, err := a.Store.Create(ctx, sessions.Session{Key: "telegram:group:-100", Source: "telegram", ChatID: "-100", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sess    *sessions.Session
		deliver string
		want    bool
	}{
		{dm, "", true},
		{dm, "origin", true},
		{group, "", false},
		{group, "local", true},
		{dm, "telegram:-100", false},
		{group, "telegram:5", true},
	} {
		if got := pt(ctx, a.NewEnv(tc.sess, "telegram"), tc.deliver); got != tc.want {
			t.Errorf("%s %q: %v", tc.sess.Key, tc.deliver, got)
		}
	}
	if !pt(ctx, a.NewEnv(nil, "cli"), "") {
		t.Fatal("a CLI job is checked again at the run")
	}
	// A cronjob call with no channel counts as local, as before.
	if !pt(ctx, a.NewEnv(nil, ""), "") {
		t.Fatal("an empty channel is local for the draft-only check")
	}
	// A draft-only turn hides each built-in tool that is not allowed in such a run.
	removed := cronRemoved(cron.CronTurn{RemoveTools: []string{"cronjob", "clarify"}, DraftOnly: true})
	for _, name := range []string{"cronjob", "clarify", "acp_delegate", "terminal", "execute_code", "delegate_task",
		"web_fetch", "browser_navigate", "browser_read", "browser_take_screenshot", "browser_click", "browser_fill",
		"browser_run_js", "browser_cookies", "request_secret"} {
		if !slices.Contains(removed, name) {
			t.Errorf("%s is not removed: %v", name, removed)
		}
	}
	for _, name := range []string{"read_file", "write_file", "patch", "memory", "web_search", "view_image", "skill_manage"} {
		if slices.Contains(removed, name) {
			t.Errorf("%s must stay: %v", name, removed)
		}
	}
	// A normal turn removes only the tools of the run and acp_delegate.
	normal := cronRemoved(cron.CronTurn{RemoveTools: []string{"cronjob", "clarify"}})
	if !slices.Equal(normal, []string{"cronjob", "clarify", "acp_delegate"}) {
		t.Fatalf("%v", normal)
	}
}

// The owner note of a masked cron delivery has no sound when the delivery has no sound.
func TestCronNoteNoSound(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "getMe":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":99,"is_bot":true,"username":"tether_bot"}}`))
		case "sendMessage":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			mu.Lock()
			bodies = append(bodies, b)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7,"chat":{"id":5}}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	t.Cleanup(srv.Close)
	a := gatewayApp(t, srv.URL, outboundTG)
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	for _, quiet := range []bool{false, true} {
		n := cron.Note{Job: cron.Job{ID: "j1", Name: "prices"}, Target: cron.Target{Source: "telegram", ChatID: "-100"},
			TargetTitle: "Pricing team", Findings: []security.Finding{{Kind: "card", Label: "[card ••••1111]"}}, NoSound: quiet}
		if err := a.sendCronNote(ctx, n); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		last := bodies[len(bodies)-1]
		mu.Unlock()
		if (last["disable_notification"] == true) != quiet {
			t.Fatalf("quiet %v: %v", quiet, last)
		}
	}
}

// The dashboard resolves a held send with the shared function, and the Telegram card changes.
func TestResolveHeldEditsTelegramCard(t *testing.T) {
	url, calls, mu := fakeBotAPI(t, true)
	a := gatewayApp(t, url, outboundTG)
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	j, err := a.Cron.Create(ctx, cron.Job{Name: "n", Schedule: "every 2h", Prompt: "p", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Sched.Deliver.Held.Insert(ctx, cron.HeldSend{ID: "h1", Kind: "hold", JobID: j.ID,
		Target: "telegram:-100", TargetTitle: "Family", Text: "report", Reason: "r", CardChat: "5", CardMsgID: 7,
		CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.resolveHeld(ctx, "h1", "drop"); err != nil || got != "Dropped." {
		t.Fatal(got, err)
	}
	mu.Lock()
	sent := strings.Join(*calls, " ")
	mu.Unlock()
	if !strings.Contains(sent, "editMessageText") {
		t.Fatal(sent)
	}
	if _, err := a.resolveHeld(ctx, "h1", "drop"); !errors.Is(err, cron.ErrHeldGone) {
		t.Fatal(err)
	}
}

// With Telegram off, Post is refused before the claim, and Drop still works.
func TestResolveHeldPostNeedsTelegram(t *testing.T) {
	a := gatewayApp(t, "", "")
	j, err := a.Cron.Create(ctx, cron.Job{Name: "n", Schedule: "every 2h", Prompt: "p", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := (&cron.HeldStore{DB: a.DB}).Insert(ctx, cron.HeldSend{ID: "h1", Kind: "hold", JobID: j.ID,
		Target: "telegram:-100", TargetTitle: "Family", Text: "report", Reason: "r", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.resolveHeld(ctx, "h1", "post"); err == nil ||
		err.Error() != "Telegram is off, so the text cannot be posted. Drop it, or turn Telegram on." {
		t.Fatal(err)
	}
	if got, err := a.resolveHeld(ctx, "h1", "drop"); err != nil || got != "Dropped." {
		t.Fatal(got, err)
	}
}

// resolveHeld sends held, so a page updates after a resolve that is not the dashboard route.
func TestResolveHeldPublishesHeld(t *testing.T) {
	a := gatewayApp(t, "", dashOn)
	if _, err := a.AddDashboard(ctx, DashboardFuncs{}); err != nil {
		t.Fatal(err)
	}
	j, err := a.Cron.Create(ctx, cron.Job{Name: "n", Schedule: "every 2h", Prompt: "p", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := (&cron.HeldStore{DB: a.DB}).Insert(ctx, cron.HeldSend{ID: "h1", Kind: "hold", JobID: j.ID,
		Target: "telegram:-100", TargetTitle: "Family", Text: "report", Reason: "r", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ev := dashEvents(t, a)
	if got, err := a.resolveHeld(ctx, "h1", "drop"); err != nil || got != "Dropped." {
		t.Fatal(got, err)
	}
	if e := waitDashEvent(t, ev, "held"); e.data != `{"id":"h1"}` {
		t.Fatal(e.data)
	}
}

// A new held send sends held after its card is posted.
func TestHoldDeliveryPublishesHeld(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, outboundTG+dashOn)
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AddDashboard(ctx, DashboardFuncs{}); err != nil {
		t.Fatal(err)
	}
	j, err := a.Cron.Create(ctx, cron.Job{Name: "n", Schedule: "every 2h", Prompt: "p", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	h := cron.HeldSend{ID: "h2", Kind: "hold", JobID: j.ID, Target: "telegram:-100", TargetTitle: "Family",
		Text: "report", Reason: "r", CreatedAt: time.Now()}
	if err := a.Sched.Deliver.Held.Insert(ctx, h); err != nil {
		t.Fatal(err)
	}
	ev := dashEvents(t, a)
	if err := a.holdDelivery(ctx, h, cron.HeldCardInfo{JobName: "n", TargetTitle: "Family", Reason: "r"}); err != nil {
		t.Fatal(err)
	}
	if e := waitDashEvent(t, ev, "held"); e.data != `{"id":"h2"}` {
		t.Fatal(e.data)
	}
}

func TestBootChatTitleFromChatSeen(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, outboundTG)
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Telegram.ChatSeen == nil {
		t.Fatal("AddTelegram must set ChatSeen")
	}
	if _, _, ok := a.bootChatTitle("-100", "7"); ok {
		t.Fatal("no name yet")
	}
	a.Telegram.ChatSeen(telegram.Chat{ID: -100, Type: "supergroup", Title: "Ops"}, 7, "Alerts", true)
	for thread, want := range map[string]string{"7": "Alerts", "0": "", "": ""} {
		if chat, topic, ok := a.bootChatTitle("-100", thread); !ok || chat != "Ops" || topic != want {
			t.Errorf("thread %q: %q %q %v", thread, chat, topic, ok)
		}
	}
	// A restart: a new cache with the same database.
	a.titles = telegram.NewChatTitles(a.titles.C, a.DB)
	if chat, topic, ok := a.bootChatTitle("-100", "7"); !ok || chat != "Ops" || topic != "Alerts" {
		t.Fatalf("after a restart: %q %q %v", chat, topic, ok)
	}
}

func TestNewSchedulerBuildsThroughNewDeliverer(t *testing.T) {
	a := gatewayApp(t, "", "")
	s, err := a.newScheduler()
	if err != nil || s.Deliver == nil || s.Deliver.IsPrivate == nil {
		t.Fatalf("%+v %v", s, err)
	}
	// A missing hook is an error at build.
	if _, err := cron.NewStore(cron.StoreDeps{DB: a.DB}); !errors.Is(err, cron.ErrIsPrivateRequired) {
		t.Fatal(err)
	}
}

// The dashboard reads the chat and topic names from the cache of the Telegram channel.
func TestDashboardChatTitleReadsCache(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, outboundTG)
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	a.titles.Put(telegram.Chat{ID: -100, Title: "Team"}, 7, "Ops", true)
	chat, topic, ok := a.bootChatTitle("-100", "7")
	if !ok || chat != "Team" || topic != "Ops" {
		t.Fatalf("%q %q %v", chat, topic, ok)
	}
}

func TestJobLogScope(t *testing.T) {
	for _, c := range []struct {
		origin cron.Origin
		want   string
	}{
		{cron.Origin{Source: "telegram", ChatID: "-1001", ThreadID: "42"}, "telegram:-1001:42"},
		{cron.Origin{Source: "telegram", ChatID: "-1001"}, "telegram:-1001:0"},
		{cron.Origin{Source: "telegram"}, ""},
		{cron.Origin{Source: "cli"}, ""},
	} {
		if got := jobLogScope(cron.Job{Origin: c.origin}); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.origin, got, c.want)
		}
	}
}
