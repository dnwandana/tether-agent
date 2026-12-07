package db

import (
	"context"
	"database/sql"
)

// Querier is a *sql.Tx, a *sql.DB, or a *DB.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Column returns the first column of each row of the query as a slice of T. It returns
// nil when the query gives no rows. It closes the rows before it returns, so the caller
// can run the next statement on the one connection of the pool.
func Column[T any](ctx context.Context, q Querier, query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// InTx runs fn in one transaction. It makes the changes permanent when fn returns nil.
// It rolls them back when fn returns an error. It returns the raw error of BeginTx, of
// fn, or of the commit, with no wrap, so each caller keeps its own error text.
// The pool has one connection. Code inside fn must query through the *sql.Tx and never
// through the *DB, or the call deadlocks.
func (d *DB) InTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
