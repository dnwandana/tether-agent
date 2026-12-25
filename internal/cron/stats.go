package cron

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

// ErrJobPaused is the error of RunSoon for a disabled job.
var ErrJobPaused = errors.New("cron: the job is paused. Resume it first")

// ModelRunsSince counts the cron sessions of the job that started at or after since and that
// have an answer of the model. A try of a waiting job gets no answer, so it does not count.
func (s *Store) ModelRunsSince(ctx context.Context, jobID string, since time.Time) (int, error) {
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions s WHERE s.session_key=? AND s.started_at>=?
		AND EXISTS (SELECT 1 FROM messages m WHERE m.session_id=s.id AND m.role='assistant')`,
		"cron:"+jobID, since.UnixMilli()).Scan(&n); err != nil {
		return 0, fmt.Errorf("cron: count model runs of job %s: %w", jobID, err)
	}
	return n, nil
}

// DropWaits ends the wait of each job that waits for a usage limit. A recurring job moves to
// its next slot, and a one-shot job is due now. It also covers a stopped job that kept its
// wait.
func (s *Store) DropWaits(ctx context.Context) error {
	ids, err := s.waitingIDs(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := s.dropWait(ctx, id, s.now()); err != nil {
			errs = append(errs, fmt.Errorf("cron: end the wait of job %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// waitingIDs returns the ids of the jobs that have a wait. It closes the rows before it
// returns, because the database has one connection.
func (s *Store) waitingIDs(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM cron_jobs WHERE last_status='waiting' OR limit_since>0`)
	if err != nil {
		return nil, fmt.Errorf("cron: read the waiting jobs: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("cron: read the waiting jobs: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cron: read the waiting jobs: %w", err)
	}
	return ids, nil
}

// dropWait ends the wait of the job id in one transaction. A job with no wait does not change.
func (s *Store) dropWait(ctx context.Context, id string, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := s.get(ctx, tx, id)
		if err != nil {
			return err
		}
		if j.LimitSince.IsZero() && j.LastStatus != StatusWaiting {
			return nil
		}
		if err := s.endWait(&j, now); err != nil {
			return err
		}
		if err := s.write(ctx, tx, j); err != nil {
			return err
		}
		slog.Info("cron: the wait for a usage limit ended", "job", j.ID, "name", j.Name, "next", j.NextRun)
		return nil
	})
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
