package telegram

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/dbtest"
)

// heldCards returns a channel whose held cards use a state.db with the hold row h1 and its run
// row 41 (delivery held).
func heldCards(t *testing.T) (*Channel, *HeldCards, *cron.Store, *fakeBot) {
	t.Helper()
	api := newFakeBot(t)
	d := dbtest.Open(t)
	if _, err := d.Exec(`INSERT INTO cron_runs (id, job_id, started_at, finished_at, status, delivery)
		VALUES (41, 'j1', 0, 0, 'ok', 'held')`); err != nil {
		t.Fatal(err)
	}
	if err := (&cron.HeldStore{DB: d}).Insert(context.Background(), cron.HeldSend{ID: "h1", Kind: "hold",
		JobID: "j1", RunID: 41, Target: "telegram:-100:7", TargetTitle: "Pricing team", Text: "the report",
		CardChat: "5", CardMsgID: 101, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	st := &cron.Store{DB: d, IsPrivate: cron.NeverPrivate}
	hc := &HeldCards{Jobs: st, C: api.client()}
	ch := &Channel{C: api.client(), Cfg: config.TelegramConfig{AllowedUsers: []string{"5"}}, HeldCards: hc}
	linkTapHooks(ch)
	return ch, hc, st, api
}

// heldState reports whether the row h1 exists, and returns the delivery of run 41.
func heldState(t *testing.T, st *cron.Store) (exists bool, delivery string) {
	t.Helper()
	_, ok, err := (&cron.HeldStore{DB: st.DB}).Get(context.Background(), "h1")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB.QueryRow(`SELECT delivery FROM cron_runs WHERE id = 41`).Scan(&delivery); err != nil {
		t.Fatal(err)
	}
	return ok, delivery
}

func pressUpdate(ch *Channel, chat int64, data string) {
	cq := press(chat, data)
	ch.handleUpdate(context.Background(), nil, Update{CallbackQuery: &cq})
}

func TestHeldCardText(t *testing.T) {
	_, hc, _, api := heldCards(t)
	card := HeldCard{ID: "h1", Kind: "hold", JobName: "competitor-prices", TargetTitle: "Pricing team", TargetKind: "group",
		Reason:  "the run read pastebin.com, and the text holds a secret. The purpose names neither.",
		Sources: []string{"web_fetch", "terminal:curl"}, Text: "**the report**"}
	id, err := hc.Post(context.Background(), 5, card)
	if err != nil || id == 0 {
		t.Fatal(id, err)
	}
	c := api.lastCall("sendMessage")
	want := "⏸️ Held: job \"competitor-prices\"\nTo: \"Pricing team\" (group)\n" +
		"Guard: the run read pastebin.com, and the text holds a secret. The purpose names neither.\n" +
		"Read: web_fetch, terminal:curl\n—\n**the report**"
	if c.Body["text"] != want || c.Body["parse_mode"] != nil {
		t.Fatalf("%q %v", c.Body["text"], c.Body["parse_mode"])
	}
	texts, data := keyboardOf(api, 0)
	if !reflect.DeepEqual(texts, []string{"❌ Drop", "✅ Send to \"Pricing team\""}) ||
		!reflect.DeepEqual(data, []string{"hs:h1:d", "hs:h1:s"}) || keyboardRows(api) != 2 {
		t.Fatal(texts, data)
	}
	card.Text = strings.Repeat("a", 3600)
	if _, err := hc.Post(context.Background(), 5, card); err != nil {
		t.Fatal(err)
	}
	got := api.lastCall("sendMessage").Body["text"].(string)
	if !strings.HasSuffix(got, "—\n"+strings.Repeat("a", 3500)+"\n(cut; the full text goes to the target)") {
		t.Fatalf("%q", got[len(got)-80:])
	}
	note := HeldCard{ID: "o1", Kind: "original", Text: "🛡️ Job \"spend-report\": I masked 1 item in the delivery to \"Family\":\n• card ••••1111"}
	if _, err := hc.Post(context.Background(), 5, note); err != nil {
		t.Fatal(err)
	}
	if got := api.lastCall("sendMessage").Body["text"]; got != note.Text {
		t.Fatalf("%q", got)
	}
	texts, data = keyboardOf(api, 2)
	if !reflect.DeepEqual(texts, []string{"✅ Post the full text there"}) || !reflect.DeepEqual(data, []string{"hs:o1:s"}) {
		t.Fatal(texts, data)
	}
}

func TestHeldCardSendErrorPutsRowBack(t *testing.T) {
	ch, hc, st, api := heldCards(t)
	var sends atomic.Int32
	hc.Send = func(context.Context, cron.HeldSend) error {
		sends.Add(1)
		return &APIError{Code: 403, Description: "Forbidden: bot was blocked by the user"}
	}
	pressUpdate(ch, 5, "hs:h1:s")
	edit := api.lastCall("editMessageText")
	if edit.Body["text"] != "Not sent: telegram API error 403: Forbidden: bot was blocked by the user. Tap Send to try again." ||
		edit.Body["reply_markup"] == nil {
		t.Fatalf("%v", edit.Body)
	}
	if ok, del := heldState(t, st); !ok || del != "held" {
		t.Fatal("the row must come back, and the run row must not change")
	}
	hc.Send = func(_ context.Context, h cron.HeldSend) error {
		if h.Target != "telegram:-100:7" || h.Text != "the report" || h.Kind != "hold" {
			t.Errorf("%q %q %q", h.Target, h.Text, h.Kind)
		}
		return nil
	}
	pressUpdate(ch, 5, "hs:h1:s")
	if e := api.lastCall("editMessageText"); e.Body["text"] != "Sent." || e.Body["reply_markup"] != nil {
		t.Fatalf("%v", e.Body)
	}
	if ok, del := heldState(t, st); ok || del != "sent" || sends.Load() != 1 {
		t.Fatal(ok, del)
	}
}

// A refused send is final: the card shows the text with only the Drop button.
func TestHeldCardRefusedShowsOnlyDrop(t *testing.T) {
	ch, hc, st, api := heldCards(t)
	hc.Send = func(context.Context, cron.HeldSend) error {
		return cron.HeldRefused("the group Pricing team is not in telegram.allowed_chats")
	}
	pressUpdate(ch, 5, "hs:h1:s")
	edit := api.lastCall("editMessageText")
	if edit.Body["text"] != "Not sent: the group Pricing team is not in telegram.allowed_chats. Drop it." {
		t.Fatalf("%v", edit.Body)
	}
	rm, _ := edit.Body["reply_markup"].(map[string]any)
	rows, _ := rm["inline_keyboard"].([]any)
	if len(rows) != 1 {
		t.Fatalf("%v", rm)
	}
	row, _ := rows[0].([]any)
	if len(row) != 1 || row[0].(map[string]any)["text"] != "❌ Drop" || row[0].(map[string]any)["callback_data"] != "hs:h1:d" {
		t.Fatalf("%v", rm)
	}
	if ok, del := heldState(t, st); !ok || del != "held" {
		t.Fatal("the row stays until Drop, and the run row does not change")
	}
	pressUpdate(ch, 5, "hs:h1:d")
	if e := api.lastCall("editMessageText"); e.Body["text"] != "Dropped." {
		t.Fatalf("%v", e.Body)
	}
	if ok, del := heldState(t, st); ok || del != "dropped" {
		t.Fatal(ok, del)
	}
}

func TestHeldCardTwoTapsSendOnce(t *testing.T) {
	ch, hc, _, _ := heldCards(t)
	var sends atomic.Int32
	hc.Send = func(context.Context, cron.HeldSend) error { sends.Add(1); return nil }
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { pressUpdate(ch, 5, "hs:h1:s") })
	}
	wg.Wait()
	if sends.Load() != 1 {
		t.Fatalf("%d sends", sends.Load())
	}
}

