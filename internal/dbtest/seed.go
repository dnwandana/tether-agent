package dbtest

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

// The names of the seed rows that the benchmarks use.
const (
	// SeedBigSessionID is the id of the chat session with 1,000 messages.
	SeedBigSessionID = "seed-chat-big"
	// SeedBigSessionKey is the session key of that session.
	SeedBigSessionKey = "seed:chat:0"
	// SeedJobs is the number of cron jobs in the seed.
	SeedJobs = 10
	// SeedVersion is part of the name of the seeded template. Change it when the seed changes.
	SeedVersion = "v4"
)

// The shape of the seed.
const (
	seedChats      = 87 // the chat sessions, with the big session as the last one
	seedSubagents  = 452
	seedReviews    = 209
	seedCrons      = 12
	seedMessages   = 33000
	seedBigRows    = 1000
	seedSpanMS     = 27 * 86_400_000 // the time of the first row before the end
	seedLastGapMS  = 60_000          // the last row is this long before the end
	seedRunsPerJob = 50
	seedToolMax    = 49878 // the longest tool row, in characters
	seedToolMean   = 3870  // the mean length of a tool row, in characters
	seedGoals      = 8
)

// seedWords is the word list of the generated text. A small list keeps the FTS index small.
var seedWords = [...]string{
	"alpha", "bravo", "cedar", "delta", "ember", "falcon", "garden", "harbor",
	"island", "jungle", "kernel", "lantern", "meadow", "nectar", "orchid", "pepper",
	"quartz", "river", "silver", "timber", "umber", "valley", "willow", "yonder",
	"zephyr", "anchor", "bridge", "candle", "dragon", "engine", "forest", "glacier",
	"hollow", "ivory", "jasmine", "kettle", "ladder", "marble", "needle", "ocean",
	"pillar", "quiver", "ribbon", "saddle", "tunnel", "uplift", "vessel", "wagon",
	"xenon", "yarrow", "zenith", "amber", "basalt", "coral", "dune", "echo",
	"fjord", "granite", "horizon", "indigo", "juniper", "knoll", "lagoon", "mesa",
}

// The two lines fail to compile when seedWords does not hold exactly 64 words.
const (
	_ = uint(len(seedWords) - 64)
	_ = uint(64 - len(seedWords))
)

var seedTools = [...]string{"terminal", "read_file", "web_fetch", "search_files"}

// Seeded adds the synthetic seed to the template. Open builds or reuses the template, and the
// build time is the end of the seed.
func Seeded() Option {
	return func(o *options) {
		o.seedVersion = SeedVersion
		o.seed = buildSeed
	}
}

// seedSession is one session of the seed and the block of messages that it owns.
type seedSession struct {
	id, key, source, chatID, title, parent, kind string
	rows                                         int // the messages of the block
	start                                        int // the global index of the first message
}

// text returns exactly n characters of words. With lines, it starts a new line after about
// 12 words.
func text(r *rand.Rand, n int, lines bool) string {
	if n <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(n + 16)
	inLine, lineLen := 0, 12
	for b.Len() < n {
		b.WriteString(seedWords[r.IntN(len(seedWords))])
		inLine++
		if lines && inLine >= lineLen {
			b.WriteByte('\n')
			inLine, lineLen = 0, 10+r.IntN(5)
		} else {
			b.WriteByte(' ')
		}
	}
	return b.String()[:n]
}

// padJSON returns the output of build with a filler of words. The filler makes the output
// as long as target bytes. The filler has no character that JSON escapes.
func padJSON(r *rand.Rand, target int, build func(filler string) string) string {
	n := target - len(build(""))
	return build(text(r, n, false))
}

func jsonString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // the values are strings and numbers, so Marshal cannot fail
	}
	return string(b)
}

