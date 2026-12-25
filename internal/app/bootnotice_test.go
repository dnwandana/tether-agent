package app

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/update"
)

// sendRecorder is a Telegram channel that records the texts that it sends.
type sendRecorder struct {
	mu   sync.Mutex
	sent map[gateway.Target]string
	n    int
	err  error
}

func (*sendRecorder) Name() string                                { return "telegram" }
func (*sendRecorder) Run(context.Context, *gateway.Gateway) error { return nil }
func (r *sendRecorder) Send(_ context.Context, to gateway.Target, m gateway.Outbound) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	if r.err != nil {
		return r.err
	}
	if r.sent == nil {
		r.sent = map[gateway.Target]string{}
	}
	r.sent[to] = m.Text
	return nil
}

// bootApp returns a gateway App with Telegram on, a recording channel, and a home chat.
func bootApp(t *testing.T, withHome bool) (*App, *sendRecorder) {
	t.Helper()
	a := gatewayApp(t, "", "")
	a.Cfg.Telegram.Enabled = true
	rec := &sendRecorder{}
	a.Gateway().Channels["telegram"] = rec
	if withHome {
		if err := a.DB.KVSet(ctx, "telegram.home_chat", "100"); err != nil {
			t.Fatal(err)
		}
	}
	return a, rec
}

