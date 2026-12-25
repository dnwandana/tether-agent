package security

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A guarded row has the value "guarded". The migration comment that lists only read-only and
// full is older than this value.

// The values of /mode for a chat or a topic. A scope with no row in chat_modes has the
// default of DefaultMode. A stored row of any value wins.
const (
	ModeReadOnly = "read-only"
	ModeGuarded  = "guarded"
	ModeAuto     = "auto"
)

// NormalizeMode returns "auto" for the old spelling "full", and mode for each other value.
func NormalizeMode(mode string) string {
	if mode == "full" {
		return ModeAuto
	}
	return mode
}

// SingleOwner reports whether only the owner writes in scope: the CLI, the dashboard, or a
// private chat of an owner. A group shares its scope with each sender of the group.
func (g *Gate) SingleOwner(ctx context.Context, scope string) bool {
	if g == nil {
		return false
	}
	if scope == "cli" || scope == "dashboard" {
		return true
	}
	parts := strings.Split(scope, ":")
	if len(parts) != 3 || parts[0] != "telegram" {
		return false
	}
	if !allDigits(parts[1]) || !allDigits(parts[2]) {
		return false
	}
	chatID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || chatID <= 0 {
		return false
	}
	if g.OwnerPrivateChat == nil {
		return false
	}
	return g.OwnerPrivateChat(ctx, chatID)
}

// allDigits reports whether s is not empty and holds only the digits 0-9.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// DefaultMode returns the mode of scope when chat_modes has no row: ModeAuto for a
// single-owner scope when ChatMode is auto, else ModeGuarded. A nil gate and an empty scope
// give ModeGuarded.
func (g *Gate) DefaultMode(ctx context.Context, scope string) string {
	if g != nil && scope != "" && NormalizeMode(g.ChatMode) == ModeAuto && g.SingleOwner(ctx, scope) {
		return ModeAuto
	}
	return ModeGuarded
}

// modeState returns the /mode value of scope (ModeReadOnly, ModeAuto, or "" for guarded),
// whether the value is the default of the scope, and the query error. With withDefault, no
// row gives the default of the scope. Else no row gives "", which skips the owner hook. An
// error gives "" and false.
func (g *Gate) modeState(ctx context.Context, scope string, withDefault bool) (mode string, isDefault bool, err error) {
	if g == nil || g.DB == nil || scope == "" {
		return "", false, nil
	}
	var stored string
	err = g.DB.QueryRowContext(ctx, "SELECT mode FROM chat_modes WHERE scope=?", scope).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		// The scan closed the row, so the owner hook can read the database now.
		if withDefault && g.DefaultMode(ctx, scope) == ModeAuto {
			return ModeAuto, true, nil
		}
		return "", true, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("mode: read the mode of %q: %w", scope, err)
	}
	stored = NormalizeMode(stored)
	if stored != ModeReadOnly && stored != ModeAuto {
		return "", false, nil
	}
	return stored, false, nil
}

// ModeInfo returns the /mode value of scope (ModeReadOnly, ModeAuto, or "" for guarded) and
// whether the value is the default of the scope. A scope with no row has the default of the
// scope. A nil DB or an empty scope gives "" with no query. A query error gives "" and one
// log line, so an error never gives auto.
func (g *Gate) ModeInfo(ctx context.Context, scope string) (mode string, isDefault bool) {
	mode, isDefault, err := g.modeState(ctx, scope, true)
	if err != nil {
		g.logf("mode: read failed, the chat counts as guarded", "scope", scope, "err", err)
		return "", false
	}
	return mode, isDefault
}

// ModeOf returns the /mode value of scope: ModeReadOnly, ModeAuto, or "" for guarded. It
// follows ModeInfo, so an error never gives auto.
func (g *Gate) ModeOf(ctx context.Context, scope string) string {
	mode, _ := g.ModeInfo(ctx, scope)
	return mode
}

// ModeCheck returns the stored /mode value of scope (ModeReadOnly, ModeAuto, or "" for
// guarded), and the query error. A scope with no row gives "", not the default of the scope.
// Dispatch and the child agent test only for read-only, and a default is never read-only, so
// the check skips the owner hook at each tool call. Dispatch uses the error to refuse the
// tools that are not on the read-only allow list.
func (g *Gate) ModeCheck(ctx context.Context, scope string) (string, error) {
	mode, _, err := g.modeState(ctx, scope, false)
	return mode, err
}

