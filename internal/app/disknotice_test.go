package app

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/telegram"
)

func same(s string) string { return s }

func TestDiskNoticeText(t *testing.T) {
	list := []diskEntry{{"~/projects", 2684354560}, {"~/tools", 2254857830}, {"~/.npm", 1503238553},
		{"~/.tether", 1395864371}, {"~/.cloakbrowser", 1395864371}}
	const head = "⚠️ **The disk is almost full**\n1.8 GB of 33.0 GB is free.\n\n"
	const end = "With a full disk, I cannot save the chat. Ask me to free some space."
	const folders = "The largest folders and files:\n• `~/projects`: 2.5 GB\n• `~/tools`: 2.1 GB\n" +
		"• `~/.npm`: 1.4 GB\n• `~/.tether`: 1.3 GB\n• `~/.cloakbrowser`: 1.3 GB\n"
	const partial = "The scan stopped after 20 seconds, so a size can be too low and a folder can be missing.\n"
	for _, c := range []struct {
		name     string
		list     []diskEntry
		complete bool
		want     string
	}{
		{"list", list, true, head + folders + "\n" + end},
		{"partial list", list, false, head + folders + partial + "\n" + end},
		{"no list", nil, true, head + end},
		{"partial scan with no list", nil, false, head + end},
	} {
		if got := diskNoticeText(1932735283, 33<<30, c.list, c.complete, same); got != c.want {
			t.Errorf("%s:\n%q\nwant\n%q", c.name, got, c.want)
		}
	}
}

func TestDiskNoticeNames(t *testing.T) {
	secret := "ghp_" + strings.Repeat("A1b2", 9)
	redact := security.NewRedactor(nil).Redact
	for _, c := range []struct{ name, in, want string }{
		{"new line", "~/a\nb\tc", "`~/a b c`"},
		{"format characters", "~/a\u202eb\u200bc", "`~/a b c`"},
		{"backtick", "~/a`b", "`~/a'b`"},
		{"url", "~/www.evil.example [x](https:evil)", "`~/www.evil.example [x](https:evil)`"},
		{"60 characters", "~/" + strings.Repeat("é", 58), "`~/" + strings.Repeat("é", 58) + "`"},
		{"61 characters", "~/" + strings.Repeat("é", 59), "`~/" + strings.Repeat("é", 57) + "…`"},
		// The cut at 60 characters is inside the secret, so the redactor must run before the cut.
		{"secret at the cut", "~/" + strings.Repeat("d", 30) + " " + secret, "`~/" + strings.Repeat("d", 30) + " " + security.Mask(secret) + "`"},
	} {
		got := diskNoticeText(0, 1<<30, []diskEntry{{c.in, 1 << 30}}, true, redact)
		if !strings.Contains(got, "\n• "+c.want+": 1.0 GB\n") {
			t.Errorf("%s: %q, want the name %q", c.name, got, c.want)
		}
	}
}

// diskT0 is the start time of the disk tests.
var diskT0 = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

// diskFake holds the values that the hooks of the disk task return.
type diskFake struct {
	free, total uint64
	spaceErr    error
	now         time.Time
	list        []diskEntry
	complete    bool
	scans       int
}

// diskApp returns an App whose disk is almost full, with a limit of 2000000000 bytes.
func diskApp(t *testing.T, sendErr *error) (*App, *diskFake, *[]string, *bytes.Buffer) {
	t.Helper()
	a, sent, buf := scanApp(t, sendErr)
	a.Cfg.Doctor.MinFreeBytes = 2000000000
	a.Redactor = security.NewRedactor(nil)
	f := &diskFake{free: 1999999999, total: 33 << 30, now: diskT0, complete: true}
	a.clock = func() time.Time { return f.now }
	hookDisk(a, f)
	return a, f, sent, buf
}

// hookDisk gives a a new disk state with the hooks of f, as after a restart.
func hookDisk(a *App, f *diskFake) {
	a.disk = diskState{
		space: func(string) (uint64, uint64, error) { return f.free, f.total, f.spaceErr },
		largest: func(context.Context, string, string, time.Duration) ([]diskEntry, bool) {
			f.scans++
			return f.list, f.complete
		},
	}
}

