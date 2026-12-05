package dbtest

import (
	"context"
	"testing"
)

func TestCountedCountsOneKnownQuery(t *testing.T) {
	ctx := context.Background()
	d := Open(t, Counted())
	if got := Counts(d); got != (QueryCounts{}) {
		t.Fatalf("Open must reset the counts, got %+v", got)
	}
	for _, q := range []string{`CREATE TABLE t (x INTEGER)`, `INSERT INTO t VALUES (1), (2), (3)`} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := d.QueryContext(ctx, `SELECT x FROM t ORDER BY x`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	rows.Close()
	if got, want := Counts(d), (QueryCounts{Queries: 1, Statements: 3, Rows: 3}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	ResetCounts(d)
	if got := Counts(d); got != (QueryCounts{}) {
		t.Fatalf("ResetCounts left %+v", got)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if got, want := Counts(d), (QueryCounts{Queries: 1, Statements: 1, Rows: 1}); got != want {
		t.Fatalf("QueryRow: got %+v, want %+v", got, want)
	}

	ResetCounts(d)
	st, err := d.PrepareContext(ctx, `SELECT x FROM t WHERE x > ?`)
	if err != nil {
		t.Fatal(err)
	}
	rows, err = st.QueryContext(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	rows.Close()
	st.Close()
	if got, want := Counts(d), (QueryCounts{Queries: 1, Statements: 1, Rows: 2}); got != want {
		t.Fatalf("prepared statement: got %+v, want %+v", got, want)
	}

	ResetCounts(d)
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO t VALUES (4)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got, want := Counts(d), (QueryCounts{Statements: 1}); got != want {
		t.Fatalf("transaction: got %+v, want %+v", got, want)
	}
}

func TestCountsOfUncountedDBAreZero(t *testing.T) {
	d := Open(t)
	if _, err := d.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
	ResetCounts(d) // must not panic
	if got := Counts(d); got != (QueryCounts{}) {
		t.Fatalf("got %+v", got)
	}
}

func TestCountedCopiesAreSeparate(t *testing.T) {
	a, b := Open(t, Counted()), Open(t, Counted())
	if _, err := a.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
	if got := Counts(b); got != (QueryCounts{}) {
		t.Fatalf("a statement on one DB counts on the other: %+v", got)
	}
}
