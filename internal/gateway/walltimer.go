package gateway

import (
	"sync"
	"time"
)

// wallStep is the longest time between two checks of the clock by a wallTimer.
const wallStep = time.Minute

// wallTimer calls fire one time in its own goroutine when the wall clock reaches at. A normal
// timer stops during a sleep of the computer, so a long wait would end late. The returned
// function stops the timer.
func wallTimer(at time.Time, fire func()) (stop func()) {
	// Round removes the monotonic clock reading, which does not count a sleep.
	at = at.Round(0)
	var (
		mu      sync.Mutex
		stopped bool
		t       *time.Timer
	)
	mu.Lock()
	defer mu.Unlock()
	t = time.AfterFunc(wallLeft(at), func() {
		mu.Lock()
		if stopped {
			mu.Unlock()
			return
		}
		if time.Until(at) > 0 {
			t.Reset(wallLeft(at))
			mu.Unlock()
			return
		}
		stopped = true
		mu.Unlock()
		fire()
	})
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		t.Stop()
	}
}

// wallLeft returns the time to the next check of a timer for at. at has no monotonic reading.
func wallLeft(at time.Time) time.Duration { return min(max(time.Until(at), 0), wallStep) }
