package telegram

import (
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
)

// TestOwnerByUserChecksListsBeforePairing checks that a user in an allow list causes no
// pairing query, and that Authorize and IsOwner agree in each case.
func TestOwnerByUserChecksListsBeforePairing(t *testing.T) {
	cases := []struct {
		name      string
		set       func(c *config.TelegramConfig)
		n         Normalized
		paired    bool
		nilPair   bool
		wantOwner bool
		wantCalls int
	}{
		{"allowed user in a DM", func(c *config.TelegramConfig) { c.AllowedUsers = []string{"5"} }, dmFrom("5"), false, false, true, 0},
		{"allowed user in a group", func(c *config.TelegramConfig) { c.AllowedUsers = []string{"5"} }, groupFrom("-100", "5"), false, false, true, 0},
		{"star in allowed users", func(c *config.TelegramConfig) { c.AllowedUsers = []string{"*"} }, dmFrom("6"), false, false, true, 0},
		{"group user in a group", func(c *config.TelegramConfig) { c.GroupAllowedUsers = []string{"7"} }, groupFrom("-100", "7"), false, false, true, 0},
		{"group user in a DM", func(c *config.TelegramConfig) { c.GroupAllowedUsers = []string{"7"} }, dmFrom("7"), false, false, false, 1},
		{"group user in a DM, paired", func(c *config.TelegramConfig) { c.GroupAllowedUsers = []string{"7"} }, dmFrom("7"), true, false, true, 1},
		{"paired user not in a list", func(c *config.TelegramConfig) { c.AllowedUsers = []string{"5"} }, dmFrom("8"), true, false, true, 1},
		{"unknown user", func(c *config.TelegramConfig) { c.AllowedUsers = []string{"5"} }, dmFrom("9"), false, false, false, 1},
		{"no user id", func(c *config.TelegramConfig) { c.AllowedUsers = []string{"*"} }, groupFrom("-100", ""), true, false, false, 0},
		{"allow all users", func(c *config.TelegramConfig) { c.AllowAllUsers = true }, dmFrom("9"), false, false, true, 0},
		{"no pairing function", func(c *config.TelegramConfig) { c.AllowedUsers = []string{"5"} }, dmFrom("9"), false, true, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := config.Default().Telegram
			tc.set(&c)
			calls := 0
			var pair func(string) bool
			if !tc.nilPair {
				pair = func(string) bool { calls++; return tc.paired }
			}
			owner := IsOwner(c, tc.n, pair)
			if owner != tc.wantOwner || calls != tc.wantCalls {
				t.Fatalf("IsOwner: %v with %d pairing calls, want %v with %d", owner, calls, tc.wantOwner, tc.wantCalls)
			}
			calls = 0
			allowed := Authorize(c, tc.n, pair) == AuthAllow
			if allowed != owner || calls != tc.wantCalls {
				t.Fatalf("Authorize: allowed %v with %d pairing calls, want %v with %d", allowed, calls, owner, tc.wantCalls)
			}
		})
	}
}
