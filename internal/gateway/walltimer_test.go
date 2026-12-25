package gateway

import (
	"testing"
	"time"
)

func TestWallTimer(t *testing.T) {
	fired := make(chan time.Time, 2)
	at := time.Now().Add(30 * time.Millisecond)
	wallTimer(at, func() { fired <- time.Now() })
	select {
	case got := <-fired:
		if got.Before(at) {
			t.Fatal("the timer fired too early", got, at)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the timer did not fire")
	}
	// A time in the past fires at once.
	wallTimer(time.Now().Add(-time.Hour), func() { fired <- time.Now() })
	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("a past time must fire at once")
	}
	stop := wallTimer(time.Now().Add(20*time.Millisecond), func() { fired <- time.Now() })
	stop()
	select {
	case <-fired:
		t.Fatal("a stopped timer must not fire")
	case <-time.After(60 * time.Millisecond):
	}
}
