package app

import (
	"bytes"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"
)

// kvHas reads the kv key and reports whether it exists.
func kvHas(t *testing.T, a *App, key string) (string, bool) {
	t.Helper()
	v, ok, err := a.DB.KVGet(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

// markAware records that the last run was a gateway of version v that writes the clean-stop
// key: the aware key and the last version both hold v.
func markAware(t *testing.T, a *App, v string) {
	t.Helper()
	if err := a.DB.KVSet(ctx, CleanStopAwareKey, v); err != nil {
		t.Fatal(err)
	}
	if err := a.DB.KVSet(ctx, LastVersionKey, v); err != nil {
		t.Fatal(err)
	}
}

// logTo makes the log of a go to buf.
func logTo(a *App) *bytes.Buffer {
	var buf bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&buf, nil))
	return &buf
}

func TestCleanStopKeys(t *testing.T) {
	if CleanStopKey != "gateway.clean_stop" || UncleanAtKey != "gateway.unclean_at" || CleanStopAwareKey != "gateway.clean_stop_aware" {
		t.Fatal(CleanStopKey, UncleanAtKey, CleanStopAwareKey)
	}
}

// A clean stop writes the key. The next start removes it, sets the aware key, and logs no
// warning.
func TestCleanStopThenStart(t *testing.T) {
	a := gatewayApp(t, "", "")
	logs := logTo(a)
	WriteAliveAt(ctx, a.DB)
	a.WriteCleanStop(ctx)
	if _, ok := kvHas(t, a, CleanStopKey); !ok {
		t.Fatal("a clean stop must write the key")
	}
	markAware(t, a, "")
	a.CheckUncleanStop(ctx)
	if _, ok := kvHas(t, a, CleanStopKey); ok {
		t.Fatal("the start must remove the key")
	}
	if _, ok := kvHas(t, a, UncleanAtKey); ok || strings.Contains(logs.String(), "did not stop cleanly") {
		t.Fatal("a clean stop gives no warning:", logs.String())
	}
}

// A heartbeat with no clean-stop key is an unclean stop. The warning names the heartbeat,
// and unclean_at keeps its time.
func TestUncleanStopWarns(t *testing.T) {
	a := gatewayApp(t, "", "")
	logs := logTo(a)
	beat := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	ms := strconv.FormatInt(beat.UnixMilli(), 10)
	if err := a.DB.KVSet(ctx, "gateway.alive_at", ms); err != nil {
		t.Fatal(err)
	}
	markAware(t, a, "")
	a.CheckUncleanStop(ctx)
	want := "gateway: the last run did not stop cleanly (last heartbeat 2026-12-01 09:30)"
	if !strings.Contains(logs.String(), want) {
		t.Fatal(logs.String())
	}
	if v, ok := kvHas(t, a, UncleanAtKey); !ok || v != ms {
		t.Fatal(v, ok)
	}
}

// A start after an older binary, which never wrote the clean-stop key, gives no warning. It
// sets the aware key, so the next start checks.
func TestUncleanStopSkippedAfterOlderBinary(t *testing.T) {
	a := gatewayApp(t, "", "")
	logs := logTo(a)
	WriteAliveAt(ctx, a.DB)
	a.CheckUncleanStop(ctx)
	if _, ok := kvHas(t, a, UncleanAtKey); ok || strings.Contains(logs.String(), "did not stop cleanly") {
		t.Fatal("no warning after an older binary:", logs.String())
	}
	if v, ok := kvHas(t, a, CleanStopAwareKey); !ok || v != a.version {
		t.Fatal("the start must set the aware key to the version:", v, ok)
	}
	// The first start of a new data dir has no heartbeat and gives no warning either.
	b := gatewayApp(t, "", "")
	blogs := logTo(b)
	markAware(t, b, "")
	b.CheckUncleanStop(ctx)
	if strings.Contains(blogs.String(), "did not stop cleanly") {
		t.Fatal(blogs.String())
	}
}

// After a downgrade, the older binary wrote no clean-stop key. The next start of the new
// binary gives no warning, because the aware key holds a version that is not the last
// version. The start after it checks again.
func TestUncleanStopSkippedAfterDowngrade(t *testing.T) {
	a := gatewayApp(t, "", "")
	a.version = "1.5.0"
	logs := logTo(a)
	// The new binary ran first. Then the older binary ran and stopped cleanly, but wrote no
	// clean-stop key.
	markAware(t, a, "1.5.0")
	if err := a.DB.KVSet(ctx, LastVersionKey, "1.4.0"); err != nil {
		t.Fatal(err)
	}
	WriteAliveAt(ctx, a.DB)
	a.CheckUncleanStop(ctx)
	if _, ok := kvHas(t, a, UncleanAtKey); ok || strings.Contains(logs.String(), "did not stop cleanly") {
		t.Fatal("no warning after a downgrade:", logs.String())
	}
	if v, ok := kvHas(t, a, CleanStopAwareKey); !ok || v != "1.5.0" {
		t.Fatal("the start must set the aware key to the version:", v, ok)
	}
	// BootNotice writes the last version. A crash of this run gives a warning at the next start.
	if err := a.DB.KVSet(ctx, LastVersionKey, "1.5.0"); err != nil {
		t.Fatal(err)
	}
	WriteAliveAt(ctx, a.DB)
	a.CheckUncleanStop(ctx)
	if _, ok := kvHas(t, a, UncleanAtKey); !ok || !strings.Contains(logs.String(), "did not stop cleanly") {
		t.Fatal("the start after the downgrade must check:", logs.String())
	}
}
