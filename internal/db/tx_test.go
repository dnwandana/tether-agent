package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

func txDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

const insertAB = `INSERT INTO kv(key, value) VALUES ('a', '1'), ('b', '22')`

func TestInTxKeepsChanges(t *testing.T) {
	d, ctx := txDB(t), context.Background()
	err := d.InTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, insertAB)
		return err
	})
	keys, err2 := Column[string](ctx, d, `SELECT key FROM kv WHERE key IN ('a', 'b') ORDER BY key`)
	if err != nil || err2 != nil || !slices.Equal(keys, []string{"a", "b"}) {
		t.Fatal(err, err2, keys)
	}
}

func TestInTxRollsBackAndReturnsRawError(t *testing.T) {
	d, ctx := txDB(t), context.Background()
	errStop := errors.New("stop")
	err := d.InTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, insertAB); err != nil {
			return err
		}
		return errStop
	})
	n, err2 := Column[int64](ctx, d, `SELECT count(*) FROM kv WHERE key IN ('a', 'b')`)
	if err != errStop || err2 != nil || !slices.Equal(n, []int64{0}) {
		t.Fatal(err, err2, n)
	}
}

func TestInTxBeginErrorSkipsFn(t *testing.T) {
	d := txDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	err := d.InTx(ctx, func(*sql.Tx) error { called = true; return nil })
	if !errors.Is(err, context.Canceled) || called {
		t.Fatal(err, called)
	}
}

func TestColumnTypesAndErrors(t *testing.T) {
	d, ctx := txDB(t), context.Background()
	err := d.InTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, insertAB); err != nil {
			return err
		}
		lens, err := Column[int64](ctx, tx, `SELECT length(value) FROM kv WHERE key IN (?, ?) ORDER BY key`, "a", "b")
		if err != nil || !slices.Equal(lens, []int64{1, 2}) {
			t.Fatal(err, lens)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if none, err := Column[string](ctx, d, `SELECT key FROM kv WHERE key = 'none'`); err != nil || none != nil {
		t.Fatal(err, none)
	}
	if _, err := Column[int64](ctx, d, `SELECT 'x'`); err == nil {
		t.Fatal("a scan error must come back")
	}
}
