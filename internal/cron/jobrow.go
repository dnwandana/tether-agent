package cron

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Store) get(ctx context.Context, q querier, id string) (Job, error) {
	j, err := s.scan(q.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM cron_jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Job{}, fmt.Errorf("cron: read job %s: %w", id, err)
	}
	return j, nil
}

func (s *Store) query(ctx context.Context, q string, args ...any) ([]Job, error) {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("cron: read jobs: %w", err)
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := s.scan(rows)
		if err != nil {
			return nil, fmt.Errorf("cron: read jobs: %w", err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cron: read jobs: %w", err)
	}
	return out, nil
}

func (s *Store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	called := false
	var inner error
	err := s.DB.InTx(ctx, func(tx *sql.Tx) error {
		called = true
		inner = fn(tx)
		return inner
	})
	switch {
	case err == nil:
		return nil
	case !called:
		return fmt.Errorf("cron: begin transaction: %w", err)
	case inner != nil:
		return inner
	}
	return fmt.Errorf("cron: commit: %w", err)
}

// jobUpdateSQL sets each column of jobColumnList but id. Its arguments are rowArgs without the id,
// and then the id.
var jobUpdateSQL = "UPDATE cron_jobs SET " + strings.Join(updateTerms(), ", ") + " WHERE id=?"

func updateTerms() []string {
	terms := make([]string, 0, len(jobColumnList)-1)
	for _, c := range jobColumnList[1:] {
		terms = append(terms, c+"=?")
	}
	return terms
}

func (s *Store) write(ctx context.Context, tx *sql.Tx, j Job) error {
	args, err := rowArgs(j)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, jobUpdateSQL, append(args[1:], j.ID)...)
	if err != nil {
		return fmt.Errorf("cron: write job %s: %w", j.ID, err)
	}
	return nil
}

// rowArgs returns the values for jobColumns, in the same order.
func rowArgs(j Job) ([]any, error) {
	skills, err := jsonList(j.Skills)
	if err != nil {
		return nil, err
	}
	toolsets, err := jsonList(j.Toolsets)
	if err != nil {
		return nil, err
	}
	var model any
	if j.Model != nil {
		b, err := json.Marshal(j.Model)
		if err != nil {
			return nil, err
		}
		model = string(b)
	}
	origin, err := json.Marshal(j.Origin)
	if err != nil {
		return nil, err
	}
	return []any{j.ID, j.Name, j.Schedule, j.Prompt, j.Script, boolInt(j.NoAgent), j.Deliver, skills, model, toolsets,
		j.Workdir, j.RepeatLeft, boolInt(j.Enabled), string(origin), j.CreatedBySession,
		msOrNil(j.LastRun), msOrNil(j.NextRun), j.LastStatus, j.LastOutput, j.FailStreak, boolInt(j.DraftOnly),
		j.LastError, j.LastErrorKey, j.PauseReason, boolInt(j.Watch), strOrNil(j.WatchHash), strOrNil(j.WatchOutput),
		boolInt(j.Continuity), j.Effort, j.ScriptSHA256, j.Origin.UserID, boolInt(j.Origin.Kept),
		msOrZero(j.LimitSince), j.LimitTries, boolInt(j.LimitUsedTools), msOrZero(j.LimitReset)}, nil
}

type scanner interface{ Scan(dest ...any) error }

func (s *Store) scan(r scanner) (Job, error) {
	var (
		j                               Job
		noAgent, enabled, draftOnly     int
		skills, model, toolsets, origin sql.NullString
		lastRun, nextRun                sql.NullInt64
		watch, continuity               int
		watchHash, watchOutput          sql.NullString
		originKept                      int
		userID                          string
		limitSince, limitReset          int64
		limitUsedTools                  int
	)
	if err := r.Scan(&j.ID, &j.Name, &j.Schedule, &j.Prompt, &j.Script, &noAgent, &j.Deliver, &skills, &model,
		&toolsets, &j.Workdir, &j.RepeatLeft, &enabled, &origin, &j.CreatedBySession, &lastRun, &nextRun,
		&j.LastStatus, &j.LastOutput, &j.FailStreak, &draftOnly,
		&j.LastError, &j.LastErrorKey, &j.PauseReason, &watch, &watchHash, &watchOutput, &continuity, &j.Effort,
		&j.ScriptSHA256, &userID, &originKept, &limitSince, &j.LimitTries, &limitUsedTools, &limitReset); err != nil {
		return Job{}, err
	}
	j.NoAgent, j.Enabled, j.DraftOnly = noAgent != 0, enabled != 0, draftOnly != 0
	j.Watch, j.Continuity = watch != 0, continuity != 0
	j.LimitUsedTools = limitUsedTools != 0
	j.WatchHash, j.WatchOutput = watchHash.String, watchOutput.String
	if err := unmarshalNull(skills, &j.Skills); err != nil {
		return Job{}, fmt.Errorf("skills: %w", err)
	}
	if err := unmarshalNull(toolsets, &j.Toolsets); err != nil {
		return Job{}, fmt.Errorf("toolsets: %w", err)
	}
	if err := unmarshalNull(origin, &j.Origin); err != nil {
		return Job{}, fmt.Errorf("origin: %w", err)
	}
	j.Origin.UserID, j.Origin.Kept = userID, originKept != 0
	if model.Valid && model.String != "" {
		var m ModelPin
		if err := json.Unmarshal([]byte(model.String), &m); err != nil {
			return Job{}, fmt.Errorf("model: %w", err)
		}
		if m != (ModelPin{}) {
			j.Model = &m
		}
	}
	if len(j.Skills) == 0 {
		j.Skills = nil
	}
	if len(j.Toolsets) == 0 {
		j.Toolsets = nil
	}
	if lastRun.Valid {
		j.LastRun = time.UnixMilli(lastRun.Int64).In(s.loc())
	}
	if nextRun.Valid {
		j.NextRun = time.UnixMilli(nextRun.Int64).In(s.loc())
	}
	if limitReset != 0 {
		j.LimitReset = time.UnixMilli(limitReset).In(s.loc())
	}
	if limitSince != 0 {
		j.LimitSince = time.UnixMilli(limitSince).In(s.loc())
	}
	return j, nil
}

func unmarshalNull(v sql.NullString, dst any) error {
	if !v.Valid || v.String == "" {
		return nil
	}
	return json.Unmarshal([]byte(v.String), dst)
}

func jsonList(v []string) (any, error) {
	if len(v) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func msOrNil(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

// msOrZero returns 0 for the zero time, because its column does not accept NULL.
func msOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// floatOrNil returns nil for a nil p, so the column gets NULL.
func floatOrNil(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// strOrNil returns nil for "", so the column gets NULL.
func strOrNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}
