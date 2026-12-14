package app

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestThrottle(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	th := &throttle{every: time.Hour}
	if !th.start(t0) {
		t.Fatal("the first start runs")
	}
	if th.start(t0.Add(2 * time.Hour)) {
		t.Fatal("no second start while the task runs")
	}
	th.done()
	if th.start(t0.Add(30 * time.Minute)) {
		t.Fatal("no start before one period from the last start")
	}
	if !th.start(t0.Add(61 * time.Minute)) {
		t.Fatal("a start after one period runs")
	}
}

func TestRunEveryFirstCallAfterOnePeriod(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := make(chan time.Time, 4)
	start := time.Now()
	wait := runEvery(ctx, 30*time.Millisecond, func(context.Context) { calls <- time.Now() })
	first := <-calls
	if first.Sub(start) < 25*time.Millisecond {
		t.Fatal("runEvery must not call fn at once")
	}
	cancel()
	wait()
}

// A panic in one task does not skip the tasks after it.
func TestTickRecoversEachTask(t *testing.T) {
	var buf bytes.Buffer
	a := &App{Log: slog.New(slog.NewTextHandler(&buf, nil))}
	ran := false
	a.tickTasks = []tickTask{
		{name: "boom", run: func(context.Context) { panic("x") }},
		{name: "after", run: func(context.Context) { ran = true }},
	}
	a.tick(context.Background())
	if !ran || !strings.Contains(buf.String(), "boom") {
		t.Fatalf("ran %v, log %q", ran, buf.String())
	}
}

func TestTickTaskOrder(t *testing.T) {
	a := &App{}
	var names []string
	for _, k := range a.newTickTasks() {
		names = append(names, k.name)
	}
	if want := []string{"snapshot", "learn", "curator", "skillscan", "ckprune", "held"}; !slices.Equal(names, want) {
		t.Fatal(names)
	}
}
