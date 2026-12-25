package cron

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// The INSERT and the UPDATE come from jobColumnList, so a new column needs one edit.
func TestJobSQLFromColumns(t *testing.T) {
	n := len(jobColumnList)
	if got := strings.Count(jobInsertSQL, "?"); got != n+1 { // the columns and created_at
		t.Fatalf("INSERT has %d placeholders, want %d", got, n+1)
	}
	if !strings.HasSuffix(jobUpdateSQL, "limit_reset=? WHERE id=?") || strings.Contains(jobUpdateSQL, " id=?,") {
		t.Fatal(jobUpdateSQL)
	}
	if got := strings.Count(jobUpdateSQL, "=?"); got != n { // the columns without id, and the WHERE
		t.Fatalf("UPDATE has %d terms, want %d", got, n)
	}
	j := Job{ID: "a"}
	args, err := rowArgs(j)
	if err != nil || len(args) != n {
		t.Fatal(len(args), err)
	}
}

// The limit columns go through the insert, the full-row write, and the scan. Create clears them.
func TestLimitColumnsRoundTrip(t *testing.T) {
	c := fixedNow(2026, 12, 25, 9, 0)
	s := store(t, c)
	id := mustCreate(t, s, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true,
		LimitSince: c.t, LimitTries: 4, LimitUsedTools: true, LastStatus: StatusWaiting})
	j := mustGet(t, s, id)
	if !j.LimitSince.IsZero() || j.LimitTries != 0 || j.LimitUsedTools || j.LastStatus != StatusNone {
		t.Fatalf("a new job has no wait: %+v", j)
	}
	setCols(t, s, id, "limit_since=?, limit_tries=2, limit_used_tools=1, limit_reset=?", c.t.UnixMilli(), c.t.Add(time.Hour).UnixMilli())
	// A write of another field keeps the four columns.
	name := "b"
	j, err := s.Update(ctx, id, JobPatch{Name: &name})
	if err != nil || j.Name != "b" || !j.LimitSince.Equal(c.t) || j.LimitTries != 2 || !j.LimitUsedTools || !j.LimitReset.Equal(c.t.Add(time.Hour)) {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestRunOutcomeRecord(t *testing.T) {
	ran, done := time.Unix(100, 0), time.Unix(160, 0)
	cost := 0.25
	o := RunOutcome{Status: StatusOK, Text: "out", SessionID: "s1", WatchHash: "h", WatchOutput: "w", CostUSD: &cost,
		PauseReason: PauseScript, ScriptHash: "abc", ScriptPath: "/data/scripts/a.py"}
	got := o.record(Job{Script: "a.py", Workdir: "/w"}, ran, done)
	want := RunRecord{Status: StatusOK, LastStatus: StatusOK, Output: "out", SessionID: "s1", RanAt: ran,
		FinishedAt: done, WatchHash: "h", WatchOutput: "w", RunScript: "a.py", RunWorkdir: "/w", CostUSD: &cost,
		PauseReason: PauseScript, ScriptHash: "abc"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}
