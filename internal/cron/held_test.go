package cron

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

func heldStore(t *testing.T) *HeldStore {
	t.Helper()
	return &HeldStore{DB: store(t, fixedNow(2026, 11, 18, 12, 0)).DB}
}

func heldRow(id, job string, at time.Time) HeldSend {
	return HeldSend{ID: id, Kind: "hold", JobID: job, RunID: 41, Target: "telegram:-100:7",
		TargetTitle: "Pricing team", Text: "the report", Reason: "the run read pastebin.com",
		Sources: []string{"terminal:curl", "web_fetch"}, CreatedAt: at}
}

func TestHeldStoreRoundTrip(t *testing.T) {
	hs := heldStore(t)
	at := time.UnixMilli(time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC).UnixMilli())
	h := heldRow("a1", "job1", at)
	if err := hs.Insert(ctx, h); err != nil {
		t.Fatal(err)
	}
	if err := hs.SetCard(ctx, "a1", "5", 77); err != nil {
		t.Fatal(err)
	}
	got, ok, err := hs.Claim(ctx, "a1")
	h.CardChat, h.CardMsgID = "5", 77
	if err != nil || !ok || !got.CreatedAt.Equal(at) {
		t.Fatal(got, ok, err)
	}
	got.CreatedAt = h.CreatedAt
	if !reflect.DeepEqual(got, h) {
		t.Fatalf("got %+v, want %+v", got, h)
	}
	if _, ok, err := hs.Claim(ctx, "a1"); ok || err != nil {
		t.Fatal("a claimed row is gone", ok, err)
	}
	if err := hs.Restore(ctx, got); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := hs.Claim(ctx, "a1"); !ok {
		t.Fatal("a restored row can be claimed again")
	}
	// RunID 0 is NULL and comes back as 0.
	h0 := heldRow("a2", "job1", at)
	h0.RunID, h0.Kind = 0, "original"
	if err := hs.Insert(ctx, h0); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := hs.Claim(ctx, "a2"); !ok || got.RunID != 0 || got.Kind != "original" {
		t.Fatal(got, ok)
	}
}

