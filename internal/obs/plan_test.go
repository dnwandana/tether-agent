package obs

import (
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/dbtest"
)

// The usage queries read messages through messages_assistant_at and sessions through an
// index. A query that scans again fails here.
func TestUsageQueryPlans(t *testing.T) {
	d := dbtest.Open(t)
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	type query struct {
		name string
		q    string
		args []any
	}
	var cases []query
	add := func(name, q string, args []any) { cases = append(cases, query{name, q, args}) }
	q, args := usageReportQuery(since, "")
	add("usage report", q, args)
	q, args = usageReportQuery(since, "s1")
	add("usage report of one session", q, args)
	q, args = usageCompactionsQuery(since, "")
	add("compactions", q, args)
	q, args = usageCompactionsQuery(since, "s1")
	add("compactions of one session", q, args)
	q, args = spendSinceQuery(since)
	add("spend since", q, args)
	q, args = dailyCostQuery(since)
	add("daily cost", q, args)
	q, args = lastAnswerQuery()
	add("last answer", q, args)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dbtest.AssertNoScan(t, d, c.q, c.args)
		})
	}
}

// The time-window queries keep the exact term of the partial index.
func TestUsageQueriesKeepTheAssistantTerm(t *testing.T) {
	for name, q := range map[string]string{
		"usage report": first(usageReportQuery(0, "")),
		"spend since":  first(spendSinceQuery(0)),
		"daily cost":   first(dailyCostQuery(0)),
		"last answer":  first(lastAnswerQuery()),
	} {
		if !strings.Contains(q, "role = 'assistant'") {
			t.Errorf("%s: the query must keep the term role = 'assistant':\n%s", name, q)
		}
	}
}

// first returns the query of a builder.
func first(q string, _ []any) string { return q }
