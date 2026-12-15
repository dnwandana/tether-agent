package agent

import (
	"errors"
	"testing"
	"time"
)

func TestFormatBatchRunning(t *testing.T) {
	for _, tc := range []struct {
		elapsed     time.Duration
		done, total int
		want        string
	}{
		{6*time.Minute + 59*time.Second, 3, 4, "⏳ Background delegation still runs · 6 min · 3 of 4 tasks done"},
		{4 * time.Minute, 0, 1, "⏳ Background delegation still runs · 4 min · 0 of 1 task done"},
		{30 * time.Second, 0, 2, "⏳ Background delegation still runs · 1 min · 0 of 2 tasks done"},
		{time.Hour, 1, 3, "⏳ Background delegation still runs · 1 h · 1 of 3 tasks done"},
		{time.Hour + 5*time.Minute, 2, 3, "⏳ Background delegation still runs · 1 h 5 min · 2 of 3 tasks done"},
	} {
		if got := FormatBatchRunning(tc.elapsed, tc.done, tc.total); got != tc.want {
			t.Errorf("FormatBatchRunning(%v, %d, %d) = %q, want %q", tc.elapsed, tc.done, tc.total, got, tc.want)
		}
	}
}

func TestFormatBatchEnd(t *testing.T) {
	for _, tc := range []struct {
		elapsed             time.Duration
		done, total, failed int
		end                 BatchEnd
		want                string
	}{
		{10 * time.Minute, 4, 4, 0, BatchEndDone, "✅ Background delegation done · 10 min · 4 of 4 tasks"},
		{10 * time.Minute, 4, 4, 1, BatchEndFailed, "✅ Background delegation done · 10 min · 4 of 4 tasks · 1 failed"},
		{10 * time.Minute, 4, 4, 2, BatchEndFailed, "✅ Background delegation done · 10 min · 4 of 4 tasks · 2 failed"},
		{time.Hour + 5*time.Minute, 1, 1, 0, BatchEndDone, "✅ Background delegation done · 1 h 5 min · 1 of 1 task"},
		{6 * time.Minute, 2, 4, 1, BatchEndStopped, "⏹ Background delegation stopped · 6 min · 2 of 4 tasks done"},
		{6 * time.Minute, 2, 4, 1, BatchEndGatewayStop, "⏹ Background delegation stopped: the gateway stops · 6 min · 2 of 4 tasks done"},
		{time.Hour, 0, 1, 0, BatchEndStopped, "⏹ Background delegation stopped · 1 h · 0 of 1 task done"},
		{4 * time.Minute, 0, 1, 0, BatchEndNone, "⏳ Background delegation still runs · 4 min · 0 of 1 task done"},
	} {
		if got := FormatBatchEnd(tc.elapsed, tc.done, tc.total, tc.failed, tc.end); got != tc.want {
			t.Errorf("FormatBatchEnd(%v, %d, %d, %d, %d) = %q, want %q", tc.elapsed, tc.done, tc.total, tc.failed, tc.end, got, tc.want)
		}
	}
}

func TestBatchStatusValues(t *testing.T) {
	var zero BatchStatus
	if zero.End != BatchEndNone || BatchEndNone != 0 {
		t.Fatal("the zero value of BatchEnd is BatchEndNone, the state before the end")
	}
	if ErrStatusOff.Error() != "agent: the channel shows no status message" ||
		ErrStatusHeld.Error() != "agent: the status message waits for the pace of the chat" {
		t.Fatal(ErrStatusOff, ErrStatusHeld)
	}
	if errors.Is(ErrStatusOff, ErrStatusHeld) {
		t.Fatal("the two status errors are different")
	}
}
