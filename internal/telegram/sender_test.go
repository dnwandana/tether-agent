package telegram

import (
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
)

// counter returns a pairing function that approves each user and counts its calls.
func counter(n *int) func(string) bool { return func(string) bool { *n++; return true } }

func TestSenderIsLazy(t *testing.T) {
	var q int
	s := &sender{cfg: config.TelegramConfig{}, n: Normalized{Kind: KindDM, UserID: "6"}, pair: counter(&q)}
	if q != 0 {
		t.Fatal("no check runs before the first call")
	}
	if s.auth() != AuthAllow || q != 1 {
		t.Fatalf("the first auth call runs one pairing query, got %d", q)
	}
}

func TestSenderRunsEachCheckOnce(t *testing.T) {
	var q int
	s := &sender{cfg: config.TelegramConfig{}, n: Normalized{Kind: KindDM, UserID: "6"}, pair: counter(&q)}
	for range 3 {
		if s.auth() != AuthAllow || !s.owner() {
			t.Fatal("a paired user is authorized and an owner")
		}
	}
	if q != 2 {
		t.Fatalf("pairing queries %d, want 2 (one for each check)", q)
	}
}

func TestSenderOwnerFromTap(t *testing.T) {
	var q int
	s := &sender{cfg: config.TelegramConfig{}, n: Normalized{Kind: KindDM, UserID: "6"}, pair: counter(&q),
		ownerFn: func() bool { return false }}
	if s.owner() {
		t.Fatal("the owner function of the tap decides")
	}
	if q != 0 {
		t.Fatalf("pairing queries %d, want 0 for the owner check", q)
	}
}
