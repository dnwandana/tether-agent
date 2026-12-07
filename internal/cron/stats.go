package cron

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

// ErrJobPaused is the error of RunSoon for a disabled job.
var ErrJobPaused = errors.New("cron: the job is paused. Resume it first")

// ModelRunsSince counts the cron sessions of the job that started at or after since.
func (s *Store) ModelRunsSince(ctx context.Context, jobID string, since time.Time) (int, error) {
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE session_key=? AND started_at>=?`,
		"cron:"+jobID, since.UnixMilli()).Scan(&n); err != nil {
		return 0, fmt.Errorf("cron: count model runs of job %s: %w", jobID, err)
	}
	return n, nil
}

// RunSoon sets the next run of the job to now. It returns ErrJobPaused for a disabled job.
func (s *Store) RunSoon(ctx context.Context, id string) (Job, error) {
	j, err := s.Get(ctx, id)
	if err != nil {
		return Job{}, err
	}
	if !j.Enabled {
		return Job{}, ErrJobPaused
	}
	now := s.now()
	return s.Update(ctx, id, JobPatch{NextRun: &now})
}

// ErrorSummary returns the first line of the alert text of the job name with no
// "⚠ Cron job <name>" prefix, so a status line shows only the cause.
func ErrorSummary(name, text string) string {
	line := strings.TrimSpace(strings.SplitN(strings.TrimLeft(text, "\n"), "\n", 2)[0])
	rest, ok := strings.CutPrefix(line, "⚠ Cron job "+name+" ")
	if !ok {
		return line
	}
	if after, ok := strings.CutPrefix(rest, "failed"); ok {
		after = strings.TrimPrefix(after, ": ")
		if strings.HasPrefix(after, " (") && strings.HasSuffix(after, ")") {
			after = after[2 : len(after)-1]
		}
		if after != "" {
			return after
		}
	}
	return rest
}

// JobCost is the cost of the cron sessions of one job. Unpriced is true when one or more calls
// have no stored cost.
type JobCost struct {
	USD      float64
	Unpriced bool
}

// costByJobQuery reads the assistant rows of the cron sessions through the partial index
// messages_assistant_at. It keeps the exact term m.role = 'assistant'.
const costByJobQuery = `SELECT substr(s.session_key, 6), COALESCE(SUM(m.cost_usd), 0),
			COUNT(m.cost_usd) < COUNT(*)
		FROM messages m JOIN sessions s ON s.id = m.session_id
		WHERE s.session_key LIKE 'cron:%' AND m.role = 'assistant' AND m.model != '' AND m.timestamp >= ?
		GROUP BY s.session_key`

// CostByJob returns the cost of the cron sessions of each job since since, by job id. It sums
// messages.cost_usd of the assistant rows of the "cron:<id>" sessions, because cron_runs keeps
// only the last runs of a job. Unpriced is true for a job with one or more calls that have no
// price.
func CostByJob(ctx context.Context, d *db.DB, since time.Time) (map[string]JobCost, error) {
	rows, err := d.QueryContext(ctx, costByJobQuery, since.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("cron: read the cost by job: %w", err)
	}
	defer rows.Close()
	out := map[string]JobCost{}
	for rows.Next() {
		var id string
		var cost float64
		var unpriced int64
		if err := rows.Scan(&id, &cost, &unpriced); err != nil {
			return nil, fmt.Errorf("cron: read the cost by job: %w", err)
		}
		c := out[id]
		c.USD += cost
		c.Unpriced = c.Unpriced || unpriced != 0
		out[id] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cron: read the cost by job: %w", err)
	}
	return out, nil
}
