package telegram

import (
	"strings"
	"testing"
)

// endErr is an error with an end kind of the gateway. Its text must not go out.
type endErr struct{ paused, silent bool }

func (endErr) Error() string     { return "provider primary: HTTP 429 secret body" }
func (e endErr) PausedEnd() bool { return e.paused }
func (e endErr) SilentEnd() bool { return e.silent }

func TestDonePausedShowsOnlyThePartialText(t *testing.T) {
	h, _ := outboundHarness(t)
	r := h.ch.newRenderer(ctx, 5, "", true)
	r.SetSession("s1")
	r.Delta("Half of the work is done.")
	r.Done("Half of the work is done.", endErr{paused: true})
	got := allTexts(h)
	if !strings.Contains(got, "Half of the work is done.") || strings.Contains(got, "error:") || strings.Contains(got, "secret body") {
		t.Fatalf("got:\n%s", got)
	}
}

func TestDoneSilentSendsNothing(t *testing.T) {
	for _, e := range []endErr{{silent: true}, {paused: true}} {
		h, _ := outboundHarness(t)
		r := h.ch.newRenderer(ctx, 5, "", true)
		r.SetSession("s1")
		r.Done("", e)
		if got := allTexts(h); got != "" {
			t.Fatalf("%+v with no text must send nothing:\n%s", e, got)
		}
	}
}
