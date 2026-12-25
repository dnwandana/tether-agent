package limitwait

import (
	"testing"
	"time"
)

func TestPlan(t *testing.T) {
	since := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	const max = 8 * 24 * time.Hour
	at := func(d time.Duration) time.Time { return since.Add(d) }
	cases := []struct {
		name string
		in   Input
		want time.Time // zero: ok is false
	}{
		{"off", Input{ResetAt: at(time.Hour), Since: since, Now: since}, time.Time{}},
		{"known, first start", Input{ResetAt: at(5 * time.Hour), Since: since, Now: since, Max: max}, at(5*time.Hour + time.Minute)},
		{"known, at the limit", Input{ResetAt: at(max - time.Minute), Since: since, Now: since, Max: max}, at(max)},
		{"known, too far", Input{ResetAt: at(max), Since: since, Now: since, Max: max}, time.Time{}},
		{"known, more than 24 h", Input{ResetAt: at(72 * time.Hour), Since: since, Now: since, Max: max}, at(72*time.Hour + time.Minute)},
		{"known, in the past", Input{ResetAt: at(-time.Hour), Since: since, Now: since, Max: max}, since},
		{"known, after try 1", Input{ResetAt: at(61 * time.Second), Since: since, Now: since, Tries: 1, Max: max}, at(15 * time.Minute)},
		{"known, after try 1, later reset", Input{ResetAt: at(2 * time.Hour), Since: since, Now: since, Tries: 1, Max: max}, at(2*time.Hour + time.Minute)},
		{"known, after try 2", Input{ResetAt: at(61 * time.Second), Since: since, Now: since, Tries: 2, Max: max}, at(30 * time.Minute)},
		{"known, after try 9", Input{ResetAt: at(61 * time.Second), Since: since, Now: since, Tries: 9, Max: max}, at(time.Hour)},
		{"unknown, first start", Input{Since: since, Now: since, Max: max}, at(15 * time.Minute)},
		{"unknown, try 1", Input{Since: since, Now: since, Tries: 1, Max: max}, at(30 * time.Minute)},
		{"unknown, try 2", Input{Since: since, Now: since, Tries: 2, Max: max}, at(time.Hour)},
		{"unknown, at 24 h", Input{Since: since, Now: at(23 * time.Hour), Tries: 9, Max: max}, at(24 * time.Hour)},
		{"unknown, after 24 h", Input{Since: since, Now: at(23*time.Hour + time.Second), Tries: 9, Max: max}, time.Time{}},
		{"unknown, small max", Input{Since: since, Now: since, Max: 10 * time.Minute}, time.Time{}},
		{"busy, first start", Input{Since: since, Now: since, Busy: true, Max: max}, at(2 * time.Minute)},
		{"busy, try 1", Input{Since: since, Now: since, Busy: true, Tries: 1, Max: max}, at(15 * time.Minute)},
		{"busy, try 2", Input{Since: since, Now: since, Busy: true, Tries: 2, Max: max}, at(30 * time.Minute)},
		{"busy, try 3", Input{Since: since, Now: since, Busy: true, Tries: 3, Max: max}, at(time.Hour)},
		{"busy, after 24 h", Input{Since: since, Now: at(24 * time.Hour), Busy: true, Tries: 9, Max: max}, time.Time{}},
	}
	for _, c := range cases {
		got, ok := Plan(c.in)
		if ok == c.want.IsZero() || !got.Equal(c.want) {
			t.Errorf("%s: got %v %v, want %v", c.name, got, ok, c.want)
		}
	}
}

func starts(reset time.Duration, max time.Duration) int {
	since := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	now, n := since, 0
	for {
		in := Input{Since: since, Now: now, Tries: n, Max: max}
		if reset > 0 {
			in.ResetAt = now.Add(reset)
		}
		next, ok := Plan(in)
		if !ok {
			return n
		}
		now, n = next, n+1
	}
}

func TestPlanLoops(t *testing.T) {
	const max = 8 * 24 * time.Hour
	if n := starts(61*time.Second, max); n != 194 {
		t.Errorf("a reset that is always 61 s ahead: %d starts, want 194", n)
	}
	if n := starts(0, max); n != 25 {
		t.Errorf("no known reset: %d starts, want 25", n)
	}
}

func TestEnd(t *testing.T) {
	since := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	for max, want := range map[time.Duration]time.Duration{8 * 24 * time.Hour: 24 * time.Hour, time.Hour: time.Hour} {
		if got := End(since, max); !got.Equal(since.Add(want)) {
			t.Errorf("End with max %v: got %v, want %v later", max, got, want)
		}
	}
}

func TestResetText(t *testing.T) {
	wib := time.FixedZone("WIB", 7*3600)
	now := time.Date(2026, 11, 25, 9, 0, 0, 0, wib)
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 11, 25, 11, 40, 0, 0, time.UTC), "18:40 WIB"},
		{time.Date(2026, 11, 25, 17, 0, 0, 0, time.UTC), "Thu 26 Nov 00:00 WIB"},
		{time.Date(2027, 11, 25, 9, 0, 0, 0, wib), "Thu 25 Nov 09:00 WIB"},
	} {
		if got := ResetText(c.at, now); got != c.want {
			t.Errorf("%v: got %q, want %q", c.at, got, c.want)
		}
	}
}
