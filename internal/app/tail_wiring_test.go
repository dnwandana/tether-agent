package app

import (
	"testing"

	"github.com/dnwandana/tether-agent/internal/sessions"
)

func TestTelegramTailWiring(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n  allowed_users: [\"5\"]\n")
	ch, err := a.AddTelegram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const s = "OPENAI_API_KEY=sk-proj-abcdefghijklmnopqrstuvwxyz0123"
	if ch.Redact == nil || ch.Redact(s) != a.Redactor.Redact(s) || ch.Redact(s) == s {
		t.Fatal("Channel.Redact must be the redactor of the app")
	}
	env := a.NewEnv(&sessions.Session{ID: "s1", Key: "telegram:dm:5", Source: "telegram", ChatID: "5", Kind: "chat"}, "telegram")
	if env.ChildTime == nil {
		t.Fatal("a Telegram env must have the child time")
	}
	env.ChildTime(1, "1/2", "terminal")() // no running turn: the stop does nothing
	if cli := a.NewEnv(&sessions.Session{ID: "s2", Key: "cli:t", Kind: "chat"}, "cli"); cli.ChildTime != nil {
		t.Fatal("the CLI shows no child time")
	}
}
