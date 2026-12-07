package telegram

import (
	"context"
	"reflect"
	"testing"
)

func TestSendMDV2FallsBackToPlain(t *testing.T) {
	api := newFakeBot(t)
	api.setReply(rejectMarkdown)
	log, buf := captureLog(t)
	tries := 0
	client := func() *Client { tries++; return api.client() }
	p := SendMessageParams{ChatID: -100, Text: `\*x\*`, ParseMode: "MarkdownV2"}
	m, plain, err := sendMDV2(context.Background(), client, p, "x plain", "send", log)
	if err != nil || !plain || m.MessageID == 0 || tries != 2 {
		t.Fatal(m, plain, err, tries)
	}
	if got := api.textsOf("sendMessage"); len(got) != 2 || got[1] != "x plain" {
		t.Fatal(got)
	}
	if api.lastCall("sendMessage").Body["parse_mode"] != nil {
		t.Fatal("the fallback must have no parse mode")
	}
	lines := warnLines(buf)
	if len(lines) != 1 {
		t.Fatalf("%q", lines)
	}
	mustContain(t, lines[0], "op=send", "chat=-100", "can't parse entities")
}

func TestSendMDV2KeepsOtherErrors(t *testing.T) {
	api := newFakeBot(t)
	api.setReply(func(method string, body map[string]any) *APIError {
		return &APIError{Code: 403, Description: "Forbidden: bot was blocked"}
	})
	log, buf := captureLog(t)
	p := SendMessageParams{ChatID: 1, Text: "x", ParseMode: "MarkdownV2"}
	_, plain, err := sendMDV2(context.Background(), api.client, p, "x", "send", log)
	if plain || err == nil {
		t.Fatal(plain, err)
	}
	if n := api.count("sendMessage"); n != 1 {
		t.Fatal(n)
	}
	if len(warnLines(buf)) != 0 {
		t.Fatal("no Warn line expected")
	}
}

func TestSendMDV2ThreadAndPartFromTheLogger(t *testing.T) {
	api := newFakeBot(t)
	api.setReply(rejectMarkdown)
	log, buf := captureLog(t)
	log = log.With("thread", "140", "part", "2/3")
	p := SendMessageParams{ChatID: 5, Text: "x", ParseMode: "MarkdownV2"}
	if _, _, err := sendMDV2(context.Background(), api.client, p, "x", "send", log); err != nil {
		t.Fatal(err)
	}
	lines := warnLines(buf)
	if len(lines) != 1 {
		t.Fatalf("%q", lines)
	}
	mustContain(t, lines[0], "op=send", "thread=140", "part=2/3")
}

func TestEditMDV2TriesEachStep(t *testing.T) {
	api := newFakeBot(t)
	api.setReply(func(method string, body map[string]any) *APIError {
		if body["parse_mode"] == "MarkdownV2" {
			return &APIError{Code: 400, Description: "Bad Request: can't parse entities: unclosed"}
		}
		return nil
	})
	log, buf := captureLog(t)
	steps := []editStep{
		{text: "full", parseMode: "MarkdownV2", op: "prompt_edit"},
		{text: "short", parseMode: "MarkdownV2", op: "prompt_edit_short"},
		{text: "plain", parseMode: "", op: "prompt_edit_plain"},
	}
	err := editMDV2(context.Background(), api.client, EditMessageTextParams{ChatID: 42, MessageID: 7}, steps, log)
	if err != nil {
		t.Fatal(err)
	}
	if got := api.textsOf("editMessageText"); !reflect.DeepEqual(got, []string{"full", "short", "plain"}) {
		t.Fatal(got)
	}
	lines := warnLines(buf)
	if len(lines) != 2 {
		t.Fatalf("%q", lines)
	}
	mustContain(t, lines[0], "op=prompt_edit ", "chat=42")
	mustContain(t, lines[1], "op=prompt_edit_short", "chat=42")
}

func TestEditMDV2NotModifiedIsSuccess(t *testing.T) {
	api := newFakeBot(t)
	api.setReply(func(method string, body map[string]any) *APIError {
		return &APIError{Code: 400, Description: "Bad Request: message is not modified"}
	})
	log, buf := captureLog(t)
	steps := []editStep{
		{text: "a", parseMode: "MarkdownV2", op: "e1"},
		{text: "b", op: "e2"},
	}
	if err := editMDV2(context.Background(), api.client, EditMessageTextParams{ChatID: 1, MessageID: 1}, steps, log); err != nil {
		t.Fatal(err)
	}
	if n := api.count("editMessageText"); n != 1 {
		t.Fatal(n)
	}
	if len(warnLines(buf)) != 0 {
		t.Fatal("no Warn line expected")
	}
}

func TestEditMDV2ReturnsTheLastError(t *testing.T) {
	api := newFakeBot(t)
	api.setReply(func(method string, body map[string]any) *APIError {
		return &APIError{Code: 400, Description: "Bad Request: can't parse entities"}
	})
	log, _ := captureLog(t)
	steps := []editStep{
		{text: "a", parseMode: "MarkdownV2", op: "e1"},
		{text: "b", parseMode: "MarkdownV2", op: "e2"},
		{text: "c", op: "e3"},
	}
	err := editMDV2(context.Background(), api.client, EditMessageTextParams{ChatID: 1, MessageID: 1}, steps, log)
	if err == nil || !isBadRequest(err) {
		t.Fatal(err)
	}
	if n := api.count("editMessageText"); n != 3 {
		t.Fatal(n)
	}

	api2 := newFakeBot(t)
	api2.setReply(func(method string, body map[string]any) *APIError {
		return &APIError{Code: 429, Description: "Too Many Requests", RetryAfter: 1}
	})
	err = editMDV2(context.Background(), api2.client, EditMessageTextParams{ChatID: 1, MessageID: 1}, steps, log)
	if err == nil || isBadRequest(err) {
		t.Fatal(err)
	}
	if n := api2.count("editMessageText"); n < 1 || n > 4 {
		t.Fatal(n)
	}
}
