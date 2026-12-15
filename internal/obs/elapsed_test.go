package obs

import (
	"testing"
	"time"
)

func TestFormatElapsed(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{-5 * time.Second, "0s"},
		{0, "0s"},
		{999 * time.Millisecond, "0s"},
		{48 * time.Second, "48s"},
		{59*time.Second + 999*time.Millisecond, "59s"},
		{time.Minute, "1m00s"},
		{4*time.Minute + 10*time.Second, "4m10s"},
		{59*time.Minute + 59*time.Second, "59m59s"},
		{time.Hour, "1h00m"},
		{time.Hour + 2*time.Minute + 30*time.Second, "1h02m"},
		{26*time.Hour + 5*time.Minute, "26h05m"},
	}
	for _, c := range cases {
		if got := FormatElapsed(c.d); got != c.want {
			t.Errorf("FormatElapsed(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestFormatMinutes(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-5 * time.Second:                "1 min",
		0:                               "1 min",
		10 * time.Second:                "1 min",
		3*time.Minute + 59*time.Second:  "3 min",
		45 * time.Minute:                "45 min",
		59*time.Minute + 59*time.Second: "59 min",
		time.Hour + 5*time.Minute + 30*time.Second: "1 h 5 min",
		90 * time.Minute: "1 h 30 min",
		3 * time.Hour:    "3 h",
	} {
		if got := FormatMinutes(d); got != want {
			t.Errorf("FormatMinutes(%v) = %q, want %q", d, got, want)
		}
	}
}
