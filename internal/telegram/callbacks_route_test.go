package telegram

import (
	"context"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
)

func routeHarness(t *testing.T) *tgHarness {
	t.Helper()
	return harness(t, &tgProv{}, func(c *config.TelegramConfig) { c.AllowedUsers = []string{"5"} })
}

// pressOnce handles cq as one update and returns the texts of the answers. It fails when
// the press makes a Bot API call that is not one answerCallbackQuery.
func pressOnce(t *testing.T, h *tgHarness, cq CallbackQuery) []string {
	t.Helper()
	h.ch.handleUpdate(context.Background(), h.gw, Update{UpdateID: 1, CallbackQuery: &cq})
	for _, c := range h.api.all() {
		if c.Method != "answerCallbackQuery" {
			t.Fatalf("data %q: unexpected call %s", cq.Data, c.Method)
		}
	}
	return h.answers()
}

// Each row goes through h.ch.handleUpdate. Want exactly one answerCallbackQuery with the
// text want, and no other Bot API call.
func TestCallbackMalformedData(t *testing.T) {
	for _, tc := range []struct{ data, want string }{
		{"ob", ""}, {"ob:", ""}, {"ob:x:y", ""},
		{"hs:x", ""}, {"hs::s", ""},
		{"si:x", ""}, {"si::a", ""},
		{"ap:x", ""}, {"ap::once", ""},
		{"ask:x", ""}, {"ask::0", ""},
		{"cmd:abc:/help", invalidCallback}, {"cmd:5:", invalidCallback}, {"cmd:5:hello", invalidCallback},
		{"zz:1:2", ""},
	} {
		t.Run(tc.data, func(t *testing.T) {
			h := routeHarness(t)
			got := pressOnce(t, h, press(5, tc.data))
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("answers %q, want one %q", got, tc.want)
			}
		})
	}
}

// TestCallbackCheckOrder pins the first refusal of each prefix.
func TestCallbackCheckOrder(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *tgHarness) string // returns the callback data
		cq    func(data string) CallbackQuery
		want  string
	}{
		{"ob unknown id, user 9", func(h *tgHarness) string { return "ob:nope" },
			func(d string) CallbackQuery { return pressFrom(5, 9, d) }, originalGoneText},
		{"ob known id, user 9", obData,
			func(d string) CallbackQuery { return pressFrom(5, 9, d) }, notAuthorized},
		{"ob known id, user 5, other chat", obData,
			func(d string) CallbackQuery { return press(6, d) }, wrongChat},
		{"hs user 9, no held cards", func(h *tgHarness) string { return "hs:h1:s" },
			func(d string) CallbackQuery { return pressFrom(5, 9, d) }, notAuthorized},
		{"hs user 5, no held cards", func(h *tgHarness) string { return "hs:h1:s" },
			func(d string) CallbackQuery { return press(5, d) }, resolvedText},
		{"si user 9 in a group", func(h *tgHarness) string { return "si:i1:x" },
			func(d string) CallbackQuery { return cmdTap(-100, 9, 55, d) }, notAuthorized},
		{"si user 5, bad arg", func(h *tgHarness) string { return "si:i1:x" },
			func(d string) CallbackQuery { return press(5, d) }, invalidCallback},
		{"si user 5, unknown id", func(h *tgHarness) string { return "si:i1:a" },
			func(d string) CallbackQuery { return press(5, d) }, resolvedText},
		{"ap unknown id, user 9, other chat", func(h *tgHarness) string { return "ap:nope:once" },
			func(d string) CallbackQuery { return pressFrom(6, 9, d) }, resolvedText},
		{"ap pending id, user 9, other chat", apData,
			func(d string) CallbackQuery { return pressFrom(6, 9, d) }, wrongChat},
		{"ap pending id, user 9, same chat", apData,
			func(d string) CallbackQuery { return pressFrom(5, 9, d) }, notAuthorized},
		{"ap pending id, user 5, bad scope", func(h *tgHarness) string {
			return "ap:" + h.ch.UI.add(approvalPrefix, 5, "").id + ":zz"
		}, func(d string) CallbackQuery { return press(5, d) }, invalidCallback},
		{"ask pending id of user 5, user 6", func(h *tgHarness) string {
			h.ch.Cfg.AllowedUsers = []string{"5", "6"}
			p := h.ch.UI.add(askPrefix, 5, "", func(p *prompt) { p.userID = "5"; p.choices = []string{"a"}; p.picked = make([]bool, 1) })
			return "ask:" + p.id + ":0"
		}, func(d string) CallbackQuery { return pressFrom(5, 6, d) }, otherUserQuestion},
		{"cmd data of user 5, user 9", func(h *tgHarness) string { return encodeCmd("5", "/help") },
			func(d string) CallbackQuery { return pressFrom(5, 9, d) }, notAuthorized},
		{"cmd data of user 7, user 5", func(h *tgHarness) string { return encodeCmd("7", "/help") },
			func(d string) CallbackQuery { return press(5, d) }, otherUser},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := routeHarness(t)
			got := pressOnce(t, h, tc.cq(tc.setup(h)))
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("answers %q, want one %q", got, tc.want)
			}
		})
	}
}

// obData puts one held original with a note in chat 5 and returns its button data.
func obData(h *tgHarness) string {
	id := h.ch.Held.Put(5, "", "text", nil)
	h.ch.Held.setNote(id, 5, 101)
	return originalPrefix + ":" + id
}

// apData adds a pending approval in chat 5 and returns its button data.
func apData(h *tgHarness) string {
	return "ap:" + h.ch.UI.add(approvalPrefix, 5, "").id + ":once"
}

func TestTapChecksRunOnce(t *testing.T) {
	var auth, own int
	tp := &tap{cq: press(5, "ap:1:once"), kind: "ap", rest: "1:once", ctx: context.Background(),
		authFn:  func(context.Context, CallbackQuery) bool { auth++; return true },
		ownerFn: func(context.Context, CallbackQuery) bool { own++; return true }}
	for range 3 {
		if !tp.authorized() || !tp.owner() {
			t.Fatal("want true")
		}
	}
	if auth != 1 || own != 1 {
		t.Fatalf("auth %d, owner %d: want one query each", auth, own)
	}
}
