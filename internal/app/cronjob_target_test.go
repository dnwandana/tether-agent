package app

import (
	"testing"

	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/tools"
)

func TestCronJobToolTargetInfoWiring(t *testing.T) {
	to := cron.Target{Source: "telegram", ChatID: "-100", ThreadID: "9"}
	// The chat role has no Telegram client, so the tool gets no title.
	a := newApp(t)
	ct, _ := a.Registry.Get("cronjob")
	info := ct.(tools.CronJobTool).TargetInfo
	if info == nil {
		t.Fatal("the cronjob tool has no TargetInfo")
	}
	if got := info(ctx, to); got != (cron.TargetInfo{}) {
		t.Fatalf("with no Telegram client: %+v", got)
	}
	// With the Telegram channel, the tool gets the info of the delivery.
	url, _, _ := fakeBotAPI(t, true)
	g := gatewayApp(t, url, outboundTG)
	if _, err := g.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	ct, _ = g.Registry.Get("cronjob")
	got, want := ct.(tools.CronJobTool).TargetInfo(ctx, to), g.cronTargetInfo(ctx, to)
	if got != want || got.Kind != "topic" || got.Title == "" {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// 5 is in allowed_users, and 7 is an approved paired user.
	if _, err := g.DB.ExecContext(ctx, `INSERT INTO pairing(platform, user_id, user_name, code, status, created_at, expires_at, approved_at)
		VALUES('telegram', '7', 'p', '', 'approved', 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	for id, kind := range map[string]string{"5": "private chat of an owner", "7": "private chat of an owner", "6": "private chat of a member", "-100": "group"} {
		if got := ct.(tools.CronJobTool).TargetInfo(ctx, cron.Target{Source: "telegram", ChatID: id}); got.Kind != kind {
			t.Errorf("chat %s: got %q, want %q", id, got.Kind, kind)
		}
	}
}