func TestDiskNoticeRules(t *testing.T) {
	var sendErr error
	a, f, sent, buf := diskApp(t, &sendErr)
	f.list = []diskEntry{{"~/projects", 5 << 30}}
	step := func(name string, after time.Duration, free uint64, want int) {
		t.Helper()
		f.now, f.free = f.now.Add(after), free
		a.checkDiskSpace(ctx)
		if len(*sent) != want {
			t.Fatalf("%s: %d messages, want %d", name, len(*sent), want)
		}
	}
	const low, limit = 1999999999, 2000000000
	step("at the limit", 0, limit, 0)
	step("under the limit", 0, low, 1)
	if v, _, _ := a.DB.KVGet(ctx, "disk_notice_at"); v != strconv.FormatInt(diskT0.UnixMilli(), 10) {
		t.Fatalf("stored time %q", v)
	}
	if !strings.Contains((*sent)[0], "• `~/projects`: 5.0 GB\n") || strings.Contains(buf.String(), "projects") {
		t.Fatalf("the message names the folder and the log does not: %q %s", (*sent)[0], buf.String())
	}
	step("one second before 7 days", 7*24*time.Hour-time.Second, low, 1)
	hookDisk(a, f)
	step("after a restart", 0, low, 1)
	if f.scans != 1 {
		t.Fatalf("%d scans; a scan runs only for a notice that is due", f.scans)
	}
	step("after 7 days", time.Second, low, 2)
	step("one byte under the rearm", time.Hour, limit+1<<30-1, 2)
	step("low again with no rearm", time.Hour, low, 2)
	step("at the rearm", time.Hour, limit+1<<30, 2)
	if _, ok, _ := a.DB.KVGet(ctx, "disk_notice_at"); ok {
		t.Fatal("the rearm must delete the saved time")
	}
	step("low again after the rearm", time.Hour, low, 3)
}

func TestDiskNoticeFailedSend(t *testing.T) {
	sendErr := errors.New("telegram: 502")
	a, f, sent, _ := diskApp(t, &sendErr)
	a.checkDiskSpace(ctx)
	if _, ok, _ := a.DB.KVGet(ctx, "disk_notice_at"); ok || len(*sent) != 1 {
		t.Fatalf("a failed send stores no time: %v %d", ok, len(*sent))
	}
	sendErr = nil
	f.now = diskT0.Add(30*time.Minute - time.Second)
	a.checkDiskSpace(ctx)
	if len(*sent) != 1 {
		t.Fatal("the next try comes 30 minutes after a failed send")
	}
	f.now = diskT0.Add(30 * time.Minute)
	a.checkDiskSpace(ctx)
	if _, ok, _ := a.DB.KVGet(ctx, "disk_notice_at"); !ok || len(*sent) != 2 {
		t.Fatalf("the second try sends and stores the time: %v %d", ok, len(*sent))
	}
}

func TestDiskNoticeNoOwnerChat(t *testing.T) {
	sendErr := error(telegram.ErrNoOwnerChat)
	a, f, sent, buf := diskApp(t, &sendErr)
	a.checkDiskSpace(ctx)
	f.now = diskT0.Add(time.Hour)
	a.checkDiskSpace(ctx)
	if _, ok, _ := a.DB.KVGet(ctx, "disk_notice_at"); !ok || len(*sent) != 1 || strings.Count(buf.String(), "level=WARN") != 1 {
		t.Fatalf("no owner chat counts as sent, with one warning: %v %d %s", ok, len(*sent), buf.String())
	}
}

func TestDiskNoticeStoppedLookup(t *testing.T) {
	var sendErr error
	a, _, _, buf := diskApp(t, &sendErr)
	stopped, cancel := context.WithCancel(ctx)
	a.ownerSend = func(context.Context, string) error {
		cancel()
		return telegram.ErrNoOwnerChat
	}
	a.checkDiskSpace(stopped)
	if _, ok, _ := a.DB.KVGet(ctx, "disk_notice_at"); ok || strings.Contains(buf.String(), "level=WARN") {
		t.Fatalf("a stop is no sent notice and no warning: %v %s", ok, buf.String())
	}
}

