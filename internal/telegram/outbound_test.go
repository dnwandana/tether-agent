package telegram

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
)

// outboundHarness is a harness whose channel masks each send to a chat with a negative id.
// It records the session id of each Outbound call.
func outboundHarness(t *testing.T, steps ...tgStep) (*tgHarness, func() []string) {
	t.Helper()
	h := harness(t, &tgProv{script: steps}, func(c *config.TelegramConfig) { c.AllowAllUsers = true })
	var mu sync.Mutex
	var ids []string
	h.ch.Outbound = func(sid string, _ int64, text string) (string, []security.Finding) {
		mu.Lock()
		ids = append(ids, sid)
		mu.Unlock()
		f := security.Scan(text, nil, nil)
		return security.RedactFindings(text, f), f
	}
	h.ch.PrivateChat = func(chat int64) bool { return chat > 0 }
	return h, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), ids...) }
}

// allTexts returns the text of each send and edit, without the MarkdownV2 markup.
func allTexts(h *tgHarness) string {
	var out []string
	for _, c := range h.api.all() {
		if s, ok := c.Body["text"].(string); ok {
			out = append(out, StripMarkdownV2(s))
		}
	}
	return strings.Join(out, "\n---\n")
}

func TestGroupAnswerIsMasked(t *testing.T) {
	h, ids := outboundHarness(t, tgStep{text: "Pay with 4111 1111 1111 1111 today."})
	h.update(group("how do I pay?"))
	h.waitIdle()
	got := allTexts(h)
	if strings.Contains(got, "4111") || !strings.Contains(got, "[card ••••1111]") {
		t.Fatalf("got:\n%s", got)
	}
	sess := h.session("telegram:group:-100:123")
	if !slices.Contains(ids(), sess.ID) {
		t.Fatalf("the scan did not get the session id %s: %v", sess.ID, ids())
	}
	// The transcript keeps the original answer.
	msgs := h.messages(sess)
	if last := msgs[len(msgs)-1].Msg.Content; !strings.Contains(last, "4111 1111 1111 1111") {
		t.Fatal(last)
	}
}

func TestPrivateAnswerIsNotMasked(t *testing.T) {
	h, ids := outboundHarness(t, tgStep{text: "Pay with 4111 1111 1111 1111 today."})
	h.update(dm("how do I pay?"))
	h.waitIdle()
	if got := allTexts(h); !strings.Contains(got, "4111 1111 1111 1111") {
		t.Fatalf("got:\n%s", got)
	}
	if len(ids()) != 0 {
		t.Fatal("a private chat is never scanned:", ids())
	}
}

func TestChannelSendMasks(t *testing.T) {
	h, _ := outboundHarness(t)
	text := "IBAN GB82 WEST 1234 5698 7654 32"
	if err := h.ch.Send(ctx, gateway.Target{Source: "telegram", ChatID: "-100"}, gateway.Outbound{Text: text}); err != nil {
		t.Fatal(err)
	}
	if got := StripMarkdownV2(h.api.lastText()); got != "IBAN [IBAN GB82••••5432]" {
		t.Fatal(got)
	}
	if err := h.ch.Send(ctx, gateway.Target{Source: "telegram", ChatID: "123"}, gateway.Outbound{Text: text}); err != nil {
		t.Fatal(err)
	}
	if got := StripMarkdownV2(h.api.lastText()); got != text {
		t.Fatal(got)
	}
}