func TestHeldStoreClaimOnce(t *testing.T) {
	hs := heldStore(t)
	if err := hs.Insert(ctx, heldRow("b1", "job1", time.Now())); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 8 {
		wg.Go(func() {
			if _, ok, err := hs.Claim(ctx, "b1"); ok && err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d callers got the row", won)
	}
}

func TestHeldStoreExpiredAndJob(t *testing.T) {
	hs := heldStore(t)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	for _, h := range []HeldSend{heldRow("old", "job1", now.Add(-25*time.Hour)), heldRow("new", "job1", now.Add(-time.Hour)),
		heldRow("other", "job2", now.Add(-time.Hour))} {
		if err := hs.Insert(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	got, err := hs.ClaimExpired(ctx, now.Add(-24*time.Hour))
	if err != nil || len(got) != 1 || got[0].ID != "old" {
		t.Fatal(got, err)
	}
	if err := hs.DeleteJob(ctx, "job1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := hs.Claim(ctx, "new"); ok {
		t.Fatal("DeleteJob must remove the rows of the job")
	}
	if _, ok, _ := hs.Claim(ctx, "other"); !ok {
		t.Fatal("DeleteJob must keep the rows of other jobs")
	}
}

func TestNewHeldID(t *testing.T) {
	id, err := newHeldID()
	if err != nil || len(id) != 16 {
		t.Fatal(id, err)
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			t.Fatalf("%q", id)
		}
	}
}

// Holds returns the hold rows of the last 24 h with the job name, newest first. It skips the
// "original" rows, the older rows, and the rows of a job that does not exist.
func TestHeldStoreHolds(t *testing.T) {
	c := fixedNow(2026, 11, 18, 12, 0)
	s := store(t, c)
	hs := &HeldStore{DB: s.DB}
	id := mustCreate(t, s, Job{Name: "digest", Schedule: "30m", Prompt: "x", Enabled: true})
	now := c.Now()
	ms := func(d time.Duration) time.Time { return time.UnixMilli(now.Add(-d).UnixMilli()) }
	orig := heldRow("a3", id, ms(10*time.Minute))
	orig.Kind = "original"
	for _, h := range []HeldSend{
		heldRow("a1", id, ms(2*time.Hour)),
		heldRow("a2", id, ms(30*time.Minute)),
		orig,
		heldRow("a4", id, ms(25*time.Hour)),
		heldRow("a5", "gone", ms(5*time.Minute)),
	} {
		if err := hs.Insert(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	got, err := hs.Holds(ctx, now.Add(-24*time.Hour))
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	want := []HeldLine{
		{JobID: id, JobName: "digest", CreatedAt: ms(30 * time.Minute)},
		{JobID: id, JobName: "digest", CreatedAt: ms(2 * time.Hour)},
	}
	for i := range want {
		if got[i].JobID != want[i].JobID || got[i].JobName != want[i].JobName || !got[i].CreatedAt.Equal(want[i].CreatedAt) {
			t.Fatalf("row %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	// The rows are closed: the next query does not wait for the one connection.
	if _, err := s.List(ctx); err != nil {
		t.Fatal(err)
	}
}

// HeldList lists both kinds of the last 24 h, newest first, also of a job that is gone.
func TestHeldList(t *testing.T) {
	c := fixedNow(2026, 11, 20, 12, 0)
	s := store(t, c)
	hs := &HeldStore{DB: s.DB}
	id := mustCreate(t, s, Job{Name: "digest", Schedule: "30m", Prompt: "x", Enabled: true})
	now := c.Now()
	ms := func(d time.Duration) time.Time { return time.UnixMilli(now.Add(-d).UnixMilli()) }
	orig := heldRow("a3", id, ms(10*time.Minute))
	orig.Kind, orig.Text, orig.RunID = "original", "🛡️ the full note", 0
	for _, h := range []HeldSend{
		heldRow("a1", id, ms(2*time.Hour)),
		heldRow("a2", id, ms(30*time.Minute)),
		orig,
		heldRow("a4", id, ms(25*time.Hour)),      // older than 24 h: not listed
		heldRow("a5", "gone", ms(5*time.Minute)), // no job row: listed with no name
	} {
		if err := hs.Insert(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.HeldList(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if !reflect.DeepEqual(ids, []string{"a5", "a3", "a2", "a1"}) {
		t.Fatalf("ids %v", ids)
	}
	r := got[2]
	if !r.Created.Equal(ms(30 * time.Minute)) {
		t.Fatalf("created %v", r.Created)
	}
	r.Created = time.Time{}
	want := HeldRow{ID: "a2", Kind: "hold", JobID: id, JobName: "digest", Target: "telegram:-100:7",
		TargetTitle: "Pricing team", Text: "the report", Reason: "the run read pastebin.com",
		Sources: []string{"terminal:curl", "web_fetch"}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("got  %+v\nwant %+v", r, want)
	}
	if got[0].JobName != "" || got[0].JobID != "gone" || got[1].Kind != "original" || got[1].Text != "🛡️ the full note" {
		t.Fatalf("%+v %+v", got[0], got[1])
	}
	// The rows are closed: the next query does not wait for the one connection.
	if _, err := s.List(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := store(t, c).HeldList(ctx, now); err != nil || len(got) != 0 {
		t.Fatalf("an empty table: %v %v", got, err)
	}
}

func TestTxTextsKeep(t *testing.T) {
	s := store(t, fixedNow(2026, 11, 18, 12, 0))
	done, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	err := s.inTx(done, func(*sql.Tx) error { called = true; return nil })
	if err == nil || err.Error() != "cron: begin transaction: context canceled" || called {
		t.Fatal(err, called)
	}
	errStop := errors.New("stop")
	if err := s.inTx(context.Background(), func(*sql.Tx) error { return errStop }); err != errStop {
		t.Fatal("the error of fn comes back with no wrap:", err)
	}
	hs := &HeldStore{DB: s.DB}
	if err := hs.Restore(done, heldRow("h1", "j1", time.Now())); err == nil || err.Error() != "cron: restore held send h1: context canceled" {
		t.Fatal(err)
	}
}
