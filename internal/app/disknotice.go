package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/dnwandana/tether-agent/internal/fsutil"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/textutil"
)

const (
	// diskNoticeEvery is the shortest time between two reads of the free space.
	diskNoticeEvery = 5 * time.Minute
	// diskNoticePause is the time between two notices while the disk stays low.
	diskNoticePause = 7 * 24 * time.Hour
	// diskNoticeRearm is the space over the limit that ends the pause: 1 GiB. It stops a
	// repeated notice when the free space moves around the limit.
	diskNoticeRearm = 1 << 30
	// diskNoticeRetry is the wait after a send that failed.
	diskNoticeRetry = 30 * time.Minute
	// diskScanLimit is the time limit of the folder scan. diskNoticeText names it.
	diskScanLimit = 20 * time.Second
	// diskSendLimit is the time limit of the send.
	diskSendLimit = 30 * time.Second
	// diskNoticeKey is the kv key of the time of the last notice, in Unix ms.
	diskNoticeKey = "disk_notice_at"
)

// diskState is the state of the low disk notice. job runs one task at a time, so the fields need
// no lock.
type diskState struct {
	job     background
	scanner folderScanner
	// loaded is true after a good read of diskNoticeKey.
	loaded bool
	// loadWarned is true after the warning about a failed read of diskNoticeKey.
	loadWarned bool
	// sentAt is the time of the last notice. A full disk can refuse the kv write, and this
	// value then stops a repeat. The zero value means no notice.
	sentAt time.Time
	// retryAt is the earliest time of the next try after a send that failed.
	retryAt time.Time
	// warned is true after the warning about a failed read of the space. A good read clears it.
	warned bool
	// space replaces fsutil.DiskSpace in tests, and largest replaces scanner.largest. Nil uses
	// the real function.
	space   func(dir string) (free, total uint64, err error)
	largest func(ctx context.Context, home, dataDir string, limit time.Duration) (list []diskEntry, complete bool)
}

// checkDiskSpace reads the free space of the data folder and sends the low disk notice when it is
// due. ctx ends at Close.
func (a *App) checkDiskSpace(ctx context.Context) {
	d := &a.disk
	space := d.space
	if space == nil {
		space = fsutil.DiskSpace
	}
	free, total, err := space(a.DataDir)
	if err != nil || total == 0 {
		if !d.warned {
			cause := "the total size is 0"
			if err != nil {
				cause = err.Error()
			}
			a.Log.Warn("disk: cannot read the free space", "err", cause)
			d.warned = true
		}
		return
	}
	d.warned = false

	if !d.loaded {
		v, ok, err := a.DB.KVGet(ctx, diskNoticeKey)
		if err != nil {
			if !d.loadWarned && ctx.Err() == nil {
				a.Log.Warn("disk: cannot read the time of the last notice", "err", err.Error())
				d.loadWarned = true
			}
		} else {
			d.loaded = true
			// A time in memory is from a notice of this run, so it is newer than the saved time.
			if ms, err := strconv.ParseInt(v, 10, 64); ok && err == nil && d.sentAt.IsZero() {
				d.sentAt = time.UnixMilli(ms)
			}
		}
	}

	limit := uint64(max(a.Cfg.Doctor.MinFreeBytes, 0))
	if free >= limit+diskNoticeRearm {
		d.retryAt = time.Time{}
		if !d.sentAt.IsZero() {
			if err := a.DB.KVDelete(ctx, diskNoticeKey); err != nil {
				a.Log.Warn("disk: cannot clear the time of the last notice", "err", err.Error())
			} else {
				d.sentAt = time.Time{}
			}
		}
		return
	}
	now := a.now()
	if free >= limit || now.Before(d.retryAt) || (!d.sentAt.IsZero() && now.Sub(d.sentAt) < diskNoticePause) {
		return
	}
	a.sendDiskNotice(ctx, now, free, total)
}

// sendDiskNotice measures the largest folders and sends the notice. The time is saved only after a
// send that worked, or when no owner chat exists, because then no chat can get the message.
func (a *App) sendDiskNotice(ctx context.Context, now time.Time, free, total uint64) {
	d := &a.disk
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	largest := d.largest
	if largest == nil {
		largest = d.scanner.largest
	}
	list, complete := largest(ctx, home, a.DataDir, diskScanLimit)
	// A stop by Close sends nothing.
	if ctx.Err() != nil {
		return
	}
	sendCtx, cancel := context.WithTimeout(ctx, diskSendLimit)
	defer cancel()
	err = a.sendOwnerText(sendCtx, diskNoticeText(free, total, list, complete, a.Redactor.Redact))
	switch {
	case err != nil && ctx.Err() != nil:
		return
	case errors.Is(err, telegram.ErrNoOwnerChat):
		a.Log.Warn("disk: no owner chat for the low disk notice", "free", free, "total", total)
	case err != nil:
		a.Log.Warn("disk: cannot send the low disk notice", "err", err.Error())
		d.retryAt = now.Add(diskNoticeRetry)
		return
	}
	d.sentAt = now
	// A Close after the send must not lose the time.
	if err := a.DB.KVSet(context.WithoutCancel(ctx), diskNoticeKey, strconv.FormatInt(now.UnixMilli(), 10)); err != nil {
		a.Log.Warn("disk: cannot save the time of the notice", "err", err.Error())
	}
}

// diskNoticeText returns the Markdown text of the low disk notice. With an empty list, it has no
// list. complete is false when the scan did not end.
func diskNoticeText(free, total uint64, list []diskEntry, complete bool, redact func(string) string) string {
	gb := func(n uint64) string { return fmt.Sprintf("%.1f GB", float64(n)/(1<<30)) }
	var b strings.Builder
	fmt.Fprintf(&b, "⚠️ **The disk is almost full**\n%s of %s is free.\n\n", gb(free), gb(total))
	if len(list) > 0 {
		b.WriteString("The largest folders and files:\n")
		for _, e := range list {
			fmt.Fprintf(&b, "• %s: %s\n", diskEntryLabel(e.Name, redact), gb(e.Bytes))
		}
		if !complete {
			fmt.Fprintf(&b, "The scan stopped after %d seconds, so a size can be too low and a folder can be missing.\n",
				int(diskScanLimit/time.Second))
		}
		b.WriteString("\n")
	}
	b.WriteString("With a full disk, I cannot save the chat. Ask me to free some space.")
	return b.String()
}

// diskEntryLabel returns the name as a code span on one line. A file name can hold hostile text.
// The redactor runs before the cut, so a cut cannot hide a secret from it. Telegram makes no link
// from a code span, and a code span needs no escape.
func diskEntryLabel(name string, redact func(string) string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf) {
			return ' '
		}
		return r
	}, name)
	name = textutil.EllipsizeRunes(redact(name), 60)
	return "`" + strings.ReplaceAll(name, "`", "'") + "`"
}