func TestGroupAnswerHoldsFileWithFinding(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.txt")
	if err := os.WriteFile(report, []byte("Call +94 77 123 4567\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clean := filepath.Join(dir, "clean.txt")
	if err := os.WriteFile(clean, []byte("all good\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, _ := outboundHarness(t, tgStep{text: "Here.\nMEDIA:" + report + "\nMEDIA:" + clean})
	h.update(group("send the report"))
	h.waitIdle()
	if n := h.api.count("sendDocument"); n != 1 {
		t.Fatalf("only the clean file goes to the group: %d sends", n)
	}
}

func TestRendererMasksPreviews(t *testing.T) {
	h, _ := outboundHarness(t)
	r := h.ch.newRenderer(ctx, -100, "", false)
	r.SetSession("s1")
	if got := r.maskOut("echo +94 77 123 4567"); got != "echo [phone +94•••••4567]" {
		t.Fatal(got)
	}
	dm := h.ch.newRenderer(ctx, 123, "", true)
	if got := dm.maskOut("echo +94 77 123 4567"); got != "echo +94 77 123 4567" {
		t.Fatal(got)
	}
	var _ gateway.Renderer = r
}

func TestSendRawSkipsScan(t *testing.T) {
	h, ids := outboundHarness(t)
	text := "IBAN GB82 WEST 1234 5698 7654 32"
	if err := h.ch.Send(ctx, gateway.Target{Source: "telegram", ChatID: "-100"}, gateway.Outbound{Text: text, Raw: true}); err != nil {
		t.Fatal(err)
	}
	if got := StripMarkdownV2(h.api.lastText()); got != text {
		t.Fatal(got)
	}
	if len(ids()) != 0 {
		t.Fatal("Raw calls no Outbound:", ids())
	}
}

// The owner note of a masked send goes out only after the send. A send that fails gives no
// note and no button for a message that never went out.
func TestChannelSendNotesOwnerOnlyAfterSend(t *testing.T) {
	h, _ := outboundHarness(t)
	h.ch.Cfg.AllowedUsers = []string{"5"}
	h.ch.Held = &HeldOriginals{}
	h.api.setReply(func(method string, body map[string]any) *APIError {
		if method == "sendMessage" && fmt.Sprint(body["chat_id"]) == "-100" {
			return &APIError{Code: 403, Description: "Forbidden: bot was kicked from the group chat"}
		}
		return nil
	})
	text := "IBAN GB82 WEST 1234 5698 7654 32"
	if err := h.ch.Send(ctx, gateway.Target{Source: "telegram", ChatID: "-100"}, gateway.Outbound{Text: text}); err == nil {
		t.Fatal("the send must fail")
	}
	notes := func() int {
		n := 0
		for _, c := range h.api.all() {
			if c.Method == "sendMessage" && fmt.Sprint(c.Body["chat_id"]) == "5" {
				n++
			}
		}
		return n
	}
	if n := notes(); n != 0 {
		t.Fatalf("a failed send must not note the owner: %d notes", n)
	}
	if err := h.ch.Send(ctx, gateway.Target{Source: "telegram", ChatID: "-101"}, gateway.Outbound{Text: text}); err != nil {
		t.Fatal(err)
	}
	if n := notes(); n != 1 {
		t.Fatalf("a sent message notes the owner once: %d notes", n)
	}
}

// The owner note of a masked answer goes out only after the answer. A failed answer gives no
// note and no button for a message that never went out.
func TestRendererNotesOwnerOnlyAfterSend(t *testing.T) {
	h, _ := outboundHarness(t)
	h.ch.Cfg.AllowedUsers = []string{"5"}
	h.ch.Held = &HeldOriginals{}
	h.api.setReply(func(method string, body map[string]any) *APIError {
		if method == "sendMessage" && fmt.Sprint(body["chat_id"]) == "-100" {
			return &APIError{Code: 403, Description: "Forbidden: bot was kicked from the group chat"}
		}
		return nil
	})
	r := h.ch.newRenderer(ctx, -100, "", false)
	r.SetSession("s1")
	r.Done("IBAN GB82 WEST 1234 5698 7654 32", nil)
	for _, c := range h.api.all() {
		if c.Method == "sendMessage" && fmt.Sprint(c.Body["chat_id"]) == "5" {
			t.Fatal("a failed answer must not note the owner")
		}
	}
}

// A group answer over the message limit with a card in its first part goes out one time. The
// stream masks the final text itself, so the closed part matches the final text.
func TestGroupLongAnswerWithCardNoDuplicate(t *testing.T) {
	h, _ := outboundHarness(t)
	r := h.ch.newRenderer(ctx, -100, "", false)
	r.SetSession("s1")
	first := "START Pay with 4111 1111 1111 1111 today.\n" + strings.Repeat("word ", 900)
	second := "\n" + strings.Repeat("more ", 200) + "END"
	r.Delta(first)
	r.Delta(second)
	r.Done(first+second, nil)
	// The fake bot gives the ids 101, 102, ... to the sends in order.
	final := map[int]string{}
	next := 100
	for _, c := range h.api.all() {
		s, _ := c.Body["text"].(string)
		if strings.Contains(s, "4111") {
			t.Fatalf("a send shows the card: %q", s)
		}
		switch c.Method {
		case "sendMessage":
			next++
			final[next] = s
		case "editMessageText":
			id, _ := c.Body["message_id"].(float64)
			final[int(id)] = s
		}
	}
	starts, ends := 0, 0
	for _, s := range final {
		if strings.Contains(s, "START") {
			starts++
		}
		if strings.Contains(s, "END") {
			ends++
		}
	}
	if starts != 1 || ends != 1 {
		t.Fatalf("the answer must show one time: %d messages with the start, %d with the end", starts, ends)
	}
}

// The owner note of a masked send has no sound only when the send has no sound.
func TestMaskedNoteFollowsNoSound(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		h, _ := outboundHarness(t)
		h.ch.Cfg.AllowedUsers = []string{"5"}
		h.ch.Held = &HeldOriginals{}
		text := "IBAN GB82 WEST 1234 5698 7654 32"
		if err := h.ch.Send(ctx, gateway.Target{Source: "telegram", ChatID: "-100"},
			gateway.Outbound{Text: text, NoSound: quiet}); err != nil {
			t.Fatal(err)
		}
		note := h.api.lastCall("sendMessage")
		if fmt.Sprint(note.Body["chat_id"]) != "5" || (note.Body["disable_notification"] == true) != quiet {
			t.Fatalf("quiet %v: %v", quiet, note.Body)
		}
	}
}

// A stream that masks by itself gets the raw open segment from Done. The stream masks it, so
// the card never goes out and the text shows once.
func TestDoneStreamThatMasksGetsRawText(t *testing.T) {
	h, _ := outboundHarness(t)
	r := h.ch.newRenderer(ctx, -100, "", false)
	r.SetSession("s1")
	if r.stream.Mask == nil {
		t.Fatal("a group stream must mask")
	}
	text := "Pay with 4111 1111 1111 1111 today."
	r.Delta(text)
	r.Done(text, nil)
	got := allTexts(h)
	if strings.Contains(got, "4111") || strings.Count(got, "[card ••••1111]") == 0 {
		t.Fatalf("got:\n%s", got)
	}
	if n := strings.Count(h.api.lastText(), "Pay with"); n != 1 {
		t.Fatalf("the last text shows the answer %d times", n)
	}
}

// Done adds the error suffix after its own mask step, and the stream mask covers the final
// text.
func TestDoneErrorSuffixAfterMask(t *testing.T) {
	h, _ := outboundHarness(t)
	r := h.ch.newRenderer(ctx, -100, "", false)
	r.SetSession("s1")
	text := "Pay with 4111 1111 1111 1111"
	r.Delta(text)
	r.Done(text, fmt.Errorf("boom 4111 1111 1111 1111"))
	if got := allTexts(h); strings.Contains(got, "4111") {
		t.Fatalf("got:\n%s", got)
	}
	if last := StripMarkdownV2(h.api.lastText()); !strings.HasSuffix(last, "error: The turn failed. The owner can find the details in the log.") {
		t.Fatalf("last text: %q", last)
	}
}

// A raw error in the answer is redacted, then escaped, so it shows no secret and adds no
// Markdown.
func TestDoneRawErrorRedactedAndEscaped(t *testing.T) {
	h, _ := outboundHarness(t)
	h.ch.Redact = func(s string) string { return strings.ReplaceAll(s, "sk-live-123456", "[REDACTED]") }
	r := h.ch.newRenderer(ctx, 5, "", true)
	r.SetSession("s1")
	r.Delta("Hi")
	r.Done("Hi", errors.New("provider primary: 401 key sk-live-123456 *bad* `x`"))
	if got := allTexts(h); strings.Contains(got, "sk-live") {
		t.Fatalf("got:\n%s", got)
	}
	// StripMarkdownV2 would read the escaped stars as bold again, so the test reads the wire text.
	if last := h.api.lastText(); !strings.HasSuffix(last, "error: provider primary: 401 key \\[REDACTED\\] \\*bad\\* \\`x\\`") {
		t.Fatalf("last text: %q", last)
	}
}

// A group gets the short cause of a raw error, in a supergroup and in a basic group. A
// private chat gets the full error.
func TestDoneRawErrorInAGroup(t *testing.T) {
	raw := fmt.Errorf("provider primary: POST http://10.0.0.4/v1: BODY-MARK: %w", &provider.HTTPStatusError{Code: 400, Body: "BODY-MARK"})
	for _, c := range []struct {
		chat int64
		dm   bool
		want string
	}{
		{-100, false, "error: The model gave no answer (HTTP 400). The owner can find the details in the log."},
		{-5, false, "error: The model gave no answer (HTTP 400). The owner can find the details in the log."},
		{5, true, "error: provider primary: POST http://10.0.0.4/v1: BODY-MARK: HTTP 400"},
	} {
		h, _ := outboundHarness(t)
		r := h.ch.newRenderer(ctx, c.chat, "", c.dm)
		r.SetSession("s1")
		r.Delta("Hi")
		r.Done("Hi", raw)
		if last := StripMarkdownV2(h.api.lastText()); !strings.HasSuffix(last, c.want) {
			t.Errorf("chat %d: last text %q", c.chat, last)
		}
		got := allTexts(h)
		if c.chat < 0 && (strings.Contains(got, "http://") || strings.Contains(got, "BODY-MARK")) {
			t.Errorf("chat %d shows the raw error:\n%s", c.chat, got)
		}
	}
}

// A quota reply of Tether Agent keeps its code span: the renderer does not escape it.
func TestQuotaReplyKeepsCodeSpan(t *testing.T) {
	quota := errors.Join(&provider.ClassedError{Entry: "primary", Class: provider.ClassQuota,
		Err: fmt.Errorf("provider primary: %w: %w", provider.ErrBeforeFirstByte, &provider.HTTPStatusError{Code: 429,
			Body: `{"type":"error","error":{"type":"GoUsageLimitError","message":"Go usage limit exceeded"}}`})})
	h := harness(t, &tgProv{script: []tgStep{{err: quota}}}, func(c *config.TelegramConfig) { c.AllowedUsers = []string{"5"} })
	h.update(dmText(5, "hi"))
	h.waitIdle()
	found := false
	for _, c := range h.api.all() {
		text, _ := c.Body["text"].(string)
		if !strings.Contains(text, "the quota of") {
			continue
		}
		found = true
		if !strings.Contains(text, "`primary`") || strings.Contains(text, "\\`") {
			t.Fatalf("the code span is escaped: %q", text)
		}
	}
	if !found {
		t.Fatalf("no quota reply:\n%s", h.sentTexts())
	}
}

// The owner note holds the full answer of all segments, also when a tool round closed the
// first segment.
func TestDoneOwnerNoteCoversAllSegments(t *testing.T) {
	h, _ := outboundHarness(t)
	h.ch.Cfg.AllowedUsers = []string{"5"}
	h.ch.Held = &HeldOriginals{}
	r := h.ch.newRenderer(ctx, -100, "", false)
	r.SetSession("s1")
	first, second := "Pay with 4111 1111 1111 1111 today.", "Done."
	r.Delta(first)
	r.Boundary()
	r.Delta(second)
	r.Done(first+second, nil)
	notes := 0
	for _, c := range h.api.all() {
		if c.Method == "sendMessage" && fmt.Sprint(c.Body["chat_id"]) == "5" {
			notes++
		}
	}
	if notes != 1 {
		t.Fatalf("the owner gets %d notes, want 1", notes)
	}
	h.ch.Held.mu.Lock()
	defer h.ch.Held.mu.Unlock()
	if len(h.ch.Held.items) != 1 {
		t.Fatalf("held originals: %d", len(h.ch.Held.items))
	}
	for _, it := range h.ch.Held.items {
		if it.text != first+second {
			t.Fatalf("original: %q", it.text)
		}
	}
}
