package app

import "testing"

// TestImageHarnessRunsTurn sends one photo through the Telegram channel, the gateway, and
// the agent. The fake provider gets one request with the image, because vision is on.
func TestImageHarnessRunsTurn(t *testing.T) {
	h := newImageHarness(t)
	img := make([]byte, 64<<10)
	copy(img, "\xff\xd8\xff\xe0") // the JPEG magic
	h.Send(t, "t1", img)
	h.WaitIdle(t)
	if reqs, imgs := h.prov.counts(); reqs != 1 || imgs != 1 {
		t.Fatalf("want 1 request with 1 image, got %d requests and %d images", reqs, imgs)
	}
	h.Send(t, "t2", img)
	h.WaitIdle(t)
	if reqs, _ := h.prov.counts(); reqs != 2 {
		t.Fatalf("a second topic must run a second turn, got %d requests", reqs)
	}
	if n := h.bot.files(); n != 0 {
		t.Fatalf("the fake Bot API must keep no file after the download, got %d", n)
	}
}
