package dbtest

import (
	"context"
	"database/sql/driver"
	"reflect"
	"sync"
	"sync/atomic"

	"github.com/dnwandana/tether-agent/internal/db"
)

// QueryCounts holds the work that one counted DB did since the last reset.
// Queries counts the statements that return rows. Statements counts each
// statement that runs. Rows counts each row that Rows.Next gives.
type QueryCounts struct {
	Queries, Statements, Rows int64
}

// counter holds the live counts of one counted DB.
type counter struct {
	queries    atomic.Int64
	statements atomic.Int64
	rows       atomic.Int64
}

func (c *counter) reset() {
	c.queries.Store(0)
	c.statements.Store(0)
	c.rows.Store(0)
}

// counters maps a counted *db.DB to its counter.
var counters sync.Map

// Counted makes Open count the queries, the statements, and the rows of the
// DB. The counts start at zero after the pragma and migration checks of Open.
func Counted() Option {
	return func(o *options) {
		c := &counter{}
		o.wrap = func(base driver.Connector) driver.Connector {
			return &countConnector{inner: base, c: c}
		}
		o.afterOpen = append(o.afterOpen, func(d *db.DB) {
			counters.Store(d, c)
			c.reset()
		})
	}
}

// Counts returns the counts of a counted DB. An uncounted DB gives zero.
func Counts(d *db.DB) QueryCounts {
	v, ok := counters.Load(d)
	if !ok {
		return QueryCounts{}
	}
	c := v.(*counter)
	return QueryCounts{Queries: c.queries.Load(), Statements: c.statements.Load(), Rows: c.rows.Load()}
}

// ResetCounts sets the counts of a counted DB to zero. It does nothing on an
// uncounted DB.
func ResetCounts(d *db.DB) {
	if v, ok := counters.Load(d); ok {
		v.(*counter).reset()
	}
}

type countConnector struct {
	inner driver.Connector
	c     *counter
}

func (k *countConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := k.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &countConn{inner: conn, c: k.c}, nil
}

func (k *countConnector) Driver() driver.Driver { return k.inner.Driver() }

type countConn struct {
	inner driver.Conn
	c     *counter
}

var (
	_ driver.Conn               = (*countConn)(nil)
	_ driver.ExecerContext      = (*countConn)(nil)
	_ driver.QueryerContext     = (*countConn)(nil)
	_ driver.ConnBeginTx        = (*countConn)(nil)
	_ driver.ConnPrepareContext = (*countConn)(nil)
	_ driver.Pinger             = (*countConn)(nil)
	_ driver.SessionResetter    = (*countConn)(nil)
	_ driver.Validator          = (*countConn)(nil)
)

func (c *countConn) Prepare(query string) (driver.Stmt, error) {
	st, err := c.inner.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &countStmt{inner: st, c: c.c}, nil
}