// seedLayout lists the sessions in block order and gives each one its rows and its first
// message index.
func seedLayout(r *rand.Rand) []seedSession {
	chatID := func(i int) string {
		if i == seedChats-1 {
			return SeedBigSessionID
		}
		return fmt.Sprintf("seed-chat-%02d", i)
	}
	type group struct{ subs, reviews []seedSession }
	groups := make([]group, seedChats)
	child := func(kind, id string, n int) seedSession {
		p := n % seedChats
		return seedSession{
			id: id, source: "telegram", chatID: fmt.Sprintf("-100%d", p%8),
			title: "Seed " + kind + ": " + text(r, 24, false), parent: chatID(p), kind: kind,
		}
	}
	for n := range seedSubagents {
		g := &groups[n%seedChats]
		g.subs = append(g.subs, child("subagent", fmt.Sprintf("seed-sub-%03d", n), n))
	}
	for n := range seedReviews {
		g := &groups[n%seedChats]
		g.reviews = append(g.reviews, child("review", fmt.Sprintf("seed-review-%03d", n), n))
	}
	var out []seedSession
	for i := range seedChats {
		key := fmt.Sprintf("seed:chat:%d", i%8)
		if i == seedChats-1 {
			key = SeedBigSessionKey
		}
		out = append(out, seedSession{
			id: chatID(i), key: key, source: "telegram", chatID: fmt.Sprintf("-100%d", i%8),
			title: "Seed chat: " + text(r, 24, false), kind: "chat",
		})
		out = append(out, groups[i].subs...)
		out = append(out, groups[i].reviews...)
		if i%7 == 0 && i/7 < seedCrons {
			k := i / 7
			out = append(out, seedSession{
				id: fmt.Sprintf("seed-cron-%02d", k), key: fmt.Sprintf("cron:seed-job-%d", k%SeedJobs),
				source: "cron", title: "Seed cron: " + text(r, 24, false), kind: "cron",
			})
		}
	}
	// The big session has 1,000 rows. The other sessions share the rest: the same number each,
	// and one more for the first sessions in block order.
	others := len(out) - 1
	base := (seedMessages - seedBigRows) / others
	extra := (seedMessages - seedBigRows) % others
	start := 0
	for i := range out {
		switch {
		case out[i].id == SeedBigSessionID:
			out[i].rows = seedBigRows
		case extra > 0:
			out[i].rows = base + 1
			extra--
		default:
			out[i].rows = base
		}
		out[i].start = start
		start += out[i].rows
	}
	return out
}

// buildSeed writes the synthetic rows in one transaction. The same end gives the same rows, and
// each time is relative to end.
func buildSeed(ctx context.Context, d *db.DB, end time.Time) (err error) {
	r := rand.New(rand.NewPCG(20261203, 1))
	sessions := seedLayout(r)

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("dbtest: seed begin: %w", err)
	}
	defer func() {
		if err != nil {
			tx.Rollback()
		}
	}()

	endMS := end.UnixMilli()
	step := int64(seedSpanMS-seedLastGapMS) / int64(seedMessages-1)
	at := func(j int) int64 { return endMS - seedLastGapMS - int64(seedMessages-1-j)*step }

	if err = seedSessions(ctx, tx, sessions, at); err != nil {
		return fmt.Errorf("dbtest: seed sessions: %w", err)
	}
	bigIDs, err := seedMessageRows(ctx, tx, r, sessions, at)
	if err != nil {
		return fmt.Errorf("dbtest: seed messages: %w", err)
	}
	if err = seedCompactions(ctx, tx, r, sessions, bigIDs, at); err != nil {
		return fmt.Errorf("dbtest: seed compactions: %w", err)
	}
	if err = seedCron(ctx, tx, r, endMS); err != nil {
		return err
	}
	if err = seedGoalRows(ctx, tx, r, endMS); err != nil {
		return fmt.Errorf("dbtest: seed goals: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("dbtest: seed commit: %w", err)
	}
	return nil
}

// seedExec is the part of *sql.Tx that the seed functions use.
type seedExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