func TestDiskNoticeReadsTheSavedTimeAgain(t *testing.T) {
	var sendErr error
	a, f, sent, buf := diskApp(t, &sendErr)
	if err := a.DB.KVSet(ctx, "disk_notice_at", strconv.FormatInt(diskT0.UnixMilli(), 10)); err != nil {
		t.Fatal(err)
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := a.DB.ExecContext(ctx, "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("kv", "kv_away")
	f.free = 2000000000
	for range 2 {
		a.checkDiskSpace(ctx)
	}
	rename("kv_away", "kv")
	f.free, f.now = 1999999999, diskT0.Add(time.Hour)
	a.checkDiskSpace(ctx)
	if len(*sent) != 0 || strings.Count(buf.String(), "level=WARN") != 1 {
		t.Fatalf("the saved time stops the notice, and two failed reads give one warning: %d %s", len(*sent), buf.String())
	}
}

// A full disk can refuse each read and write of the kv table. The time in memory stops a repeat.
func TestDiskNoticeWithoutTheTable(t *testing.T) {
	var sendErr error
	a, f, sent, _ := diskApp(t, &sendErr)
	if _, err := a.DB.ExecContext(ctx, "DROP TABLE kv"); err != nil {
		t.Fatal(err)
	}
	a.checkDiskSpace(ctx)
	f.now = diskT0.Add(time.Hour)
	a.checkDiskSpace(ctx)
	if len(*sent) != 1 {
		t.Fatalf("%d messages, want 1", len(*sent))
	}
}

func TestDiskNoticeUnreadableSpace(t *testing.T) {
	var sendErr error
	for name, bad := range map[string]diskFake{
		"error":      {spaceErr: errors.New("input/output error"), total: 33 << 30},
		"total of 0": {},
	} {
		a, f, sent, buf := diskApp(t, &sendErr)
		f.free, f.total, f.spaceErr = bad.free, bad.total, bad.spaceErr
		for range 3 {
			a.checkDiskSpace(ctx)
			f.now = f.now.Add(5 * time.Minute)
		}
		if len(*sent) != 0 || strings.Count(buf.String(), "level=WARN") != 1 {
			t.Fatalf("%s: no message and one warning: %d %s", name, len(*sent), buf.String())
		}
	}
}

// diskTick returns the task "disk" of the tick table.
func diskTick(t *testing.T, a *App) func(context.Context) {
	t.Helper()
	tasks := a.newTickTasks()
	last := tasks[len(tasks)-1]
	if last.name != "disk" {
		t.Fatal(last.name)
	}
	return last.run
}

func TestDiskTickThrottle(t *testing.T) {
	var sendErr error
	a, f, _, _ := diskApp(t, &sendErr)
	reads := 0
	a.disk.space = func(dir string) (uint64, uint64, error) {
		if dir != a.DataDir {
			t.Errorf("read of %q", dir)
		}
		reads++
		return 10 << 30, 33 << 30, nil
	}
	tick := diskTick(t, a)
	for _, at := range []time.Duration{0, 5*time.Minute - time.Second, 5 * time.Minute} {
		f.now = diskT0.Add(at)
		tick(ctx)
		a.disk.job.wait()
	}
	if reads != 2 {
		t.Fatalf("%d reads, want 2", reads)
	}
}

func TestDiskNoticeEndsAtClose(t *testing.T) {
	var sendErr error
	entered := make(chan struct{})
	block := func(ctx context.Context) {
		close(entered)
		<-ctx.Done()
	}
	t.Run("in the scan", func(t *testing.T) {
		a, _, sent, _ := diskApp(t, &sendErr)
		a.disk.largest = func(ctx context.Context, _, _ string, limit time.Duration) ([]diskEntry, bool) {
			if limit != 20*time.Second {
				t.Errorf("scan limit %s", limit)
			}
			block(ctx)
			return nil, false
		}
		diskTick(t, a)(ctx)
		<-entered
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
		if len(*sent) != 0 {
			t.Fatalf("a stop by Close sends nothing: %q", *sent)
		}
	})
	entered = make(chan struct{})
	t.Run("in the send", func(t *testing.T) {
		a, _, _, buf := diskApp(t, &sendErr)
		a.ownerSend = func(ctx context.Context, _ string) error {
			if end, ok := ctx.Deadline(); !ok || time.Until(end) > 30*time.Second {
				t.Errorf("the send needs a limit of 30 seconds: %v %v", end, ok)
			}
			block(ctx)
			return ctx.Err()
		}
		diskTick(t, a)(ctx)
		<-entered
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(buf.String(), "level=WARN") {
			t.Fatalf("a stop is no send error: %s", buf.String())
		}
	})
}
