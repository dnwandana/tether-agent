package app

import (
	"context"
	"sync"
	"time"
)

// runEvery calls fn each period until ctx ends. It never calls fn at once: the first call
// comes after one period. The returned wait blocks until the goroutine returns.
func runEvery(ctx context.Context, every time.Duration, fn func(context.Context)) (wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if ctx.Err() == nil {
					fn(ctx)
				}
			}
		}
	}()
	return func() { <-done }
}

// throttle lets a task start at most once each period, and never twice at the same time.
type throttle struct {
	mu      sync.Mutex
	every   time.Duration
	last    time.Time
	running bool
}

// start returns true when the task can run now. The caller must call done after the task.
func (t *throttle) start(now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running || (!t.last.IsZero() && now.Sub(t.last) < t.every) {
		return false
	}
	t.last = now
	t.running = true
	return true
}

// done marks the task as ended.
func (t *throttle) done() {
	t.mu.Lock()
	t.running = false
	t.mu.Unlock()
}

// background runs one task in a goroutine that does not end with the tick. The context of the
// task ends at stop, so a slow send does not hold Close. The zero value is ready.
type background struct {
	// mu guards stopped and cancel. start holds it when it adds a run, so no run starts after stop.
	mu      sync.Mutex
	stopped bool
	// cancel ends the context of the last run.
	cancel context.CancelFunc
	runs   sync.WaitGroup
}

// start runs fn in a goroutine and returns true. It returns false after stop, and when th is
// not due. A nil th is not permitted.
func (b *background) start(th *throttle, now time.Time, fn func(ctx context.Context)) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped || !th.start(now) {
		return false
	}
	// The throttle runs one task at a time, so the context of the last run is free now.
	if b.cancel != nil {
		b.cancel()
	}
	var ctx context.Context
	ctx, b.cancel = context.WithCancel(context.Background())
	b.runs.Go(func() {
		defer th.done()
		fn(ctx)
	})
	return true
}

// stop refuses each new start, ends the context of a running task, and waits for the task.
func (b *background) stop() {
	b.mu.Lock()
	b.stopped = true
	if b.cancel != nil {
		b.cancel()
	}
	b.mu.Unlock()
	b.runs.Wait()
}

// wait blocks until no task runs.
func (b *background) wait() {
	b.runs.Wait()
}