func (c *countConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var st driver.Stmt
	var err error
	if p, ok := c.inner.(driver.ConnPrepareContext); ok {
		st, err = p.PrepareContext(ctx, query)
	} else {
		st, err = c.inner.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &countStmt{inner: st, c: c.c}, nil
}

func (c *countConn) Close() error { return c.inner.Close() }

func (c *countConn) Begin() (driver.Tx, error) {
	//lint:ignore SA1019 the driver.Conn and driver.Stmt interfaces still require this method.
	return c.inner.Begin()
}

func (c *countConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.inner.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	//lint:ignore SA1019 the driver.Conn and driver.Stmt interfaces still require this method.
	return c.inner.Begin()
}

func (c *countConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	e, ok := c.inner.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	res, err := e.ExecContext(ctx, query, args)
	if err == nil {
		c.c.statements.Add(1)
	}
	return res, err
}

func (c *countConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q, ok := c.inner.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	rows, err := q.QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	c.c.queries.Add(1)
	c.c.statements.Add(1)
	return &countRows{inner: rows, c: c.c}, nil
}

func (c *countConn) Ping(ctx context.Context) error {
	if p, ok := c.inner.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *countConn) ResetSession(ctx context.Context) error {
	if r, ok := c.inner.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *countConn) IsValid() bool {
	if v, ok := c.inner.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

type countStmt struct {
	inner driver.Stmt
	c     *counter
}

var (
	_ driver.Stmt             = (*countStmt)(nil)
	_ driver.StmtExecContext  = (*countStmt)(nil)
	_ driver.StmtQueryContext = (*countStmt)(nil)
)

func (s *countStmt) Close() error  { return s.inner.Close() }
func (s *countStmt) NumInput() int { return s.inner.NumInput() }

func (s *countStmt) Exec(args []driver.Value) (driver.Result, error) {
	//lint:ignore SA1019 the driver.Conn and driver.Stmt interfaces still require this method.
	res, err := s.inner.Exec(args)
	if err == nil {
		s.c.statements.Add(1)
	}
	return res, err
}

func (s *countStmt) Query(args []driver.Value) (driver.Rows, error) {
	//lint:ignore SA1019 the driver.Conn and driver.Stmt interfaces still require this method.
	rows, err := s.inner.Query(args)
	if err != nil {
		return nil, err
	}
	s.c.queries.Add(1)
	s.c.statements.Add(1)
	return &countRows{inner: rows, c: s.c}, nil
}

func (s *countStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	e, ok := s.inner.(driver.StmtExecContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	res, err := e.ExecContext(ctx, args)
	if err == nil {
		s.c.statements.Add(1)
	}
	return res, err
}

func (s *countStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	q, ok := s.inner.(driver.StmtQueryContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	rows, err := q.QueryContext(ctx, args)
	if err != nil {
		return nil, err
	}
	s.c.queries.Add(1)
	s.c.statements.Add(1)
	return &countRows{inner: rows, c: s.c}, nil
}

type countRows struct {
	inner driver.Rows
	c     *counter
}

var (
	_ driver.Rows                           = (*countRows)(nil)
	_ driver.RowsColumnTypeDatabaseTypeName = (*countRows)(nil)
	_ driver.RowsColumnTypeLength           = (*countRows)(nil)
	_ driver.RowsColumnTypeNullable         = (*countRows)(nil)
	_ driver.RowsColumnTypePrecisionScale   = (*countRows)(nil)
	_ driver.RowsColumnTypeScanType         = (*countRows)(nil)
)

func (r *countRows) Columns() []string { return r.inner.Columns() }
func (r *countRows) Close() error      { return r.inner.Close() }

func (r *countRows) Next(dest []driver.Value) error {
	err := r.inner.Next(dest)
	if err == nil {
		r.c.rows.Add(1)
	}
	return err
}

func (r *countRows) ColumnTypeDatabaseTypeName(index int) string {
	if v, ok := r.inner.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return v.ColumnTypeDatabaseTypeName(index)
	}
	return ""
}

func (r *countRows) ColumnTypeLength(index int) (int64, bool) {
	if v, ok := r.inner.(driver.RowsColumnTypeLength); ok {
		return v.ColumnTypeLength(index)
	}
	return 0, false
}

func (r *countRows) ColumnTypeNullable(index int) (bool, bool) {
	if v, ok := r.inner.(driver.RowsColumnTypeNullable); ok {
		return v.ColumnTypeNullable(index)
	}
	return false, false
}

func (r *countRows) ColumnTypePrecisionScale(index int) (int64, int64, bool) {
	if v, ok := r.inner.(driver.RowsColumnTypePrecisionScale); ok {
		return v.ColumnTypePrecisionScale(index)
	}
	return 0, 0, false
}

func (r *countRows) ColumnTypeScanType(index int) reflect.Type {
	if v, ok := r.inner.(driver.RowsColumnTypeScanType); ok {
		return v.ColumnTypeScanType(index)
	}
	return reflect.TypeFor[any]()
}
