package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/gateway"
)

var _ gateway.StatusChannel = (*Channel)(nil)

const (
	stRun  = "⏳ Background delegation still runs · 3 min · 1 of 4 tasks done"
	stRun4 = "⏳ Background delegation still runs · 4 min · 2 of 4 tasks done"
	stDone = "✅ Background delegation done · 10 min · 4 of 4 tasks"
)

func TestHubUpsertNotice(t *testing.T) {
	h := NewHub(1 << 20)
	h.AddNotice("a")
	h.UpsertNotice(Notice{ID: "status-1", Text: "x", At: time.Now()})
	h.UpsertNotice(Notice{ID: "status-1", Text: "y", At: time.Now()})
	if n := h.Notices(); len(n) != 2 || n[0].Text != "a" || n[1].ID != "status-1" || n[1].Text != "y" {
		t.Fatalf("the same id must replace the notice in place: %+v", n)
	}
	for i := range 25 {
		h.AddNotice(fmt.Sprint(i))
	}
	// The buffer trimmed status-1. The next upsert appends it again.
	h.UpsertNotice(Notice{ID: "status-1", Text: "z", At: time.Now()})
	n := h.Notices()
	if len(n) != noticeMax || n[noticeMax-1].ID != "status-1" || n[noticeMax-1].Text != "z" {
		t.Fatalf("%+v", n)
	}
	count := 0
	for _, x := range n {
		if x.ID == "status-1" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("one entry for each id, got %d", count)
	}
}

func TestChannelStatusNotices(t *testing.T) {
	c, err := NewChannel(testDeps(t))
	if err != nil {
		t.Fatal(err)
	}
	ev, _ := sseClient(t, c.Hub(), emptySnap)
	nextEvent(t, ev) // hello
	ctx := context.Background()
	to := gateway.Target{Source: ChannelName, ChatID: OwnerChatID}
	ref, err := c.SendStatus(ctx, to, stRun)
	if err != nil || ref == "" {
		t.Fatal(ref, err)
	}
	want := func(text string) {
		t.Helper()
		var n Notice
		if e := nextEvent(t, ev); e.Name != "notice.update" || json.Unmarshal(e.Data, &n) != nil || n.ID != ref || n.Text != text || n.At.IsZero() {
			t.Fatalf("%s %s", e.Name, e.Data)
		}
	}
	want(stRun)
	if err := c.EditStatus(ctx, to, ref, stRun4); err != nil {
		t.Fatal(err)
	}
	want(stRun4)
	// The dashboard has no cleanup setting, so BatchEndDone shows the end text.
	if err := c.EndStatus(ctx, to, ref, stDone, agent.BatchEndDone); err != nil {
		t.Fatal(err)
	}
	want(stDone)
	if ns := c.Hub().Notices(); len(ns) != 1 || ns[0].ID != ref || ns[0].Text != stDone {
		t.Fatalf("one batch uses one notice: %+v", ns)
	}
	ref2, err := c.SendStatus(ctx, to, stRun)
	if err != nil || ref2 == "" || ref2 == ref {
		t.Fatal("each status message gets a new id:", ref, ref2, err)
	}
	if _, err := c.SendStatus(ctx, gateway.Target{Source: "telegram", ChatID: "5"}, stRun); err == nil {
		t.Fatal("a target of another channel must fail")
	}
}

func TestChannelHelloHasNow(t *testing.T) {
	c, err := NewChannel(testDeps(t))
	if err != nil {
		t.Fatal(err)
	}
	base, _, _, _ := runChannel(t, c)
	_, cookie, header, _ := c.store.CreateSession(context.Background(), "Phone", "ua", "127.0.0.1", time.Hour, time.Now())
	before := time.Now()
	hello := nextEvent(t, channelStream(t, base, cookie, header))
	var s Snapshot
	if hello.Name != "hello" || json.Unmarshal(hello.Data, &s) != nil ||
		s.Now.Before(before.Add(-time.Second)) || s.Now.After(time.Now().Add(time.Second)) {
		t.Fatalf("%s %s", hello.Name, hello.Data)
	}
}
