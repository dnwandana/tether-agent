package agent

import (
	"errors"
	"fmt"
	"time"

	"github.com/dnwandana/tether-agent/internal/obs"
)

// BatchEnd is the end kind of a batch status.
type BatchEnd int

const (
	BatchEndNone        BatchEnd = iota // not the end
	BatchEndDone                        // all children ended, none failed
	BatchEndFailed                      // all children ended, one or more failed
	BatchEndStopped                     // cancelled by /stop, /new, or /reset
	BatchEndGatewayStop                 // the gateway stops
)

// BatchStatus is one state of the status message of a background batch. Text holds no
// model text and no tool output.
type BatchStatus struct {
	Key  string // the session key of the parent
	Ref  string // the ref that ShowStatus returned, or "" for the first state
	Text string
	End  BatchEnd
}

// The errors of Batches.ShowStatus. A channel returns them directly, and each check uses
// errors.Is.
var (
	// ErrStatusOff stops the status of the batch. The batch makes no end call.
	ErrStatusOff = errors.New("agent: the channel shows no status message")
	// ErrStatusHeld skips one update. The next minute sends the new text.
	ErrStatusHeld = errors.New("agent: the status message waits for the pace of the chat")
)

// batchTasks returns "N of M task(s)".
func batchTasks(done, total int) string {
	unit := "tasks"
	if total == 1 {
		unit = "task"
	}
	return fmt.Sprintf("%d of %d %s", done, total, unit)
}

// FormatBatchRunning returns the status text of a running batch, for example
// "⏳ Background delegation still runs · 6 min · 3 of 4 tasks done".
func FormatBatchRunning(elapsed time.Duration, done, total int) string {
	return fmt.Sprintf("⏳ Background delegation still runs · %s · %s done",
		obs.FormatMinutes(elapsed), batchTasks(done, total))
}

// FormatBatchEnd returns the end text of a batch status. end BatchEndNone gives the
// running text.
func FormatBatchEnd(elapsed time.Duration, done, total, failed int, end BatchEnd) string {
	mins := obs.FormatMinutes(elapsed)
	switch end {
	case BatchEndDone, BatchEndFailed:
		s := fmt.Sprintf("✅ Background delegation done · %s · %s", mins, batchTasks(done, total))
		if failed > 0 {
			s += fmt.Sprintf(" · %d failed", failed)
		}
		return s
	case BatchEndStopped:
		return fmt.Sprintf("⏹ Background delegation stopped · %s · %s done", mins, batchTasks(done, total))
	case BatchEndGatewayStop:
		return fmt.Sprintf("⏹ Background delegation stopped: the gateway stops · %s · %s done", mins, batchTasks(done, total))
	}
	return FormatBatchRunning(elapsed, done, total)
}