// SetMode saves the /mode value of scope, ModeGuarded too, as a row. A stored row wins over the
// default of the scope. Another value, an empty scope, or a nil DB is an error.
func (g *Gate) SetMode(ctx context.Context, scope, mode string) error {
	if g == nil || g.DB == nil {
		return errors.New("mode: no state.db, cannot save the mode")
	}
	if scope == "" {
		return errors.New("mode: the scope is empty")
	}
	mode = NormalizeMode(mode)
	switch mode {
	case ModeReadOnly, ModeGuarded, ModeAuto:
		_, err := g.DB.ExecContext(ctx,
			"INSERT INTO chat_modes(scope, mode, set_at) VALUES (?, ?, ?) ON CONFLICT(scope) DO UPDATE SET mode=excluded.mode, set_at=excluded.set_at",
			scope, mode, time.Now().UnixMilli())
		if err != nil {
			return fmt.Errorf("mode: save the mode of %q: %w", scope, err)
		}
	default:
		return fmt.Errorf("mode: unknown mode %q; use read-only, guarded, or auto", mode)
	}
	return nil
}

// MoveModeScopes moves the modes of the scopes that start with oldPrefix to newPrefix. A row of
// the new prefix with the same rest stays, because it is newer. Both steps run in one
// transaction. It returns the number of rows moved. A nil gate or a nil DB gives 0 and nil.
func (g *Gate) MoveModeScopes(ctx context.Context, oldPrefix, newPrefix string) (int64, error) {
	if g == nil || g.DB == nil {
		return 0, nil
	}
	tx, err := g.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("mode: move the scopes %q: %w", oldPrefix, err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	res, err := tx.ExecContext(ctx,
		"UPDATE OR IGNORE chat_modes SET scope = ? || substr(scope, ?) WHERE substr(scope, 1, ?) = ?",
		newPrefix, len(oldPrefix)+1, len(oldPrefix), oldPrefix)
	if err != nil {
		return 0, fmt.Errorf("mode: move the scopes %q: %w", oldPrefix, err)
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM chat_modes WHERE substr(scope, 1, ?) = ?", len(oldPrefix), oldPrefix); err != nil {
		return 0, fmt.Errorf("mode: clear the scopes %q: %w", oldPrefix, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("mode: move the scopes %q: %w", oldPrefix, err)
	}
	return n, nil
}

// ScopeMode is one row of chat_modes: a scope with a stored mode, its mode, and the time of the
// last /mode change.
type ScopeMode struct {
	Scope, Mode string
	SetAt       time.Time
}

// ScopeModes returns the scopes with a stored mode (read-only, guarded, or auto), ordered by
// scope. A nil DB gives nil. It closes the rows before it returns.
func (g *Gate) ScopeModes(ctx context.Context) ([]ScopeMode, error) {
	if g == nil || g.DB == nil {
		return nil, nil
	}
	rows, err := g.DB.QueryContext(ctx, "SELECT scope, mode, set_at FROM chat_modes ORDER BY scope")
	if err != nil {
		return nil, fmt.Errorf("mode: list the scopes: %w", err)
	}
	defer rows.Close()
	var out []ScopeMode
	for rows.Next() {
		var r ScopeMode
		var at int64
		if err := rows.Scan(&r.Scope, &r.Mode, &at); err != nil {
			return nil, fmt.Errorf("mode: list the scopes: %w", err)
		}
		r.Mode = NormalizeMode(r.Mode)
		if r.Mode != ModeReadOnly && r.Mode != ModeGuarded && r.Mode != ModeAuto {
			continue
		}
		r.SetAt = time.UnixMilli(at)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mode: list the scopes: %w", err)
	}
	return out, nil
}

// HasAutoScope reports whether chat_modes has a row that reads as auto. A row with the old
// spelling counts. A nil gate or a nil DB gives false. It closes the rows before it returns.
func (g *Gate) HasAutoScope(ctx context.Context) (bool, error) {
	if g == nil || g.DB == nil {
		return false, nil
	}
	rows, err := g.DB.QueryContext(ctx, "SELECT mode FROM chat_modes")
	if err != nil {
		return false, fmt.Errorf("mode: list the scopes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mode string
		if err := rows.Scan(&mode); err != nil {
			return false, fmt.Errorf("mode: list the scopes: %w", err)
		}
		if NormalizeMode(mode) == ModeAuto {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("mode: list the scopes: %w", err)
	}
	return false, nil
}
