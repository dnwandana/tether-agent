package gateway

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/brief"
	"github.com/dnwandana/tether-agent/internal/cron"
)

const (
	textScriptPause = "Paused: its script changed after you approved it."
	textOwnerPause  = "Paused: the user who made it is no longer an owner."
)

// pauseJobsJob disables the job with the pause reason and the stored text, as the scheduler does.
func pauseJobsJob(t *testing.T, s *cron.Store, id, reason, lastError string) {
	t.Helper()
	jobsSQL(t, s, `UPDATE cron_jobs SET enabled = 0, pause_reason = ?, last_error = ? WHERE id = ?`, reason, lastError, id)
}

func TestJobsListShowsThePauseReason(t *testing.T) {
	s := jobsStore(t)
	registerTestCommand(t, JobsCommand(s, nil))
	a := addJobsJob(t, s, cron.Job{Name: "backup", Enabled: true})
	b := addJobsJob(t, s, cron.Job{Name: "left", Enabled: true})
	l := addJobsJob(t, s, cron.Job{Name: "later", Enabled: true})
	pauseJobsJob(t, s, a.ID, cron.PauseScript, textScriptPause)
	pauseJobsJob(t, s, b.ID, cron.PauseOwner, textOwnerPause)
	// A reason that this binary does not know gives the general line.
	pauseJobsJob(t, s, l.ID, "future", "x went wrong")
	c, sent := interactiveCtx(t)
	run(t, c, "/jobs")
	want := "⏰ **Cron jobs**\n" +
		"⏸ backup · " + a.Schedule + " · no next run · 0/7 ok · " + textScriptPause + "\n" +
		"⏸ left · " + b.Schedule + " · no next run · 0/7 ok · " + textOwnerPause + "\n" +
		"⏸ later · " + l.Schedule + " · no next run · 0/7 ok"
	if r := lastSent(t, sent); r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestJobsDetailShowsThePauseReason(t *testing.T) {
	s := jobsStore(t)
	registerTestCommand(t, JobsCommand(s, nil))
	j := addJobsJob(t, s, cron.Job{Name: "left", Enabled: true})
	pauseJobsJob(t, s, j.ID, cron.PauseOwner, textOwnerPause)
	c, sent := interactiveCtx(t)
	run(t, c, "/jobs "+j.ID)
	if r := lastSent(t, sent); !strings.Contains(r.Text, "\n"+textOwnerPause) || strings.Contains(r.Text, "Last error:") {
		t.Fatalf("got:\n%s", r.Text)
	}
	// A reason that this binary does not know gives the general text: the last error.
	pauseJobsJob(t, s, j.ID, "future", "x went wrong")
	run(t, c, "/jobs "+j.ID)
	if r := lastSent(t, sent); !strings.HasSuffix(r.Text, "\nLast error: x went wrong") || strings.Contains(r.Text, "Paused:") {
		t.Fatalf("got:\n%s", r.Text)
	}
	if cron.PauseText("future") != "" {
		t.Fatal("an unknown reason has no pause text")
	}
	// A group hides the last error, but it shows the pause text.
	pauseJobsJob(t, s, j.ID, cron.PauseScript, textScriptPause)
	c.Key = "telegram:group:-100"
	run(t, c, "/jobs "+j.ID)
	if r := lastSent(t, sent); !strings.Contains(r.Text, "\n"+textScriptPause) {
		t.Fatalf("got:\n%s", r.Text)
	}
}

// A resume by the owner approves the present script: the store computes its hash.
func TestJobsResumeStoresTheScriptHash(t *testing.T) {
	s := jobsStore(t)
	s.ScriptsDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(s.ScriptsDir, "check.sh"), []byte("echo changed\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	registerTestCommand(t, JobsCommand(s, nil))
	j := addJobsJob(t, s, cron.Job{Name: "check", Enabled: true, NoAgent: true, Script: "check.sh"})
	jobsSQL(t, s, `UPDATE cron_jobs SET script_sha256 = 'old' WHERE id = ?`, j.ID)
	pauseJobsJob(t, s, j.ID, cron.PauseScript, textScriptPause)
	c, sent := interactiveCtx(t)
	run(t, c, "/jobs resume "+j.ID)
	got, err := s.Get(context.Background(), j.ID)
	want := fmt.Sprintf("%x", sha256.Sum256([]byte("echo changed\n")))
	if err != nil || !got.Enabled || got.PauseReason != "" || got.ScriptSHA256 != want {
		t.Fatalf("%+v %v", got, err)
	}
	if r := lastSent(t, sent); r.Buttons[0][0] != (Button{Text: "⏸ Pause", Data: "/jobs pause " + j.ID}) {
		t.Fatalf("%+v", r.Buttons)
	}
}

// A resume by the owner keeps the job of a user who is no longer an owner.
func TestJobsResumeKeepsTheJobOfARemovedUser(t *testing.T) {
	s := jobsStore(t)
	registerTestCommand(t, JobsCommand(s, nil))
	j := addJobsJob(t, s, cron.Job{Name: "left", Enabled: true})
	pauseJobsJob(t, s, j.ID, cron.PauseOwner, textOwnerPause)
	c, _ := interactiveCtx(t)
	run(t, c, "/jobs resume left")
	got, err := s.Get(context.Background(), j.ID)
	if err != nil || !got.Enabled || got.PauseReason != "" || !got.Origin.Kept {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestJobAlertButtons(t *testing.T) {
	want := [][]Button{
		{{Text: "▶ Resume", Data: "/jobs resume 3fa1c2d0"}},
		{{Text: "🗑 Delete…", Data: "/jobs delete 3fa1c2d0"}},
	}
	got := JobAlertButtons("3fa1c2d0")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	for _, row := range got {
		for _, b := range row {
			if len(b.Data) > ActionMaxBytes {
				t.Fatal(len(b.Data), b.Data)
			}
		}
	}
}

func TestFormatBriefPauseReasonLine(t *testing.T) {
	for _, text := range []string{textScriptPause, textOwnerPause} {
		st := brief.Status{Lines: []brief.Line{{Kind: brief.KindPausedJob, Name: "rss_check", Detail: text}}}
		want := "1 thing needs you\n⏸ rss\\_check · " + text + "\nJobs: 0 of 0 runs OK in 24 h\nSpend in 24 h: $0.00 (all chats)"
		if got, empty := FormatBrief(st); got != want || empty {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
	}
}
