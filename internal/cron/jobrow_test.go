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
	if !strings.HasSuffix(jobUpdateSQL, "effort=? WHERE id=?") || strings.Contains(jobUpdateSQL, " id=?,") {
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

func TestRunOutcomeRecord(t *testing.T) {
	ran, done := time.Unix(100, 0), time.Unix(160, 0)
	cost := 0.25
	o := RunOutcome{Status: StatusOK, Text: "out", SessionID: "s1", WatchHash: "h", WatchOutput: "w", CostUSD: &cost}
	got := o.record(Job{Script: "a.py", Workdir: "/w"}, ran, done)
	want := RunRecord{Status: StatusOK, LastStatus: StatusOK, Output: "out", SessionID: "s1", RanAt: ran,
		FinishedAt: done, WatchHash: "h", WatchOutput: "w", RunScript: "a.py", RunWorkdir: "/w", CostUSD: &cost}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}