func TestHeldCardDropAndChecks(t *testing.T) {
	ch, hc, st, api := heldCards(t)
	hc.Send = func(context.Context, cron.HeldSend) error { t.Error("no send"); return nil }
	// Not the chat of the card: the row stays.
	pressUpdate(ch, 6, "hs:h1:d")
	if ok, _ := heldState(t, st); !ok || api.lastCall("answerCallbackQuery").Body["text"] != wrongChat {
		t.Fatal("a tap in another chat changes nothing")
	}
	// Not an owner: no claim.
	cq := pressFrom(5, 9, "hs:h1:d")
	ch.handleUpdate(context.Background(), nil, Update{CallbackQuery: &cq})
	if ok, _ := heldState(t, st); !ok || api.lastCall("answerCallbackQuery").Body["text"] != notAuthorized {
		t.Fatal("a tap of a user who is not an owner changes nothing")
	}
	pressUpdate(ch, 5, "hs:h1:d")
	if e := api.lastCall("editMessageText"); e.Body["text"] != "Dropped." || e.Body["reply_markup"] != nil {
		t.Fatalf("%v", e.Body)
	}
	if ok, del := heldState(t, st); ok || del != "dropped" {
		t.Fatal(ok, del)
	}
	pressUpdate(ch, 5, "hs:h1:s")
	if got := api.lastCall("answerCallbackQuery").Body["text"]; got != resolvedText {
		t.Fatalf("%q", got)
	}
}

// A tap that resolves a held send calls OnResolved once with the id. A nil OnResolved is safe.
func TestHeldCardOnResolved(t *testing.T) {
	ch, hc, _, _ := heldCards(t)
	hc.Send = func(context.Context, cron.HeldSend) error { return nil }
	var ids []string
	hc.OnResolved = func(id string) { ids = append(ids, id) }
	pressUpdate(ch, 5, "hs:h1:s")
	pressUpdate(ch, 5, "hs:h1:s")
	if !reflect.DeepEqual(ids, []string{"h1"}) {
		t.Fatal(ids)
	}
	ch2, hc2, _, _ := heldCards(t)
	hc2.Send = func(context.Context, cron.HeldSend) error { return nil }
	pressUpdate(ch2, 5, "hs:h1:d")
}
