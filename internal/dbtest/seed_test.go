package dbtest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestSeedShape(t *testing.T) {
	d := Open(t, Seeded())
	ints := []struct {
		q    string
		args []any
		want int64
	}{
		{`SELECT count(*) FROM sessions`, nil, 760},
		{`SELECT count(*) FROM sessions WHERE kind = 'chat'`, nil, 87},
		{`SELECT count(DISTINCT session_key) FROM sessions WHERE kind = 'chat'`, nil, 8},
		{`SELECT count(*) FROM sessions WHERE kind = 'subagent' AND parent_id != ''`, nil, 452},
		{`SELECT count(*) FROM sessions WHERE kind = 'review' AND parent_id != ''`, nil, 209},
		{`SELECT count(*) FROM sessions WHERE kind = 'cron'`, nil, 12},
		{`SELECT count(*) FROM sessions c WHERE c.parent_id != '' AND NOT EXISTS
			(SELECT 1 FROM sessions p WHERE p.id = c.parent_id AND p.kind = 'chat')`, nil, 0},
		{`SELECT count(*) FROM sessions WHERE id = ? AND session_key = ?`, []any{SeedBigSessionID, SeedBigSessionKey}, 1},
		{`SELECT count(*) FROM messages`, nil, 33000},
		{`SELECT count(*) FROM messages WHERE session_id = ?`, []any{SeedBigSessionID}, 1000},
		{`SELECT count(*) FROM messages WHERE role = 'user' AND observed = 1`, nil, 40},
		{`SELECT count(*) FROM messages WHERE role = 'assistant' AND (model = '' OR cost_usd IS NULL)`, nil, 0},
		{`SELECT count(*) FROM messages WHERE role = 'tool' AND tool_call_id = ''`, nil, 0},
		{`SELECT count(*) FROM messages WHERE cache_write_tokens = 0`, nil, 33000},
		{`SELECT max(length(content)) FROM messages WHERE role = 'tool'`, nil, 49878},
		{`SELECT count(*) FROM sessions s WHERE EXISTS
			(SELECT 1 FROM messages m WHERE m.session_id = s.id AND m.timestamp < s.started_at)`, nil, 0},
		{`SELECT count(*) FROM compactions`, nil, 2},
		{`SELECT count(*) FROM compactions WHERE session_id = ?`, []any{SeedBigSessionID}, 2},
		{`SELECT count(*) FROM cron_jobs`, nil, SeedJobs},
		{`SELECT count(*) FROM cron_jobs WHERE script_sha256 = '' AND origin_user_id = '' AND origin_kept = 0`, nil, SeedJobs},
		{`SELECT count(*) FROM cron_runs`, nil, 500},
		{`SELECT count(*) FROM (SELECT job_id FROM cron_runs GROUP BY job_id HAVING count(*) = 50)`, nil, SeedJobs},
		{`SELECT count(*) FROM goals`, nil, 8},
		{`SELECT count(*) FROM goals WHERE json_extract(state, '$.status') = 'paused'`, nil, 3},
	}
	for _, c := range ints {
		var got int64
		if err := d.QueryRow(c.q, c.args...).Scan(&got); err != nil || got != c.want {
			t.Errorf("%s: got %d, want %d (%v)", c.q, got, c.want, err)
		}
	}
	ranges := []struct {
		q        string
		min, max float64
	}{
		{`SELECT avg(length(content)) FROM messages WHERE role = 'tool'`, 3790, 3950},
		{`SELECT 1000.0 * sum(role = 'assistant') / count(*) FROM messages`, 420, 440},
		{`SELECT avg(length(tool_calls)) FROM messages WHERE tool_calls IS NOT NULL`, 1000, 1100},
		{`SELECT avg(length(reasoning)) FROM messages WHERE reasoning IS NOT NULL`, 1650, 1750},
		{`SELECT (max(timestamp) - min(timestamp)) / 86400000.0 FROM messages`, 26.9, 27},
	}
	for _, c := range ranges {
		var got float64
		if err := d.QueryRow(c.q).Scan(&got); err != nil || got < c.min || got > c.max {
			t.Errorf("%s: got %.2f, want %.2f to %.2f (%v)", c.q, got, c.min, c.max, err)
		}
	}
}

func TestSeedBigSessionParses(t *testing.T) {
	d := Open(t, Seeded())
	rows, err := d.Query(`SELECT role, tool_call_id, coalesce(tool_calls, ''), coalesce(reasoning, '')
		FROM messages WHERE session_id = ? ORDER BY id`, SeedBigSessionID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lastCall string
	for rows.Next() {
		var role, callID, calls, reasoning string
		if err := rows.Scan(&role, &callID, &calls, &reasoning); err != nil {
			t.Fatal(err)
		}
		switch role {
		case "assistant":
			var tc []struct{ ID, Name, Args string }
			lastCall = ""
			if calls != "" {
				if err := json.Unmarshal([]byte(calls), &tc); err != nil || len(tc) != 1 || tc[0].ID == "" {
					t.Fatalf("tool_calls %q: %v", calls, err)
				}
				lastCall = tc[0].ID
			}
			var r struct {
				Issuer string `json:"issuer"`
				Text   string `json:"text"`
			}
			if err := json.Unmarshal([]byte(reasoning), &r); err != nil || r.Issuer == "" || r.Text == "" {
				t.Fatalf("reasoning %q: %v", reasoning, err)
			}
		case "tool":
			if callID == "" || callID != lastCall {
				t.Fatalf("tool row %q does not answer the call %q before it", callID, lastCall)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestSeedIsDeterministic(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the seed two times")
	}
	ctx := context.Background()
	end := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var sums [2]string
	for i := range sums {
		d := Open(t)
		if err := buildSeed(ctx, d, end); err != nil {
			t.Fatal(err)
		}
		var maxTS, minTS int64
		if err := d.QueryRow(`SELECT max(timestamp), min(timestamp) FROM messages`).Scan(&maxTS, &minTS); err != nil {
			t.Fatal(err)
		}
		if maxTS != end.UnixMilli()-60000 || minTS < end.Add(-27*24*time.Hour).UnixMilli() {
			t.Fatalf("times %d to %d, want the last row one minute before %d and no row older than 27 days",
				minTS, maxTS, end.UnixMilli())
		}
		rows, err := d.Query(`SELECT id, session_id, role, content, coalesce(tool_calls, '') FROM messages ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.New()
		for rows.Next() {
			var id int64
			var sess, role, content, calls string
			if err := rows.Scan(&id, &sess, &role, &content, &calls); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(h, "%d\x00%s\x00%s\x00%s\x00%s\x00", id, sess, role, content, calls)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		sums[i] = hex.EncodeToString(h.Sum(nil))
	}
	if sums[0] != sums[1] {
		t.Fatal("two seeds with the same end time differ")
	}
}
