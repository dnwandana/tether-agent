package obs

import (
	"fmt"
	"time"
)

// FormatElapsed returns the elapsed time d as text for a status line, for example "48s",
// "4m10s", or "1h02m". It rounds down. A negative d gives "0s".
func FormatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int64(d / time.Second)
	switch {
	case total < 60:
		return fmt.Sprintf("%ds", total)
	case total < 3600:
		return fmt.Sprintf("%dm%02ds", total/60, total%60)
	default:
		return fmt.Sprintf("%dh%02dm", total/3600, total%3600/60)
	}
}

// FormatMinutes returns d in whole minutes, rounded down: "N min" under 1 hour (at least
// "1 min"), else "H h" or "H h M min". A goal notice and the status message of a background
// delegation use it.
func FormatMinutes(d time.Duration) string {
	mins := max(int(d/time.Minute), 1)
	if mins < 60 {
		return fmt.Sprintf("%d min", mins)
	}
	h, m := mins/60, mins%60
	if m == 0 {
		return fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d h %d min", h, m)
}
