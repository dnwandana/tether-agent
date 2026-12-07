package learn

import (
	"context"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/memory"
)

func TestHeldStamp(t *testing.T) {
	ctx := context.Background()
	h := NewHeld(noticesDB(t))
	t0 := time.Unix(1764100000, 0)
	h.now = func() time.Time { return t0 }
	got, err := h.Add(ctx, HeldWrite{Op: memory.Op{Action: "add", Target: "memory", Content: "x", Source: "chat"},
		Source: "chat", SessionID: "s1", SessionKey: "cli:t", Sources: []string{"web_fetch"}})
	if err != nil || !regexp.MustCompile(`^[0-9a-f]{4}$`).MatchString(got.Stamp) {
		t.Fatalf("%+v %v", got, err)
	}
	back, err := h.Get(ctx, got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, got) {
		t.Fatalf("got %+v, want %+v", back, got)
	}
}
