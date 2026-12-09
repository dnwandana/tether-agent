package telegram

import (
	"errors"
	"fmt"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
)

func TestSendOwnerDocumentHomeChat(t *testing.T) {
	h := harness(t, &tgProv{}, func(c *config.TelegramConfig) { c.AllowedUsers = []string{"7"} })
	if err := h.ch.SendOwnerDocument(ctx, "check.sh", []byte("echo hi\n"), ""); err != nil {
		t.Fatal(err)
	}
	c := h.api.lastCall("sendDocument")
	if fmt.Sprint(c.Body["chat_id"]) != "7" || c.Body["_file_name"] != "check.sh" {
		t.Fatalf("%v", c.Body)
	}
}

func TestSendOwnerDocumentNoOwner(t *testing.T) {
	h := harness(t, &tgProv{}, nil)
	err := h.ch.SendOwnerDocument(ctx, "check.sh", []byte("echo hi\n"), "")
	if !errors.Is(err, errNoOwnerChat) || h.api.count("sendDocument") != 0 {
		t.Fatal(err, h.api.count("sendDocument"))
	}
}
