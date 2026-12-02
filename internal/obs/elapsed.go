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