func setNotify(t *testing.T, a *App, to gateway.Target, age time.Duration) {
	t.Helper()
	b, err := json.Marshal(restartNotify{Source: to.Source, ChatID: to.ChatID, ThreadID: to.ThreadID,
		At: time.Now().Add(-age).UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.DB.KVSet(ctx, RestartNotifyKey, string(b)); err != nil {
		t.Fatal(err)
	}
}

func TestBootNoticeMatrix(t *testing.T) {
	home := gateway.Target{Source: "telegram", ChatID: "100"}
	req := gateway.Target{Source: "telegram", ChatID: "42", ThreadID: "7"}
	cases := []struct {
		name          string
		notify        *gateway.Target
		last, version string
		want          map[gateway.Target]string
	}{
		{"restart, same version", &req, "0.6.4", "0.6.4",
			map[gateway.Target]string{req: "♻ The gateway restarted. Your session continues."}},
		{"restart, new version", &req, "0.6.3", "0.6.4", map[gateway.Target]string{
			req:  "♻ The gateway restarted on tether 0.6.4 (before: 0.6.3). Your session continues.",
			home: "♻ Tether updated from 0.6.3 to 0.6.4 and restarted."}},
		{"restart from the home chat, new version", &home, "0.6.3", "0.6.4", map[gateway.Target]string{
			home: "♻ The gateway restarted on tether 0.6.4 (before: 0.6.3). Your session continues."}},
		{"update only", nil, "0.6.3", "0.6.4",
			map[gateway.Target]string{home: "♻ Tether updated from 0.6.3 to 0.6.4 and restarted."}},
		{"nothing", nil, "0.6.4", "0.6.4", map[gateway.Target]string{}},
		{"first start", nil, "", "0.6.4", map[gateway.Target]string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, rec := bootApp(t, true)
			if err := a.DB.KVSet(ctx, "notice_default_modes", "1"); err != nil {
				t.Fatal(err)
			}
			if c.notify != nil {
				setNotify(t, a, *c.notify, time.Minute)
			}
			if c.last != "" {
				if err := a.DB.KVSet(ctx, LastVersionKey, c.last); err != nil {
					t.Fatal(err)
				}
			}
			a.BootNotice(ctx, c.version)
			rec.mu.Lock()
			got := maps.Clone(rec.sent)
			n := rec.n
			rec.mu.Unlock()
			if got == nil {
				got = map[gateway.Target]string{}
			}
			if !maps.Equal(got, c.want) || n != len(c.want) {
				t.Fatalf("sent %d: %q, want %q", n, got, c.want)
			}
			if _, ok, _ := a.DB.KVGet(ctx, RestartNotifyKey); ok {
				t.Fatal("restart notify is still set")
			}
			if v, _, _ := a.DB.KVGet(ctx, LastVersionKey); v != c.version {
				t.Fatalf("last version %q", v)
			}
		})
	}
}

const bootModesNotice = "🧭 **Approval modes**\n" +
	"The CLI, the dashboard, and your private chat run in /mode auto. A command runs there with no question. " +
	"A check model blocks a dangerous command that you did not ask for. " +
	"A change of the config, the database, the secrets, or a program start still asks. Groups stay guarded.\n\n" +
	"To ask each time, send /mode guarded. To change the default, set approvals.chat_mode: guarded in config.yaml, then restart."

const bootAutoNotice = "🧭 **Full mode is now auto mode**\n" +
	"A protected path no longer gives a card each time. A check model allows or blocks the command, " +
	"and you get a message for each block. A change of the config, the database, the secrets, or a program start still asks. " +
	"Send /mode to see the modes."

// autoKeySet reports whether the key of the auto mode notice is set.
func autoKeySet(t *testing.T, a *App) bool {
	t.Helper()
	_, ok, err := a.DB.KVGet(ctx, "notice_auto_mode")
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// ownerRec records the owner sends of an App. err is the result of each send.
type ownerRec struct {
	texts []string
	err   error
}

// recordOwner replaces the owner send of a with a recorder.
func recordOwner(a *App) *ownerRec {
	r := &ownerRec{}
	a.ownerSend = func(_ context.Context, text string) error {
		r.texts = append(r.texts, text)
		return r.err
	}
	return r
}

// modesKeySet reports whether the key of the modes notice is set.
func modesKeySet(t *testing.T, a *App) bool {
	t.Helper()
	_, ok, err := a.DB.KVGet(ctx, "notice_default_modes")
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestBootNoticeDefaultModes(t *testing.T) {
	home := gateway.Target{Source: "telegram", ChatID: "100"}
	req := gateway.Target{Source: "telegram", ChatID: "42", ThreadID: "7"}
	updated := "♻ Tether updated from 0.6.3 to 0.6.4 and restarted."
	restarted := "♻ The gateway restarted on tether 0.6.4 (before: 0.6.3). Your session continues."

	// An upgrade with no key: the notice is its own message to the owner. The lines get no suffix.
	a, rec := bootApp(t, true)
	own := recordOwner(a)
	setNotify(t, a, req, time.Minute)
	if err := a.DB.KVSet(ctx, LastVersionKey, "0.6.3"); err != nil {
		t.Fatal(err)
	}
	a.BootNotice(ctx, "0.6.4")
	if !slices.Equal(own.texts, []string{bootModesNotice}) || rec.sent[req] != restarted || rec.sent[home] != updated {
		t.Fatalf("owner %q, chats %q", own.texts, rec.sent)
	}
	if !modesKeySet(t, a) {
		t.Fatal("the key is not set after a send that worked")
	}
	// The next start sends no notice.
	a.BootNotice(ctx, "0.6.4")
	if len(own.texts) != 1 {
		t.Fatalf("second start: %q", own.texts)
	}

	// A new install (no last version) gets the notice.
	a, rec = bootApp(t, true)
	own = recordOwner(a)
	a.BootNotice(ctx, "0.6.4")
	if !slices.Equal(own.texts, []string{bootModesNotice}) || rec.n != 0 || !modesKeySet(t, a) {
		t.Fatalf("new install: %q %d", own.texts, rec.n)
	}

	// An install that has the two keys gets no notice.
	a, _ = bootApp(t, true)
	own = recordOwner(a)
	for _, k := range []string{"notice_default_modes", "notice_auto_mode"} {
		if err := a.DB.KVSet(ctx, k, "1"); err != nil {
			t.Fatal(err)
		}
	}
	a.BootNotice(ctx, "0.33.1")
	if len(own.texts) != 0 {
		t.Fatalf("keys set: %q", own.texts)
	}

	// With approvals.chat_mode: guarded, the text is false: no text, and the two keys are set.
	a, _ = bootApp(t, true)
	a.Cfg.Approvals.ChatMode = "guarded"
	own = recordOwner(a)
	a.BootNotice(ctx, "0.6.4")
	if len(own.texts) != 0 || !modesKeySet(t, a) || !autoKeySet(t, a) {
		t.Fatalf("guarded: %q", own.texts)
	}
}

// TestBootNoticeAutoMode covers the notice of the change from full to auto.
func TestBootNoticeAutoMode(t *testing.T) {
	oldInstall := func(chatMode string) (*App, *ownerRec) {
		t.Helper()
		a, _ := bootApp(t, true)
		a.Cfg.Approvals.ChatMode = chatMode
		if err := a.DB.KVSet(ctx, "notice_default_modes", "1"); err != nil {
			t.Fatal(err)
		}
		return a, recordOwner(a)
	}

	// A new install starts for the first time: one notice, with the auto text. The text
	// "Full mode is now auto mode" never goes to it.
	a, _ := bootApp(t, true)
	a.Cfg.Approvals.ChatMode = "auto"
	own := recordOwner(a)
	a.BootNotice(ctx, "0.36.0")
	if !slices.Equal(own.texts, []string{bootModesNotice}) || !modesKeySet(t, a) || !autoKeySet(t, a) {
		t.Fatalf("new install: %q", own.texts)
	}
	a.BootNotice(ctx, "0.36.0")
	if len(own.texts) != 1 {
		t.Fatalf("new install, second start: %q", own.texts)
	}

	// An install that got the old notice gets the new notice one time. The old spelling of
	// approvals.chat_mode counts as auto.
	for _, chatMode := range []string{"auto", "full"} {
		a, own = oldInstall(chatMode)
		a.BootNotice(ctx, "0.36.0")
		if !slices.Equal(own.texts, []string{bootAutoNotice}) || !autoKeySet(t, a) {
			t.Fatalf("chat_mode %s: %q", chatMode, own.texts)
		}
		a.BootNotice(ctx, "0.36.0")
		if len(own.texts) != 1 {
			t.Fatalf("chat_mode %s, second start: %q", chatMode, own.texts)
		}
	}

	// A guarded default with a stored row of the old spelling: the notice goes.
	a, own = oldInstall("guarded")
	if _, err := a.DB.ExecContext(ctx, "INSERT INTO chat_modes(scope, mode, set_at) VALUES ('telegram:1:0', 'full', 1)"); err != nil {
		t.Fatal(err)
	}
	a.BootNotice(ctx, "0.36.0")
	if !slices.Equal(own.texts, []string{bootAutoNotice}) || !autoKeySet(t, a) {
		t.Fatalf("stored row: %q", own.texts)
	}

	// A guarded default with no auto row: no text, and the key is set.
	a, own = oldInstall("guarded")
	a.BootNotice(ctx, "0.36.0")
	if len(own.texts) != 0 || !autoKeySet(t, a) {
		t.Fatalf("guarded: %q", own.texts)
	}

	// A send error keeps the key unset, and the next start sends again.
	a, own = oldInstall("auto")
	own.err = errors.New("boom")
	a.BootNotice(ctx, "0.36.0")
	if len(own.texts) != 1 || autoKeySet(t, a) {
		t.Fatalf("send error: %q", own.texts)
	}
	own.err = nil
	a.BootNotice(ctx, "0.36.0")
	if !slices.Equal(own.texts, []string{bootAutoNotice, bootAutoNotice}) || !autoKeySet(t, a) {
		t.Fatalf("retry: %q", own.texts)
	}

	// No owner chat keeps the key unset.
	a, own = oldInstall("auto")
	own.err = telegram.ErrNoOwnerChat
	a.BootNotice(ctx, "0.36.0")
	if len(own.texts) != 1 || autoKeySet(t, a) {
		t.Fatalf("no owner chat: %q", own.texts)
	}
}

func TestBootNoticeModesRetry(t *testing.T) {
	// A send error keeps the key unset, and the next start sends again.
	a, _ := bootApp(t, true)
	own := recordOwner(a)
	own.err = errors.New("boom")
	a.BootNotice(ctx, "0.6.4")
	if len(own.texts) != 1 || modesKeySet(t, a) {
		t.Fatalf("send error: %q", own.texts)
	}
	own.err = nil
	a.BootNotice(ctx, "0.6.4")
	if len(own.texts) != 2 || !modesKeySet(t, a) {
		t.Fatalf("retry: %q", own.texts)
	}

	// No owner chat (before the pairing) keeps the key unset.
	a, _ = bootApp(t, true)
	own = recordOwner(a)
	own.err = telegram.ErrNoOwnerChat
	a.BootNotice(ctx, "0.6.4")
	if len(own.texts) != 1 || modesKeySet(t, a) {
		t.Fatalf("no owner chat: %q", own.texts)
	}

	// With no hook and no Telegram channel, sendOwnerText gives ErrNoOwnerChat, and the key waits.
	a, _ = bootApp(t, true)
	if err := a.sendOwnerText(ctx, "x"); !errors.Is(err, telegram.ErrNoOwnerChat) {
		t.Fatal(err)
	}
	a.BootNotice(ctx, "0.6.4")
	if modesKeySet(t, a) {
		t.Fatal("a nil Telegram channel must keep the key unset")
	}
}

func TestBootNoticeOldRestartNotify(t *testing.T) {
	a, rec := bootApp(t, true)
	setNotify(t, a, gateway.Target{Source: "telegram", ChatID: "42"}, 11*time.Minute)
	if err := a.DB.KVSet(ctx, LastVersionKey, "0.6.4"); err != nil {
		t.Fatal(err)
	}
	a.BootNotice(ctx, "0.6.4")
	if rec.n != 0 {
		t.Fatalf("sent %q", rec.sent)
	}
	if _, ok, _ := a.DB.KVGet(ctx, RestartNotifyKey); ok {
		t.Fatal("restart notify is still set")
	}
}

func TestBootNoticeNoHomeChat(t *testing.T) {
	a, rec := bootApp(t, false)
	if err := a.DB.KVSet(ctx, LastVersionKey, "0.6.3"); err != nil {
		t.Fatal(err)
	}
	a.BootNotice(ctx, "0.6.4")
	if rec.n != 0 {
		t.Fatalf("sent %q", rec.sent)
	}
	if v, _, _ := a.DB.KVGet(ctx, LastVersionKey); v != "0.6.4" {
		t.Fatalf("last version %q", v)
	}
}

func TestBootNoticeSendFailure(t *testing.T) {
	a, rec := bootApp(t, true)
	rec.err = errors.New("boom")
	setNotify(t, a, gateway.Target{Source: "telegram", ChatID: "42"}, time.Minute)
	if err := a.DB.KVSet(ctx, LastVersionKey, "0.6.3"); err != nil {
		t.Fatal(err)
	}
	a.BootNotice(ctx, "0.6.4")
	if rec.n != 2 {
		t.Fatalf("sends %d", rec.n)
	}
	if _, ok, _ := a.DB.KVGet(ctx, RestartNotifyKey); ok {
		t.Fatal("restart notify is still set")
	}
	if v, _, _ := a.DB.KVGet(ctx, LastVersionKey); v != "0.6.4" {
		t.Fatalf("last version %q", v)
	}
}

func TestBootNoticeTelegramOff(t *testing.T) {
	a, rec := bootApp(t, true)
	a.Cfg.Telegram.Enabled = false
	if err := a.DB.KVSet(ctx, LastVersionKey, "0.6.3"); err != nil {
		t.Fatal(err)
	}
	a.BootNotice(ctx, "0.6.4")
	if rec.n != 0 {
		t.Fatalf("sent %q", rec.sent)
	}
	if v, _, _ := a.DB.KVGet(ctx, LastVersionKey); v != "0.6.4" {
		t.Fatalf("the version is saved also when Telegram is off: %q", v)
	}
}

func TestBootNoticeDashboardRestart(t *testing.T) {
	owner := gateway.Target{Source: "dashboard", ChatID: "owner"}
	home := gateway.Target{Source: "telegram", ChatID: "100"}
	for _, c := range []struct {
		name          string
		telegram      bool
		last, version string
		wantDash      string
		wantTG        map[gateway.Target]string
	}{
		{"same version, Telegram off", false, "0.6.4", "0.6.4",
			"♻ The gateway restarted. Your session continues.", map[gateway.Target]string{}},
		{"new version, Telegram off", false, "0.6.3", "0.6.4",
			"♻ The gateway restarted on tether 0.6.4 (before: 0.6.3). Your session continues.", map[gateway.Target]string{}},
		{"new version, Telegram on", true, "0.6.3", "0.6.4",
			"♻ The gateway restarted on tether 0.6.4 (before: 0.6.3). Your session continues.",
			map[gateway.Target]string{home: "♻ Tether updated from 0.6.3 to 0.6.4 and restarted."}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, tg := bootApp(t, true)
			a.Cfg.Telegram.Enabled = c.telegram
			dash := &sendRecorder{}
			a.Gateway().Channels["dashboard"] = dash
			setNotify(t, a, owner, time.Minute)
			if err := a.DB.KVSet(ctx, LastVersionKey, c.last); err != nil {
				t.Fatal(err)
			}
			// TestBootNoticeDefaultModes checks the paragraph of the new defaults.
			if err := a.DB.KVSet(ctx, defaultModesKey, "1"); err != nil {
				t.Fatal(err)
			}
			a.BootNotice(ctx, c.version)
			if dash.n != 1 || dash.sent[owner] != c.wantDash {
				t.Fatalf("dashboard got %d: %q, want %q", dash.n, dash.sent, c.wantDash)
			}
			got := maps.Clone(tg.sent)
			if got == nil {
				got = map[gateway.Target]string{}
			}
			if !maps.Equal(got, c.wantTG) || tg.n != len(c.wantTG) {
				t.Fatalf("telegram got %d: %q, want %q", tg.n, got, c.wantTG)
			}
			if _, ok, _ := a.DB.KVGet(ctx, RestartNotifyKey); ok {
				t.Fatal("restart notify is still set")
			}
			if v, _, _ := a.DB.KVGet(ctx, LastVersionKey); v != c.version {
				t.Fatalf("last version %q", v)
			}
		})
	}
}

// A restart from the dashboard, with the dashboard now off, sends nothing and clears the key.
func TestBootNoticeDashboardOff(t *testing.T) {
	a, tg := bootApp(t, false)
	a.Cfg.Telegram.Enabled = false
	setNotify(t, a, gateway.Target{Source: "dashboard", ChatID: "owner"}, time.Minute)
	a.BootNotice(ctx, "0.6.4")
	if tg.n != 0 {
		t.Fatalf("sent %q", tg.sent)
	}
	if _, ok, _ := a.DB.KVGet(ctx, RestartNotifyKey); ok {
		t.Fatal("restart notify is still set")
	}
	if v, _, _ := a.DB.KVGet(ctx, LastVersionKey); v != "0.6.4" {
		t.Fatalf("last version %q", v)
	}
}

const rollbackText = "⚠️ Tether rolled back to 0.26.1. Version 0.27.0 failed 3 starts. " +
	"tether update skips 0.27.0 now. Run tether update --tag 0.27.0 to try it again."

// writeRolledBack writes the rollback record that the start script of the unit leaves.
func writeRolledBack(t *testing.T, a *App, p update.Probation) {
	t.Helper()
	dir := update.StateDir(a.DataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rolled-back.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A rollback sends one notice to the home chat. With a version change it replaces the
// "updated" line, and with no version change it still goes out. The failed version goes
// into the skip list, and the record is removed.
func TestBootNoticeRollback(t *testing.T) {
	home := gateway.Target{Source: "telegram", ChatID: "100"}
	for _, c := range []struct{ name, last string }{
		{"the failed binary saved its version", "0.27.0"},
		{"no version change", "0.26.1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, rec := bootApp(t, true)
			if err := a.DB.KVSet(ctx, LastVersionKey, c.last); err != nil {
				t.Fatal(err)
			}
			writeRolledBack(t, a, update.Probation{From: "0.26.1", To: "0.27.0", At: time.Now().UnixMilli()})
			a.BootNotice(ctx, "0.26.1")
			if rec.n != 1 || rec.sent[home] != rollbackText {
				t.Fatalf("%d %v", rec.n, rec.sent)
			}
			skipped, err := update.ReadSkipped(a.DataDir)
			if err != nil || !slices.Equal(skipped, []string{"0.27.0"}) {
				t.Fatal(skipped, err)
			}
			if _, err := os.Stat(filepath.Join(update.StateDir(a.DataDir), "rolled-back.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("the record must be removed:", err)
			}
			// The next start sends no second notice.
			rec.n, rec.sent = 0, nil
			a.BootNotice(ctx, "0.26.1")
			if rec.n != 0 {
				t.Fatal(rec.sent)
			}
		})
	}
}

// A record whose version is not a version string sends no notice and adds no skip entry.
func TestBootNoticeRollbackBadVersion(t *testing.T) {
	a, rec := bootApp(t, true)
	if err := a.DB.KVSet(ctx, LastVersionKey, "0.26.1"); err != nil {
		t.Fatal(err)
	}
	writeRolledBack(t, a, update.Probation{From: "0.26.1", To: "0.27.0; rm -rf ~", At: 1})
	a.BootNotice(ctx, "0.26.1")
	if rec.n != 0 {
		t.Fatal(rec.sent)
	}
	if skipped, _ := update.ReadSkipped(a.DataDir); len(skipped) != 0 {
		t.Fatal(skipped)
	}
}

// probationOpen reports whether probation.json exists.
func probationOpen(t *testing.T, a *App) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(update.StateDir(a.DataDir), "probation.json"))
	return err == nil
}

// startProbation writes a probation from 0.26.1 to 0.27.0 into the data dir of a.
func startProbation(t *testing.T, a *App) {
	t.Helper()
	if err := update.WriteProbation(a.DataDir, update.Probation{From: "0.26.1", To: "0.27.0", At: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
}

// The first answered turn of the new release ends the probation. A gateway of another
// version leaves the files.
func TestProbationEndsAtTheFirstAnsweredTurn(t *testing.T) {
	a := gatewayApp(t, "", "")
	startProbation(t, a)
	a.StartProbation(ctx, "0.26.1")
	a.Gateway().Deps.TurnAnswered()
	if !probationOpen(t, a) {
		t.Fatal("a gateway of the old version must not end the probation")
	}
	b := gatewayApp(t, "", "")
	startProbation(t, b)
	b.StartProbation(ctx, "0.27.0")
	if !probationOpen(t, b) {
		t.Fatal("the probation must stay open until an event")
	}
	b.Gateway().Deps.TurnAnswered()
	if probationOpen(t, b) {
		t.Fatal("the first answered turn must end the probation")
	}
}

// 120 s after the start of the process end the probation. A long getMe outage in the
// probation makes the time pass before StartProbation, so the end comes at once.
func TestProbationEndsByTime(t *testing.T) {
	old := processStart
	t.Cleanup(func() { processStart = old })
	processStart = time.Now().Add(-3 * time.Minute)
	a := gatewayApp(t, "", "")
	startProbation(t, a)
	a.StartProbation(ctx, "0.27.0")
	if probationOpen(t, a) {
		t.Fatal("the probation must end at once after 120 s of the process")
	}

	b := gatewayApp(t, "", "")
	startProbation(t, b)
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	processStart = time.Now().Add(-probationWindow + 300*time.Millisecond)
	b.StartProbation(pctx, "0.27.0")
	if !probationOpen(t, b) {
		t.Fatal("the probation must stay open until the timer fires")
	}
	deadline := time.Now().Add(5 * time.Second)
	for probationOpen(t, b) {
		if time.Now().After(deadline) {
			t.Fatal("the timer must end the probation")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A clean stop of the new release ends the probation.
func TestProbationEndsAtACleanStop(t *testing.T) {
	a := gatewayApp(t, "", "")
	startProbation(t, a)
	a.EndProbation("0.26.1")
	if !probationOpen(t, a) {
		t.Fatal("another version must leave the files")
	}
	a.EndProbation("0.27.0")
	if probationOpen(t, a) {
		t.Fatal("a clean stop of the new release must end the probation")
	}
}

func TestModesNoticeOnceSharesKeys(t *testing.T) {
	keys := func(a *App) (def, auto bool) {
		t.Helper()
		return modesKeySet(t, a), autoKeySet(t, a)
	}
	// A new install: the first call is true and sets the two keys.
	a := newApp(t)
	d := a.Deps()
	if d.ModesNoticeOnce == nil {
		t.Fatal("Deps.ModesNoticeOnce is nil in the chat role")
	}
	if !d.ModesNoticeOnce(ctx) {
		t.Fatal("the first call must be true")
	}
	if def, auto := keys(a); !def || !auto {
		t.Fatal("the hook must set the two keys", def, auto)
	}
	if d.ModesNoticeOnce(ctx) {
		t.Fatal("the second call must be false")
	}

	// An install that got the old notice: the first call is true one time for the new key.
	a = newApp(t)
	if err := a.DB.KVSet(ctx, "notice_default_modes", "1"); err != nil {
		t.Fatal(err)
	}
	d = a.Deps()
	if !d.ModesNoticeOnce(ctx) {
		t.Fatal("the first call after the upgrade must be true")
	}
	if _, auto := keys(a); !auto {
		t.Fatal("the hook must set the key of the auto notice")
	}
	if d.ModesNoticeOnce(ctx) {
		t.Fatal("the second call must be false")
	}
}

// The CLI line does not stop the Telegram notice of an install that has an owner chat. Each of
// the two goes out one time.
func TestModesNoticeOnceKeepsTheOwnerNotice(t *testing.T) {
	for _, c := range []struct {
		name string
		old  bool // the install got the old default modes notice
		pair bool // the owner is a paired user, not an allowed_users entry
		want string
	}{
		{"an upgrade", true, false, bootAutoNotice},
		{"an upgrade with a paired owner", true, true, bootAutoNotice},
		{"a new install", false, false, bootModesNotice},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, _ := bootApp(t, true)
			a.Cfg.Telegram.AllowedUsers = []string{"100"}
			if c.pair {
				a.Cfg.Telegram.AllowedUsers = nil
				pair := &telegram.Pairing{DB: a.DB}
				code, _, err := pair.Request(ctx, "telegram", "100", "owner")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := pair.Approve(ctx, "telegram", code); err != nil {
					t.Fatal(err)
				}
			}
			if c.old {
				if err := a.DB.KVSet(ctx, defaultModesKey, "1"); err != nil {
					t.Fatal(err)
				}
			}
			own := recordOwner(a)
			d := a.Deps()
			if !d.ModesNoticeOnce(ctx) || d.ModesNoticeOnce(ctx) {
				t.Fatal("the CLI line must show one time")
			}
			a.BootNotice(ctx, "0.36.0")
			a.BootNotice(ctx, "0.36.0")
			if !slices.Equal(own.texts, []string{c.want}) {
				t.Fatalf("owner notices: %q", own.texts)
			}
			if d.ModesNoticeOnce(ctx) {
				t.Fatal("the CLI line must not show again")
			}
		})
	}
}

// TestBootNoticeModesWithApprovalsOff: with approvals.mode: off, no check runs, so the two
// notices promise no check model and no message for a block.
func TestBootNoticeModesWithApprovalsOff(t *testing.T) {
	for _, oldInstall := range []bool{false, true} {
		a, _ := bootApp(t, true)
		a.Cfg.Approvals.ChatMode, a.Cfg.Approvals.Mode = "auto", "off"
		title := "🧭 **Approval modes**\n"
		if oldInstall {
			title = "🧭 **Full mode is now auto mode**\n"
			if err := a.DB.KVSet(ctx, "notice_default_modes", "1"); err != nil {
				t.Fatal(err)
			}
		}
		own := recordOwner(a)
		a.BootNotice(ctx, "0.36.0")
		if len(own.texts) != 1 || !strings.HasPrefix(own.texts[0], title) ||
			!strings.Contains(own.texts[0], "no question and no check, because approvals.mode is off") ||
			strings.Contains(own.texts[0], "check model") || strings.Contains(own.texts[0], "still asks") {
			t.Fatalf("old install %v: %q", oldInstall, own.texts)
		}
	}
}
