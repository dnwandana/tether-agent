// Package dbtest opens a fast copy of a migrated state.db for tests and benchmarks. Production
// code must not import it.
package dbtest

import (
	"context"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	_ "modernc.org/sqlite" // registers the sqlite driver for callers that open a template read-only
)

// options holds the choices of one Open call.
type options struct {
	durable     bool
	seedVersion string
	seed        func(ctx context.Context, d *db.DB, end time.Time) error
	wrap        func(driver.Connector) driver.Connector
	afterOpen   []func(*db.DB)
}

// Option changes how Open builds and opens the copy.
type Option func(*options)

// Durable keeps the production pragmas, so fsync has a real cost. The copy goes into a run-*
// folder of CacheDir, because a tmpfs TMPDIR makes fsync free.
func Durable() Option {
	return func(o *options) { o.durable = true }
}

// CacheDir returns the folder of the templates. It is os.UserCacheDir()/tether-dbtest, or
// os.TempDir()/tether-dbtest when os.UserCacheDir fails, when the parent of the user cache
// folder does not exist, or when the folder cannot be made there. A test can set HOME to a
// folder that does not exist, so CacheDir resolves the path at each call, and it does not
// make a missing HOME.
func CacheDir() string {
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		if _, err := os.Stat(filepath.Dir(base)); err == nil {
			dir := filepath.Join(base, "tether-dbtest")
			if os.MkdirAll(dir, 0o700) == nil {
				return dir
			}
		}
	}
	return filepath.Join(os.TempDir(), "tether-dbtest")
}

// Open copies a migrated template into a new folder, opens the copy, and closes it when the
// test ends. It stops the test with tb.Fatalf on an error.
func Open(tb testing.TB, opts ...Option) *db.DB {
	tb.Helper()
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	tmpl, err := template(&o)
	if err != nil {
		tb.Fatalf("dbtest: build the template: %v", err)
	}
	var dir string
	if o.durable {
		if err := os.MkdirAll(CacheDir(), 0o700); err != nil {
			tb.Fatalf("dbtest: make %s: %v", CacheDir(), err)
		}
		dir, err = os.MkdirTemp(CacheDir(), "run-*")
		if err != nil {
			tb.Fatalf("dbtest: make a run folder in %s: %v", CacheDir(), err)
		}
		// Registered first, so it runs after the close below.
		tb.Cleanup(func() { os.RemoveAll(dir) })
		if strings.HasPrefix(dir, os.TempDir()) {
			tb.Logf("dbtest: the durable copy is in %s, because the user cache folder is not available. "+
				"A tmpfs there makes an fsync cost nothing", dir)
		}
	} else {
		dir = tb.TempDir()
	}
	path := filepath.Join(dir, "state.db")
	if err := copyFile(tmpl, path); err != nil {
		tb.Fatalf("dbtest: copy %s to %s: %v", tmpl, path, err)
	}
	var pragmas []string
	if !o.durable {
		pragmas = []string{"synchronous(OFF)"}
	}
	d, err := db.OpenWith(path, db.Options{Wrap: o.wrap, Pragmas: pragmas})
	if err != nil {
		tb.Fatalf("dbtest: open %s: %v", path, err)
	}
	tb.Cleanup(func() { d.Close() })
	for _, f := range o.afterOpen {
		f(d)
	}
	return d
}

// copyFile copies the main file of a template with mode 0600.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

var (
	buildMu  sync.Mutex
	buildSeq int
)

// migrationHash returns the first 16 hex characters of the SHA-256 of the migration files. It
// returns v<LatestVersion> when the folder cannot be read, for example in a -trimpath build.
func migrationHash() string {
	fallback := fmt.Sprintf("v%d", db.LatestVersion())
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return fallback
	}
	dir := filepath.Join(filepath.Dir(file), "..", "db", "migrations")
	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil || len(entries) == 0 {
		return fallback
	}
	h := sha256.New()
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return fallback
		}
		h.Write([]byte(e.Name()))
		h.Write([]byte{0})
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// template returns the path of the template for o. It builds the file when it does not exist.
func template(o *options) (string, error) {
	buildMu.Lock()
	defer buildMu.Unlock()
	dir := CacheDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	hash := migrationHash()
	now := time.Now().UTC()
	name := "empty-" + hash + ".db"
	if o.seed != nil {
		name = "seeded-" + hash + "-" + o.seedVersion + "-" + now.Format("20060102") + ".db"
	}
	final := filepath.Join(dir, name)
	if fi, err := os.Stat(final); err == nil && fi.Mode().IsRegular() {
		return final, nil
	}
	buildSeq++
	tmp := fmt.Sprintf("%s.tmp-%d-%d", final, os.Getpid(), buildSeq)
	defer removeSidecars(tmp)
	if err := build(tmp, o, now); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return "", err
	}
	prune(dir, hash, now)
	return final, nil
}

// build writes a migrated, checkpointed template file at path.
func build(path string, o *options, now time.Time) error {
	d, err := db.OpenWith(path, db.Options{Pragmas: []string{"synchronous(OFF)"}})
	if err != nil {
		return err
	}
	ctx := context.Background()
	if o.seed != nil {
		if err := o.seed(ctx, d, now); err != nil {
			d.Close()
			return fmt.Errorf("seed: %w", err)
		}
	}
	if _, err := d.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		d.Close()
		return fmt.Errorf("checkpoint: %w", err)
	}
	return d.Close()
}

// removeSidecars removes the -wal, -shm, and .lock files of a temp template name.
func removeSidecars(tmp string) {
	for _, s := range []string{"-wal", "-shm", ".lock"} {
		os.Remove(tmp + s)
	}
}

// prune removes the template files and the run-* folders that are older than one day. It keeps
// the current template names.
func prune(dir, hash string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-24 * time.Hour)
	today := now.Format("20060102")
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, name)
		fi, err := e.Info()
		if err != nil || !fi.ModTime().Before(cutoff) {
			continue
		}
		switch {
		case e.IsDir():
			if strings.HasPrefix(name, "run-") {
				os.RemoveAll(path)
			}
		case strings.HasPrefix(name, "empty-") || strings.HasPrefix(name, "seeded-") || strings.Contains(name, ".tmp-"):
			if name == "empty-"+hash+".db" ||
				(strings.HasPrefix(name, "seeded-"+hash+"-") && strings.HasSuffix(name, "-"+today+".db")) {
				continue
			}
			os.Remove(path)
		}
	}
}