// seedSessions inserts the session rows.
func seedSessions(ctx context.Context, tx seedExec, ss []seedSession, at func(int) int64) error {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO sessions
		(id, session_key, source, chat_id, user_id, title, parent_id, kind, started_at, last_active)
		VALUES (?, ?, ?, ?, 'seed-user', ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, s := range ss {
		if _, err := stmt.ExecContext(ctx, s.id, s.key, s.source, s.chatID, s.title, s.parent, s.kind,
			at(s.start), at(s.start+s.rows-1)); err != nil {
			return err
		}
	}
	return nil
}

// seedMessageRows inserts the messages and returns the ids of the big session in order.
func seedMessageRows(ctx context.Context, tx seedExec, r *rand.Rand, ss []seedSession, at func(int) int64) ([]int64, error) {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO messages
		(session_id, role, content, tool_call_id, tool_calls, tool_name, input_tokens, output_tokens,
		 cache_read_tokens, cache_write_tokens, latency_ms, latency_first_ms, cost_usd, model, provider, finish_reason,
		 observed, timestamp, reasoning, is_error, duration_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()

	// The tool rows have one mean length, and one row is the longest.
	toolRows := 0
	for _, s := range ss {
		for p := 0; p < s.rows; p++ {
			if c := p % 7; c != 0 && c%2 == 0 {
				toolRows++
			}
		}
	}
	mean := float64(seedToolMean*toolRows-seedToolMax) / float64(toolRows-1)
	toolHi := int(2*mean) - 200

	var bigIDs []int64
	toolIdx, assistantIdx, nonBigChats := 0, 0, 0
	for _, s := range ss {
		observedBlock := s.kind == "chat" && s.id != SeedBigSessionID && nonBigChats < 40
		if s.kind == "chat" && s.id != SeedBigSessionID {
			nonBigChats++
		}
		var callID, callName string
		for p := 0; p < s.rows; p++ {
			j := s.start + p
			var (
				role, content, tcID, tcName, model, provider, finish string
				calls, reasoning                                     any
				in, out, cacheRead, lat, latFirst                    int
				cost                                                 any
				observed                                             int
				isErr, dur                                           any
			)
			switch c := p % 7; {
			case c == 0:
				role = "user"
				content = text(r, 20+r.IntN(381), true)
				if observedBlock && p == 7 {
					observed = 1
				}
			case c%2 == 1:
				role = "assistant"
				model = "seed-model-a"
				if assistantIdx%2 == 1 {
					model = "seed-model-b"
				}
				assistantIdx++
				provider = "primary"
				content = text(r, r.IntN(401), true)
				in, out, cacheRead = 1+r.IntN(20000), 1+r.IntN(2000), 1+r.IntN(15000)
				lat, latFirst = 1+r.IntN(20000), 1+r.IntN(3000)
				cost = 0.0005 + r.Float64()*0.0195
				reasoning = padJSON(r, 1650+r.IntN(101), func(f string) string {
					return jsonString(struct {
						Issuer string `json:"issuer"`
						Text   string `json:"text"`
					}{"seed", f})
				})
				if p == s.rows-1 {
					finish = "stop" // the block ends on a plain answer
				} else {
					finish = "tool_calls"
					callID = fmt.Sprintf("call-%d", j)
					callName = seedTools[r.IntN(len(seedTools))]
					calls = padJSON(r, 1000+r.IntN(101), func(f string) string {
						return jsonString([]struct{ ID, Name, Args string }{{callID, callName, `{"arg":"` + f + `"}`}})
					})
				}
			default:
				role = "tool"
				tcID, tcName = callID, callName
				n := seedToolMax
				if toolIdx != toolRows/2 {
					n = 200 + r.IntN(toolHi-200+1)
				}
				toolIdx++
				content = text(r, n, true)
				isErr, dur = 0, 1+r.IntN(5000)
			}
			res, err := stmt.ExecContext(ctx, s.id, role, content, tcID, calls, tcName, in, out, cacheRead, 0,
				lat, latFirst, cost, model, provider, finish, observed, at(j), reasoning, isErr, dur)
			if err != nil {
				return nil, err
			}
			if s.id == SeedBigSessionID {
				id, err := res.LastInsertId()
				if err != nil {
					return nil, err
				}
				bigIDs = append(bigIDs, id)
			}
		}
	}
	return bigIDs, nil
}

// seedSummaryHead gives a seeded summary its headings.
const seedSummaryHead = "## Goal\nSeed goal.\n## Active State\nSeed state.\n## Critical Context\n"

// seedCompactions inserts two compactions of the big session. The first covers rows 1 to 300,
// and the second covers rows 301 to 600. Each summary has 3 headings, as a real summary has, so
// the model view uses it.
func seedCompactions(ctx context.Context, tx seedExec, r *rand.Rand, ss []seedSession, ids []int64, at func(int) int64) error {
	var start int
	for _, s := range ss {
		if s.id == SeedBigSessionID {
			start = s.start
		}
	}
	for i := range 2 {
		first, last := i*300, i*300+299
		if _, err := tx.ExecContext(ctx, `INSERT INTO compactions
			(session_id, from_message_id, upto_message_id, summary, created_at) VALUES (?, ?, ?, ?, ?)`,
			SeedBigSessionID, ids[first], ids[last], seedSummaryHead+text(r, 2000, true), at(start+last+1)); err != nil {
			return err
		}
	}
	return nil
}

// seedCron inserts the cron jobs and their runs.
func seedCron(ctx context.Context, tx seedExec, r *rand.Rand, endMS int64) error {
	created := endMS - seedSpanMS
	for n := range SeedJobs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO cron_jobs
			(id, name, schedule, deliver, enabled, created_at, last_run, next_run, last_status,
			 script_sha256, origin_user_id, origin_kept)
			VALUES (?, ?, 'every 1h', 'local', 1, ?, ?, ?, 'ok', '', '', 0)`,
			fmt.Sprintf("seed-job-%d", n), fmt.Sprintf("Seed job %d", n), created,
			endMS-30*60_000, endMS+30*60_000); err != nil {
			return fmt.Errorf("dbtest: seed cron_jobs: %w", err)
		}
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO cron_runs
		(job_id, started_at, finished_at, status, delivery, output, session_id, cost_usd)
		VALUES (?, ?, ?, ?, 'sent', ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("dbtest: seed cron_runs: %w", err)
	}
	defer stmt.Close()
	for n := range SeedJobs {
		for i := range seedRunsPerJob {
			status := "ok"
			if i%10 == 9 {
				status = "error"
			}
			started := created + int64(i)*(seedSpanMS/seedRunsPerJob)
			if _, err := stmt.ExecContext(ctx, fmt.Sprintf("seed-job-%d", n), started, started+45_000, status,
				text(r, 200, false), fmt.Sprintf("seed-cron-%02d", n%seedCrons), 0.0005+r.Float64()*0.0195); err != nil {
				return fmt.Errorf("dbtest: seed cron_runs: %w", err)
			}
		}
	}
	return nil
}

// seedGoalState is the JSON of goals.State. dbtest cannot import goals.
type seedGoalState struct {
	Goal                         string   `json:"goal"`
	Status                       string   `json:"status"`
	TurnsUsed                    int      `json:"turns_used"`
	MaxTurns                     int      `json:"max_turns"`
	CreatedAt                    float64  `json:"created_at"`
	LastTurnAt                   float64  `json:"last_turn_at"`
	LastVerdict                  *string  `json:"last_verdict"`
	LastReason                   *string  `json:"last_reason"`
	PausedReason                 *string  `json:"paused_reason"`
	ConsecutiveParseFailures     int      `json:"consecutive_parse_failures"`
	ConsecutiveTransportFailures int      `json:"consecutive_transport_failures"`
	Subgoals                     []string `json:"subgoals"`
	WaitingOnPID                 *int     `json:"waiting_on_pid"`
	WaitingOnSession             *string  `json:"waiting_on_session"`
}

// seedGoalRows inserts one goal for each of the first eight chat sessions. Three are paused.
func seedGoalRows(ctx context.Context, tx seedExec, r *rand.Rand, endMS int64) error {
	for i := range seedGoals {
		verdict, reason := "continue", "the work is not done"
		st := seedGoalState{
			Goal: "Seed goal: " + text(r, 40, false), Status: "active", TurnsUsed: 1 + r.IntN(10), MaxTurns: 20,
			CreatedAt: float64(endMS-86_400_000) / 1000, LastTurnAt: float64(endMS-3_600_000) / 1000,
			LastVerdict: &verdict, LastReason: &reason, Subgoals: []string{},
		}
		if i >= 5 {
			paused := "the turn budget is used"
			st.Status, st.PausedReason = "paused", &paused
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO goals (session_id, state, revision, updated_at) VALUES (?, ?, 1, ?)`,
			fmt.Sprintf("seed-chat-%02d", i), jsonString(st), endMS); err != nil {
			return err
		}
	}
	return nil
}
