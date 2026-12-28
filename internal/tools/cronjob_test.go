package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/textutil"
)

// cronNow is the fixed time of the cron tool tests.
var cronNow = time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)

// cronTool returns a cronjob tool over a new state.db with a fixed clock.
// CurrentProvider reads the provider name that tgEnv stores in UserID.
func cronTool(t *testing.T) CronJobTool {
	t.Helper()
	d := dbtest.Open(t)
	return CronJobTool{
		Store: &cron.Store{DB: d, Loc: time.UTC, Now: func() time.Time { return cronNow }, RunHistory: 50,
			ValidToolset: func(s string) bool { return ValidToolset(s, nil) }, IsPrivate: cron.NeverPrivate},
		CurrentProvider: func(env *Env) string {
			return env.UserID
		},
	}
}

// tgEnv returns an Env for the session key, with the current provider prov.
func tgEnv(key, prov string) *Env {
	return &Env{SessionID: "sess1", SessionKey: key, UserID: prov}
}

// onlyJob returns the one job of the tool store.
func onlyJob(t *testing.T, tool CronJobTool) cron.Job {
	t.Helper()
	jobs, err := tool.Store.List(context.Background())
	if err != nil || len(jobs) != 1 {
		t.Fatalf("%d jobs, %v", len(jobs), err)
	}
	return jobs[0]
}

func TestCreateCapturesOriginAndPinsProvider(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("telegram:group:-100:17585", "primary")
	out := runToolEnv(t, tool, `{"action":"create","name":"digest","schedule":"0 1 * * *","prompt":"GitHub trending digest","model":{"model":"glm-4.7"}}`, env)
	j := onlyJob(t, tool)
	if j.Origin.ChatID != "-100" || j.Origin.ThreadID != "17585" || j.Origin.Source != "telegram" ||
		j.Origin.SessionKey != env.SessionKey || j.Model == nil || j.Model.Provider != "primary" ||
		j.Model.Model != "glm-4.7" || !strings.Contains(out, j.ID) || !j.Enabled || j.CreatedBySession != "sess1" {
		t.Fatal(j, out)
	}
}

func TestCreateOriginFromSessionRow(t *testing.T) {
	tool := cronTool(t)
	// A per-user group key without a topic: the last part is the user id.
	s := sessions.New(tool.Store.DB)
	sess, err := s.Create(context.Background(), sessions.Session{Key: "telegram:group:-100:555", Source: "telegram", ChatID: "-100", UserID: "555"})
	if err != nil {
		t.Fatal(err)
	}
	tool.Sessions = s
	env := tgEnv(sess.Key, "primary")
	env.SessionID = sess.ID
	runToolEnv(t, tool, `{"action":"create","schedule":"30m","prompt":"p"}`, env)
	if j := onlyJob(t, tool); j.Origin.ChatID != "-100" || j.Origin.ThreadID != "" {
		t.Fatalf("%+v", j.Origin)
	}
}

func TestOriginFromKey(t *testing.T) {
	for key, want := range map[string]cron.Origin{
		"telegram:dm:42":               {Source: "telegram", ChatID: "42"},
		"telegram:dm:42:7":             {Source: "telegram", ChatID: "42", ThreadID: "7"},
		"telegram:group:-100":          {Source: "telegram", ChatID: "-100"},
		"telegram:group:-100:17585":    {Source: "telegram", ChatID: "-100", ThreadID: "17585"},
		"telegram:group:-100:17585:55": {Source: "telegram", ChatID: "-100", ThreadID: "17585"},
		"cli:user":                     {Source: "cli"},
		"":                             {},
	} {
		want.SessionKey = key
		if got := originFromKey(key); got != want {
			t.Errorf("%q: got %+v, want %+v", key, got, want)
		}
	}
}

func TestListShowsIDsScheduleNextRun(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	if out := runToolEnv(t, tool, `{"action":"list"}`, env); !strings.Contains(out, "no cron jobs") {
		t.Fatal(out)
	}
	runToolEnv(t, tool, `{"action":"create","name":"digest","schedule":"0 1 * * *","prompt":"p"}`, env)
	j := onlyJob(t, tool)
	out := runToolEnv(t, tool, `{"action":"list"}`, env)
	for _, w := range []string{j.ID, "digest", "0 1 * * *", "2026-10-28 01:00 UTC", "enabled"} {
		if !strings.Contains(out, w) {
			t.Fatalf("list has no %q: %s", w, out)
		}
	}
}

func TestJobLineShowsFailStreak(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	runToolEnv(t, tool, `{"action":"create","name":"digest","schedule":"every 1h","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	for _, c := range []struct {
		enabled bool
		streak  int
		want    string
	}{
		{true, 0, "enabled"},
		{true, 1, "enabled (1 failure in a row)"},
		{true, 10, "enabled (10 failures in a row)"},
		{false, 0, "paused"},
		{false, 1, "paused (1 failure in a row)"},
		{false, 10, "paused (10 failures in a row)"},
	} {
		if _, err := tool.Store.DB.ExecContext(context.Background(),
			`UPDATE cron_jobs SET enabled=?, fail_streak=? WHERE id=?`, c.enabled, c.streak, id); err != nil {
			t.Fatal(err)
		}
		j := onlyJob(t, tool)
		if j.FailStreak != c.streak {
			t.Fatalf("FailStreak %d, want %d", j.FailStreak, c.streak)
		}
		if line := tool.jobLine(j); !strings.Contains(line, " · digest · "+c.want+" · agent · ") {
			t.Errorf("enabled %v, streak %d: %s", c.enabled, c.streak, line)
		}
		if out := runToolEnv(t, tool, `{"action":"list"}`, env); !strings.Contains(out, " · digest · "+c.want+" · agent · ") {
			t.Errorf("list, enabled %v, streak %d: %s", c.enabled, c.streak, out)
		}
	}
}

// A job that waits for a usage limit shows that state in place of "enabled".
func TestJobLineWaiting(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	runToolEnv(t, tool, `{"action":"create","name":"digest","schedule":"every 1h","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	for _, c := range []struct {
		streak int
		want   string
	}{
		{0, "waiting for a usage limit"},
		{2, "waiting for a usage limit (2 failures in a row)"},
	} {
		if _, err := tool.Store.DB.ExecContext(context.Background(),
			`UPDATE cron_jobs SET last_status='waiting', fail_streak=? WHERE id=?`, c.streak, id); err != nil {
			t.Fatal(err)
		}
		if line := tool.jobLine(onlyJob(t, tool)); !strings.Contains(line, " · digest · "+c.want+" · agent · ") {
			t.Errorf("streak %d: %s", c.streak, line)
		}
	}
}

func TestPauseResumeRemove(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	runToolEnv(t, tool, `{"action":"create","schedule":"every 2h","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"pause","job_id":%q}`, id), env)
	if onlyJob(t, tool).Enabled {
		t.Fatal("pause must disable the job")
	}
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"resume","job_id":%q}`, id), env)
	if !onlyJob(t, tool).Enabled {
		t.Fatal("resume must enable the job")
	}
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"remove","job_id":%q}`, id), env)
	if jobs, _ := tool.Store.List(context.Background()); len(jobs) != 0 {
		t.Fatal("remove must delete the job")
	}
	if out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"remove","job_id":%q}`, id), env); !strings.Contains(out, "list") {
		t.Fatal(out)
	}
}

func TestUpdateClearsSkillsAndPins(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "cheap")
	runToolEnv(t, tool, `{"action":"create","schedule":"30m","prompt":"p","skills":["a","b"],"toolsets":["web"]}`, env)
	id := onlyJob(t, tool).ID
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"skills":[],"model":{"model":"m2"},"repeat":3,"name":"new"}`, id), env)
	j := onlyJob(t, tool)
	if len(j.Skills) != 0 || len(j.Toolsets) != 1 || j.Model == nil || j.Model.Provider != "cheap" || j.RepeatLeft != 3 || j.Name != "new" {
		t.Fatalf("%+v", j)
	}
	if out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q}`, id), env); !strings.Contains(out, "no fields") {
		t.Fatal(out)
	}
}

func TestRunWithoutGatewayMarksDue(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	runToolEnv(t, tool, `{"action":"create","schedule":"0 1 * * *","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	out := runToolEnv(t, tool, fmt.Sprintf(`{"action":"run","job_id":%q}`, id), env)
	if !onlyJob(t, tool).NextRun.Equal(cronNow) || !strings.Contains(out, "the gateway runs it on the next tick") {
		t.Fatal(onlyJob(t, tool).NextRun, out)
	}
}

func TestRunWithoutGatewayTellsMissedRule(t *testing.T) {
	env := tgEnv("cli:user", "primary")
	runText := func(tool CronJobTool, schedule string) string {
		t.Helper()
		runToolEnv(t, tool, fmt.Sprintf(`{"action":"create","schedule":%q,"prompt":"p"}`, schedule), env)
		return runToolEnv(t, tool, fmt.Sprintf(`{"action":"run","job_id":%q}`, onlyJob(t, tool).ID), env)
	}
	// With "skip", a recurring run that starts late by more than the grace window is skipped.
	for _, missed := range []string{"", "skip"} {
		tool := cronTool(t)
		tool.MissedRuns = missed
		out := runText(tool, "0 1 * * *")
		if !strings.Contains(out, "grace window") || !strings.Contains(out, "next scheduled time") ||
			strings.Contains(out, "the job runs when it starts") {
			t.Fatalf("%q: %s", missed, out)
		}
	}
	tool := cronTool(t)
	tool.MissedRuns = "catchup"
	if out := runText(tool, "0 1 * * *"); !strings.Contains(out, "the job runs when it starts") || strings.Contains(out, "grace") {
		t.Fatal(out)
	}
	// A one-shot job always runs late, because it has no next run.
	tool = cronTool(t)
	at := cronNow.Add(time.Hour).Format("2006-01-02T15:04")
	if out := runText(tool, at); !strings.Contains(out, "the job runs when it starts") || strings.Contains(out, "grace") {
		t.Fatal(out)
	}
}

func TestRunWithGatewayCallsRunNow(t *testing.T) {
	tool := cronTool(t)
	var got string
	tool.RunNow = func(_ context.Context, id string) error { got = id; return nil }
	env := tgEnv("cli:user", "primary")
	runToolEnv(t, tool, `{"action":"create","schedule":"0 1 * * *","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	out := runToolEnv(t, tool, fmt.Sprintf(`{"action":"run","job_id":%q}`, id), env)
	want := fmt.Sprintf("started job %s (%s); the result goes to its delivery target, unless the run answers [SILENT]",
		id, onlyJob(t, tool).Name)
	if got != id || out != want {
		t.Fatalf("RunNow got %q; reply %q, want %q", got, out, want)
	}
	tool.RunNow = func(context.Context, string) error { return errors.New("busy") }
	if out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"run","job_id":%q}`, id), env); !strings.Contains(out, "busy") {
		t.Fatal(out)
	}
}

func TestValidationErrorsReachModel(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	for args, want := range map[string]string{
		`{"action":"create","prompt":"p"}`:                                   "schedule is required",
		`{"action":"create","schedule":"30m"}`:                               "prompt",
		`{"action":"create","schedule":"30m","prompt":"p","workdir":"rel"}`:  "absolute",
		`{"action":"create","schedule":"30m","prompt":"p","toolsets":["x"]}`: "unknown toolset",
		`{"action":"pause"}`:                     "job_id is required",
		`{"action":"pause","job_id":"deadbeef"}`: "list",
		`{"action":"nope"}`:                      "unknown action",
	} {
		if out := runToolEnvErr(t, tool, args, env); !strings.Contains(out, want) {
			t.Errorf("%s: %s", args, out)
		}
	}
}

func TestScriptPathChecked(t *testing.T) {
	tool := cronScriptTool(t, "check.sh", "echo hi\n")
	env, _ := cronScriptEnv(true)
	runToolEnvErr(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"missing.sh"}`, env)
	runToolEnv(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"check.sh"}`, env)
	if j := onlyJob(t, tool); !j.NoAgent || j.Script != "check.sh" {
		t.Fatalf("%+v", j)
	}
}

func TestDescriptionHasSilentNote(t *testing.T) {
	d := CronJobTool{}.Schema().Description
	const note = "NOTE: The agent's final response is auto-delivered to the target. When a run finds nothing new, " +
		"the agent answers [SILENT], and nothing is sent. A failed run sends an alert, except with " +
		"deliver='local'. When the next runs fail with the same error, they send no new alert. Put the primary " +
		"user-facing content in the final response. Cron jobs run autonomously " +
		"with no user present — they cannot ask questions or request clarification."
	if !strings.Contains(d, note) || !strings.Contains(d, "[SILENT]") {
		t.Fatal("the description has no [SILENT] NOTE:", d)
	}
	if strings.Contains(d, "context_from") || strings.Contains(d, "on every run") {
		t.Fatal(d)
	}
	for _, w := range []string{"Never guess job IDs", "self-contained", "empty stdout sends nothing", "same error send no new alert"} {
		if !strings.Contains(CronJobTool{}.Schema().Description+string(CronJobTool{}.Schema().Parameters), w) {
			t.Errorf("the description has no %q", w)
		}
	}
	if (CronJobTool{}).Toolset() != SetCron || (CronJobTool{}).Name() != "cronjob" {
		t.Fatal("bad tool metadata")
	}
}

func TestCronjobWrappedCreateGetsNote(t *testing.T) {
	reg := NewRegistry()
	reg.Register(cronTool(t))
	args := json.RawMessage(`{"action":"create","args":{"schedule":"0 1 * * *","prompt":"p"}}`)
	res := reg.Dispatch(ctx, "cronjob", args, newEnv(t), map[string]bool{"cronjob": true})
	if !res.IsError || !strings.HasPrefix(res.Text, "cron: schedule is required") {
		t.Fatalf("result = %+v", res)
	}
	for _, s := range []string{"Tether ignored these unknown arguments: args.", "The known arguments are: action, job_id, prompt, schedule,"} {
		if !strings.Contains(res.Text, s) {
			t.Fatalf("result %q does not contain %q", res.Text, s)
		}
	}
}

func TestRunTextShowsConfiguredTimes(t *testing.T) {
	env := tgEnv("cli:user", "primary")
	runText := func(tool CronJobTool) string {
		t.Helper()
		runToolEnv(t, tool, `{"action":"create","schedule":"0 1 * * *","prompt":"p"}`, env)
		return runToolEnv(t, tool, fmt.Sprintf(`{"action":"run","job_id":%q}`, onlyJob(t, tool).ID), env)
	}
	out := runText(cronTool(t))
	if !strings.Contains(out, "on the next tick (within 30 s). ") ||
		!strings.Contains(out, "(half the period of the schedule, from 2 min to 2 h)") {
		t.Fatal("zero fields keep the text of today:", out)
	}
	tool := cronTool(t)
	tool.Tick, tool.GraceMin, tool.GraceMax = 45*time.Second, 5*time.Minute, 3*time.Hour
	out = runText(tool)
	if !strings.Contains(out, "(within 45 s)") || !strings.Contains(out, "from 5 min to 3 h)") {
		t.Fatal(out)
	}
	tool = cronTool(t)
	tool.Tick, tool.GraceMin, tool.GraceMax = 90*time.Second, 150*time.Second, 90*time.Minute
	out = runText(tool)
	if !strings.Contains(out, "(within 90 s)") || !strings.Contains(out, "from 150 s to 90 min)") {
		t.Fatal(out)
	}
}

// newRunsJob creates an agent job with the name as the local owner and returns its id.
func newRunsJob(t *testing.T, tool CronJobTool, name string) string {
	t.Helper()
	out := runToolEnv(t, tool, fmt.Sprintf(`{"action":"create","name":%q,"schedule":"every 1h","prompt":"p"}`, name),
		tgEnv("cli:user", "primary"))
	return strings.Fields(strings.SplitN(out, "\n", 2)[0])[2]
}

// seedRun records one run of the job through Store.MarkRun. An empty LastStatus copies Status.
func seedRun(t *testing.T, tool CronJobTool, id string, rec cron.RunRecord) {
	t.Helper()
	if rec.LastStatus == "" {
		rec.LastStatus = rec.Status
	}
	if err := tool.Store.MarkRun(context.Background(), id, rec); err != nil {
		t.Fatal(err)
	}
}

// seedRuns records n good runs with the outputs "out 1" to "out n". The run ids are 1 to n
// when the job is the first job with runs.
func seedRuns(t *testing.T, tool CronJobTool, id string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		at := cronNow.Add(time.Duration(i-n) * time.Minute)
		seedRun(t, tool, id, cron.RunRecord{Status: "ok", Delivery: cron.DeliverySent,
			Output: fmt.Sprintf("out %d", i), RanAt: at, FinishedAt: at.Add(time.Second)})
	}
}

// runsText calls the runs action as the local owner. extra is more JSON fields, each with a comma first.
func runsText(t *testing.T, tool CronJobTool, id, extra string) string {
	t.Helper()
	out := runToolEnv(t, tool, fmt.Sprintf(`{"action":"runs","job_id":%q%s}`, id, extra), tgEnv("cli:user", "primary"))
	return strings.TrimRight(out, "\n")
}

func TestCronRunsList(t *testing.T) {
	tool := cronTool(t)
	id := newRunsJob(t, tool, "disk")
	at := func(h, m int) time.Time { return time.Date(2026, 10, 27, h, m, 0, 0, time.UTC) }
	seedRun(t, tool, id, cron.RunRecord{Status: "error", LastStatus: "delivery_failed", Delivery: cron.DeliveryFailed,
		DeliveryErr: "chat not found", Output: "⚠ Cron job disk failed", RanAt: at(7, 0), FinishedAt: at(7, 2)})
	seedRun(t, tool, id, cron.RunRecord{Status: "ok", Delivery: cron.DeliverySilent, Output: "[SILENT]",
		SessionID: "19a8bd8a3c09f1e2d80", RanAt: at(8, 0), FinishedAt: at(8, 0).Add(21 * time.Second)})
	seedRun(t, tool, id, cron.RunRecord{Status: "ok", Delivery: cron.DeliverySent, Output: "line one\nline two",
		SessionID: "19a8c4f0e10a2b7c41d", RanAt: at(9, 0), FinishedAt: at(9, 0).Add(38*time.Second + 400*time.Millisecond)})
	// A script job has no session and can have no output. 1.5 s rounds to 2 s.
	seedRun(t, tool, id, cron.RunRecord{Status: "ok", Delivery: cron.DeliveryNone,
		RanAt: at(9, 30), FinishedAt: at(9, 30).Add(1500 * time.Millisecond)})
	want := "4 runs of job " + id + " (disk), newest first:\n" +
		"- run 4 · 2026-10-27 09:30 UTC · ok · none · 2s\n" +
		"  (no output)\n" +
		"- run 3 · 2026-10-27 09:00 UTC · ok · sent · 38s · session 19a8c4f0e10a2b7c41d\n" +
		"  line one\n" +
		"  line two\n" +
		"- run 2 · 2026-10-27 08:00 UTC · ok · silent · 21s · session 19a8bd8a3c09f1e2d80\n" +
		"  [SILENT]\n" +
		"- run 1 · 2026-10-27 07:00 UTC · error · failed · 2m0s · delivery error: chat not found\n" +
		"  ⚠ Cron job disk failed"
	if got := runsText(t, tool, id, ""); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestCronRunsLimitAndOffset(t *testing.T) {
	tool := cronTool(t)
	tool.Store.RunHistory = 60
	id := newRunsJob(t, tool, "disk")
	seedRuns(t, tool, id, 51)
	// The header names the offset, not a run id, so the model does not take it for a run_id.
	head := func(n, from int) string {
		if from == 1 {
			return fmt.Sprintf("%d runs of job %s (disk), newest first:\n", n, id)
		}
		return fmt.Sprintf("%d runs of job %s (disk), newest first, after the newest %d:\n", n, id, from-1)
	}
	for _, c := range []struct {
		extra, head, first, last, more string
	}{
		{"", head(10, 1), "- run 51 · ", "- run 42 · ", "More runs exist: use offset 10."},
		{`,"limit":0`, head(10, 1), "- run 51 · ", "- run 42 · ", "More runs exist: use offset 10."},
		{`,"limit":-3`, head(10, 1), "- run 51 · ", "- run 42 · ", "More runs exist: use offset 10."},
		{`,"limit":100`, head(50, 1), "- run 51 · ", "- run 2 · ", "More runs exist: use offset 50."},
		{`,"limit":2`, head(2, 1), "- run 51 · ", "- run 50 · ", "More runs exist: use offset 2."},
		{`,"offset":-5`, head(10, 1), "- run 51 · ", "- run 42 · ", "More runs exist: use offset 10."},
		{`,"offset":10,"limit":1`, head(1, 11), "- run 41 · ", "- run 41 · ", "More runs exist: use offset 11."},
		{`,"offset":49`, head(2, 50), "- run 2 · ", "- run 1 · ", ""},
	} {
		got := runsText(t, tool, id, c.extra)
		if !strings.HasPrefix(got, c.head+c.first) || !strings.Contains(got, c.last) {
			t.Errorf("%s: %s", c.extra, got)
		}
		if c.more != "" && !strings.HasSuffix(got, "\n"+c.more) {
			t.Errorf("%s: no %q at the end: %s", c.extra, c.more, got)
		}
		if c.more == "" && strings.Contains(got, "More runs exist") {
			t.Errorf("%s: %s", c.extra, got)
		}
	}
	if got := runsText(t, tool, id, `,"offset":51`); got != "no runs recorded for job "+id+" (disk)" {
		t.Fatal(got)
	}
}

func TestCronRunsOutputCut(t *testing.T) {
	tool := cronTool(t)
	id := newRunsJob(t, tool, "disk")
	long, huge := strings.Repeat("a", 400), strings.Repeat("b", 5000)
	seedRun(t, tool, id, cron.RunRecord{Status: "ok", Delivery: cron.DeliverySent, Output: long, RanAt: cronNow, FinishedAt: cronNow})
	seedRun(t, tool, id, cron.RunRecord{Status: "ok", Delivery: cron.DeliverySent, Output: huge, RanAt: cronNow, FinishedAt: cronNow})
	list := runsText(t, tool, id, "")
	if !strings.Contains(list, "\n  "+strings.Repeat("a", 300)+"…") || strings.Contains(list, strings.Repeat("a", 301)) {
		t.Fatal("the list cuts each output to 300 runes:", list)
	}
	// With run_id, the result has the full stored output.
	one := runsText(t, tool, id, `,"run_id":1`)
	if !strings.HasPrefix(one, "- run 1 · ") || !strings.Contains(one, "\n  "+long) || strings.Contains(one, "runs of job") {
		t.Fatal(one)
	}
	if two := runsText(t, tool, id, `,"run_id":2`); !strings.Contains(two, "\n  "+textutil.TruncateMark(huge, cron.RunOutputMaxRunes)) {
		t.Fatal("run_id shows the stored output, cut to 4000 runes:", len(two))
	}
}

func TestCronRunIDErrors(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	id := newRunsJob(t, tool, "disk")
	other := newRunsJob(t, tool, "other")
	seedRuns(t, tool, id, 1)    // run 1
	seedRuns(t, tool, other, 1) // run 2
	for _, runID := range []string{"0", "2", "999"} {
		out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"runs","job_id":%q,"run_id":%s}`, id, runID), env)
		if !strings.Contains(out, cron.ErrRunNotFound.Error()) {
			t.Errorf("run_id %s: %s", runID, out)
		}
	}
	if out := runToolEnvErr(t, tool, `{"action":"runs"}`, env); !strings.Contains(out, "job_id is required for runs") {
		t.Fatal(out)
	}
}

func TestCronRunsNone(t *testing.T) {
	tool := cronTool(t)
	id := newRunsJob(t, tool, "disk")
	if got := runsText(t, tool, id, ""); got != "no runs recorded for job "+id+" (disk)" {
		t.Fatal(got)
	}
	tool.Store.RunHistory = 0
	want := "no runs recorded for job " + id + " (disk); cron.run_history is 0, so no runs are kept"
	if got := runsText(t, tool, id, ""); got != want {
		t.Fatal(got)
	}
}

func TestCronRunsOtherChat(t *testing.T) {
	f := newScopeFixture(t)
	f.jobs.RunHistory = 50
	tool := CronJobTool{Store: f.jobs, Sessions: f.store}
	created := runToolEnv(t, tool, `{"action":"create","name":"alice job","prompt":"p","schedule":"every 1h"}`, f.aliceEnv)
	id := strings.Fields(strings.SplitN(created, "\n", 2)[0])[2]
	now := time.Now()
	if err := f.jobs.MarkRun(context.Background(), id, cron.RunRecord{Status: "ok", LastStatus: "ok",
		Delivery: cron.DeliverySent, Output: "alice secret", RanAt: now, FinishedAt: now}); err != nil {
		t.Fatal(err)
	}
	// A job of another chat gives the same error as a job that does not exist.
	for _, args := range []string{`{"action":"runs","job_id":"` + id + `"}`, `{"action":"runs","job_id":"` + id + `","run_id":1}`} {
		out := runToolEnvErr(t, tool, args, f.bobEnv)
		if !strings.Contains(out, "cron: job not found") || strings.Contains(out, "alice secret") {
			t.Fatal(args, out)
		}
	}
	for _, env := range []*Env{f.aliceEnv, f.localEnv} {
		if out := runToolEnv(t, tool, `{"action":"runs","job_id":"`+id+`"}`, env); !strings.Contains(out, "alice secret") {
			t.Fatal(env.SessionKey, out)
		}
	}
}

func TestCronjobSchemaHasRuns(t *testing.T) {
	s := CronJobTool{}.Schema()
	if !json.Valid(s.Parameters) {
		t.Fatal("the parameters are not valid JSON")
	}
	p := string(s.Parameters)
	for _, w := range []string{`"remove", "run", "runs"]`, "One of: create, list, update, pause, resume, remove, run, runs.",
		"Required for update/pause/resume/remove/run/runs.", `"limit": {"type": "integer"`,
		`"offset": {"type": "integer"`, `"run_id": {"type": "integer"`} {
		if !strings.Contains(p, w) {
			t.Errorf("the parameters have no %q", w)
		}
	}
	// The new arguments come after workdir, so the known arguments still start with action, job_id, prompt, schedule.
	if w, l, o, r := strings.Index(p, `"workdir"`), strings.Index(p, `"limit"`), strings.Index(p, `"offset"`), strings.Index(p, `"run_id"`); w >= l || l >= o || o >= r {
		t.Fatal("limit, offset, and run_id must follow workdir:", p)
	}
	const lines = "Use action='update', 'pause', 'resume', 'remove', or 'run' to manage an existing job.\n" +
		"Use action='runs' with job_id to see the last runs of a job: the status, the delivery, the duration, and the output.\n"
	if !strings.Contains(s.Description, lines) {
		t.Fatal(s.Description)
	}
	tool := cronTool(t)
	if out := runToolEnvErr(t, tool, `{"action":"nope"}`, tgEnv("cli:user", "primary")); !strings.Contains(out,
		"use create, list, update, pause, resume, remove, run, or runs") {
		t.Fatal(out)
	}
}

func TestCronDraftOnlyCreateAndList(t *testing.T) {
	tool := cronTool(t)
	tool.Store.IsPrivate = func(context.Context, cron.Target) bool { return true }
	var calls []string
	tool.PrivateTarget = func(_ context.Context, _ *Env, deliver string) bool {
		calls = append(calls, deliver)
		return deliver != "telegram:-100"
	}
	env := tgEnv("telegram:dm:5", "primary")
	out := runToolEnv(t, tool, `{"action":"create","schedule":"every 2h","prompt":"Draft replies to new mail","draft_only":true}`, env)
	j := onlyJob(t, tool)
	if !j.DraftOnly || !strings.Contains(out, "agent, draft-only") || len(calls) != 1 || calls[0] != "" {
		t.Fatal(out, j, calls)
	}
	list := runToolEnv(t, tool, `{"action":"list"}`, env)
	if !strings.Contains(list, "agent, draft-only") {
		t.Fatal(list)
	}
}

func TestCronDraftOnlyRefusesGroup(t *testing.T) {
	tool := cronTool(t)
	tool.Store.IsPrivate = func(context.Context, cron.Target) bool { return true }
	tool.PrivateTarget = func(_ context.Context, _ *Env, deliver string) bool { return deliver != "telegram:-100" }
	env := tgEnv("telegram:group:-100", "primary")
	out := runToolEnvErr(t, tool, `{"action":"create","schedule":"every 2h","prompt":"p","draft_only":true,"deliver":"telegram:-100"}`, env)
	if out != "A draft-only job delivers only to a private chat or local." {
		t.Fatalf("%q", out)
	}
	// An update that turns on draft_only checks the stored target.
	runToolEnv(t, tool, `{"action":"create","schedule":"every 2h","prompt":"p","deliver":"telegram:-100"}`, env)
	j := onlyJob(t, tool)
	out = runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"draft_only":true}`, j.ID), env)
	if out != "A draft-only job delivers only to a private chat or local." {
		t.Fatalf("%q", out)
	}
	// draft_only alone is a field to change.
	out = runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"draft_only":false}`, j.ID), env)
	if !strings.HasPrefix(out, "updated job ") {
		t.Fatal(out)
	}
}

func TestCronDraftOnlyStoreCheckWithoutToolCheck(t *testing.T) {
	tool := cronTool(t)
	// No PrivateTarget and no IsPrivate: only local passes.
	env := tgEnv("telegram:group:-100", "primary")
	out := runToolEnvErr(t, tool, `{"action":"create","schedule":"every 2h","prompt":"p","draft_only":true}`, env)
	if !strings.Contains(out, "A draft-only job delivers only to a private chat or local.") {
		t.Fatalf("%q", out)
	}
	runToolEnv(t, tool, `{"action":"create","schedule":"every 2h","prompt":"p","draft_only":true,"deliver":"local"}`, env)
}

func TestCronUpdateNoFieldsNamesDraftOnly(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("telegram:dm:5", "primary")
	runToolEnv(t, tool, `{"action":"create","schedule":"every 2h","prompt":"p"}`, env)
	j := onlyJob(t, tool)
	out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q}`, j.ID), env)
	if !strings.Contains(out, "script, no_agent, draft_only, toolsets, workdir, watch, continuity, or effort") {
		t.Fatal(out)
	}
}

func TestCronSchemaHasDraftOnly(t *testing.T) {
	var s struct {
		Properties map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(CronJobTool{}.Schema().Parameters, &s); err != nil {
		t.Fatal(err)
	}
	p, ok := s.Properties["draft_only"]
	if !ok || p.Type != "boolean" || !strings.Contains(p.Description, "it cannot send") {
		t.Fatalf("%+v", s.Properties["draft_only"])
	}
}

func TestCronRunsHeldTexts(t *testing.T) {
	tool := cronTool(t)
	id := newRunsJob(t, tool, "prices")
	at := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	for i, d := range []string{cron.DeliveryHeld, cron.DeliveryDropped, cron.DeliveryExpired} {
		start := at.Add(time.Duration(i) * time.Hour)
		if d == cron.DeliveryHeld {
			// A held run keeps "held" only while its hold row waits for a tap.
			hs := &cron.HeldStore{DB: tool.Store.DB}
			if err := hs.Insert(context.Background(), cron.HeldSend{ID: "h1", Kind: "hold", JobID: id,
				Target: "telegram:-100", CreatedAt: start}); err != nil {
				t.Fatal(err)
			}
		}
		seedRun(t, tool, id, cron.RunRecord{Status: "ok", Delivery: d, Output: "report", RanAt: start, FinishedAt: start.Add(time.Second)})
	}
	out := runsText(t, tool, id, "")
	for _, want := range []string{
		"- run 3 · 2026-10-27 11:00 UTC · ok · expired · 1s · held, then expired after 24 h with no tap\n",
		"- run 2 · 2026-10-27 10:00 UTC · ok · dropped · 1s · held, then dropped by the owner\n",
		"- run 1 · 2026-10-27 09:00 UTC · ok · held · 1s · held: waits for the owner to tap Send or Drop\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %q in:\n%s", want, out)
		}
	}
}

func TestRunWithoutGatewayRefusesPausedJob(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	runToolEnv(t, tool, `{"action":"create","schedule":"0 1 * * *","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	if err := tool.Store.SetEnabled(context.Background(), id, false); err != nil {
		t.Fatal(err)
	}
	out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"run","job_id":%q}`, id), env)
	if !strings.Contains(out, "job "+id+" is paused; resume it first") {
		t.Fatal(out)
	}
}

// create and list carry watch, continuity, and effort. The job line shows watch and effort.
func TestCronWatchFieldsCreateAndList(t *testing.T) {
	tool := cronScriptTool(t, "release.sh", "echo v1\n")
	env, _ := cronScriptEnv(true)
	out := runToolEnv(t, tool, `{"action":"create","name":"release","schedule":"every 1h","prompt":"Tell me what is new.",`+
		`"script":"release.sh","watch":true,"continuity":true,"effort":"high","repeat":1}`, env)
	j := onlyJob(t, tool)
	if !j.Watch || !j.Continuity || j.Effort != "high" || j.RepeatLeft != 1 {
		t.Fatalf("%+v", j)
	}
	list := runToolEnv(t, tool, `{"action":"list"}`, env)
	for _, text := range []string{out, list} {
		for _, want := range []string{" · watch", " · effort high"} {
			if !strings.Contains(text, want) {
				t.Fatalf("no %q in %q", want, text)
			}
		}
	}
}

// update changes each field. An empty effort uses the config again.
func TestCronUpdateWatchFields(t *testing.T) {
	tool := cronScriptTool(t, "a.sh", "echo a\n")
	env, _ := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","schedule":"every 1h","prompt":"p","script":"a.sh","watch":true,"continuity":true}`, env)
	id := onlyJob(t, tool).ID
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"effort":"low","continuity":false}`, id), env)
	if j := onlyJob(t, tool); j.Effort != "low" || j.Continuity || !j.Watch {
		t.Fatalf("%+v", j)
	}
	out := runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"effort":"","watch":false}`, id), env)
	if j := onlyJob(t, tool); j.Effort != "" || j.Watch || strings.Contains(out, " · effort") || strings.Contains(out, " · watch") {
		t.Fatalf("%+v %q", j, out)
	}
}

// The store errors for watch and effort reach the model.
func TestCronWatchValidationReachesModel(t *testing.T) {
	tool := cronScriptTool(t, "a.sh", "echo a\n")
	env, _ := cronScriptEnv(true)
	for args, want := range map[string]string{
		`{"action":"create","schedule":"every 1h","prompt":"p","watch":true}`:                            "cron: watch needs a script",
		`{"action":"create","schedule":"every 1h","script":"a.sh","no_agent":true,"watch":true}`:         "cron: watch cannot be used with no_agent",
		`{"action":"create","schedule":"2026-11-01T09:00:00","prompt":"p","script":"a.sh","watch":true}`: "cron: watch needs a recurring schedule",
		`{"action":"create","schedule":"every 1h","prompt":"p","effort":"huge"}`:                         `cron: effort "huge" is not valid. Use one of: none, minimal, low, medium, high, xhigh, max`,
	} {
		if out := runToolEnvErr(t, tool, args, env); !strings.Contains(out, want) {
			t.Errorf("%s: %s", args, out)
		}
	}
}

// With cron.run_history 0, the reply of create and update says that continuity gets nothing.
func TestCronContinuityNeedsHistory(t *testing.T) {
	const note = "Note: continuity needs the run history, but cron.run_history is 0. The job gets no previous output."
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	if out := runToolEnv(t, tool, `{"action":"create","schedule":"every 1h","prompt":"p","continuity":true}`, env); strings.Contains(out, note) {
		t.Fatalf("a run history of 50 gives no note: %q", out)
	}
	tool.Store.RunHistory = 0
	id := onlyJob(t, tool).ID
	if out := runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"name":"n"}`, id), env); !strings.Contains(out, note) {
		t.Fatalf("update: %q", out)
	}
	if out := runToolEnv(t, tool, `{"action":"create","schedule":"every 1h","prompt":"p","continuity":true}`, env); !strings.Contains(out, note) {
		t.Fatalf("create: %q", out)
	}
	if out := runToolEnv(t, tool, `{"action":"create","schedule":"every 1h","prompt":"p"}`, env); strings.Contains(out, note) {
		t.Fatalf("no continuity gives no note: %q", out)
	}
}

// The runs action explains the delivery "repeat" and shows the cost of a priced run.
func TestCronRunsRepeatAndCost(t *testing.T) {
	tool := cronTool(t)
	id := newRunsJob(t, tool, "feed")
	at := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	cost := 0.1234
	seedRun(t, tool, id, cron.RunRecord{Status: "ok", Delivery: cron.DeliverySent, Output: "report",
		CostUSD: &cost, RanAt: at, FinishedAt: at.Add(time.Second)})
	seedRun(t, tool, id, cron.RunRecord{Status: "error", Delivery: cron.DeliveryRepeat, Output: "⚠ Cron job feed failed",
		RanAt: at.Add(time.Hour), FinishedAt: at.Add(time.Hour + time.Second)})
	out := runsText(t, tool, id, "")
	for _, want := range []string{
		"- run 2 · 2026-10-27 10:00 UTC · error · repeat · 1s · repeat: the same error as the last alert, so no new alert was sent\n",
		"- run 1 · 2026-10-27 09:00 UTC · ok · sent · 1s · cost $0.12\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "cost $") != 1 {
		t.Fatalf("a run with no price shows no cost:\n%s", out)
	}
}

// The schema has the three fields, and the description tells the one-time watch.
func TestCronSchemaHasWatchFields(t *testing.T) {
	var s struct {
		Properties map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(CronJobTool{}.Schema().Parameters, &s); err != nil {
		t.Fatal(err)
	}
	if p := s.Properties["watch"]; p.Type != "boolean" || !strings.Contains(p.Description, "wakeAgent") ||
		!strings.Contains(p.Description, "only when the script output changes") {
		t.Fatalf("watch: %+v", p)
	}
	if p := s.Properties["continuity"]; p.Type != "boolean" || !strings.Contains(p.Description, "cron.run_history") {
		t.Fatalf("continuity: %+v", p)
	}
	p := s.Properties["effort"]
	for _, lvl := range config.EffortLevels {
		if p.Type != "string" || !strings.Contains(p.Description, lvl) {
			t.Fatalf("effort has no %q: %+v", lvl, p)
		}
	}
	d := CronJobTool{}.Schema().Description
	for _, w := range []string{
		"To wait until something changes, create a watch job with repeat 1.",
		`To fire at once when the condition is true, print {"wakeAgent": true} as the last line.`,
	} {
		if !strings.Contains(d, w) {
			t.Errorf("the description has no %q", w)
		}
	}
}

func TestCheckDeliverUsesParseDeliver(t *testing.T) {
	f := newScopeFixture(t)
	tool := CronJobTool{Store: f.jobs, Sessions: f.store}
	ctx := context.Background()
	for _, d := range []string{"origin", "local", "telegram:100", "telegram:100:42"} {
		if err := tool.checkDeliver(ctx, d, sessions.Scope{}, f.aliceEnv); err != nil {
			t.Errorf("%q: %v", d, err)
		}
	}
	for _, d := range []string{"telegram:-5", "telegram:-5:7", "telegram:"} {
		err := tool.checkDeliver(ctx, d, sessions.Scope{}, f.aliceEnv)
		if err == nil || !strings.Contains(err.Error(), "is outside this chat") {
			t.Errorf("%q: got %v", d, err)
		}
	}
}

// jobGate answers each job card with allow and err. It records each request.
type jobGate struct {
	NopGate
	allow bool
	err   error
	asks  *[]JobChangeRequest
}

func (g jobGate) AskJobChange(_ context.Context, _ *Env, r JobChangeRequest) (bool, error) {
	*g.asks = append(*g.asks, r)
	return g.allow, g.err
}

// cronScriptEnv returns an Env whose gate answers each job card with allow, and the requests
// that the gate got.
func cronScriptEnv(allow bool) (*Env, *[]JobChangeRequest) {
	asks := &[]JobChangeRequest{}
	env := tgEnv("cli:user", "primary")
	env.Gate = jobGate{allow: allow, asks: asks}
	return env, asks
}

// cronScriptTool returns a cronjob tool with a scripts folder that holds the script name.
func cronScriptTool(t *testing.T, name, body string) CronJobTool {
	t.Helper()
	tool := cronTool(t)
	tool.ScriptsDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(tool.ScriptsDir, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return tool
}

// cronSHA returns the SHA-256 of s as hex.
func cronSHA(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// noJobs fails the test when the store of the tool has a job.
func noJobs(t *testing.T, tool CronJobTool) {
	t.Helper()
	if jobs, err := tool.Store.List(context.Background()); err != nil || len(jobs) != 0 {
		t.Fatalf("the store must have no job: %d jobs, %v", len(jobs), err)
	}
}

func TestCreateWithScriptAsksTheOwner(t *testing.T) {
	const body = "echo one\necho two\n"
	tool := cronScriptTool(t, "check.sh", body)
	env, asks := cronScriptEnv(true)
	// The name has a line break. The card shows it as one line.
	runToolEnv(t, tool, `{"action":"create","name":"nightly\n check","schedule":"every 1h","no_agent":true,"script":"check.sh"}`, env)
	hash := cronSHA(body)
	want := "Job: nightly check · every 1h · no agent\nScript: scripts/check.sh\nsha256 " + hash[:4] + "…" + hash[60:] +
		" · 2 lines\n\n" + body
	if len(*asks) != 1 || (*asks)[0].Card != security.JobCardScript || (*asks)[0].Body != want {
		t.Fatalf("got  %+v\nwant %q", *asks, want)
	}
	if j := onlyJob(t, tool); j.ScriptSHA256 != hash || j.Script != "check.sh" {
		t.Fatalf("the stored hash is the hash of the card: %+v", j)
	}
}

func TestScriptCardOfAnAgentJob(t *testing.T) {
	tool := cronScriptTool(t, "data.py", "print(1)\n")
	env, asks := cronScriptEnv(true)
	dir := t.TempDir()
	long := strings.Repeat("x", 100)
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"create","name":%q,"schedule":"every 1h","prompt":"p","script":"data.py","workdir":%q}`, long, dir), env)
	hash := cronSHA("print(1)\n")
	want := "Job: " + strings.Repeat("x", 80) + " · every 1h · agent job\nScript: scripts/data.py\nFolder: " + dir +
		"\nsha256 " + hash[:4] + "…" + hash[60:] + " · 1 lines\n\nprint(1)\n"
	if len(*asks) != 1 || (*asks)[0].Body != want {
		t.Fatalf("got  %+v\nwant %q", *asks, want)
	}
	// A job with no name shows the base name of its script.
	runToolEnv(t, tool, `{"action":"create","schedule":"every 1h","prompt":"p","script":"data.py"}`, env)
	if len(*asks) != 2 || !strings.HasPrefix((*asks)[1].Body, "Job: data.py · every 1h · agent job\nScript: scripts/data.py\nsha256 ") {
		t.Fatalf("%+v", *asks)
	}
}

func TestScriptCardDenyKeepsTheRows(t *testing.T) {
	const args = `{"action":"create","schedule":"30m","no_agent":true,"script":"check.sh"}`
	tool := cronScriptTool(t, "check.sh", "echo hi\n")
	env, asks := cronScriptEnv(false)
	if out := runToolEnvErr(t, tool, args, env); !strings.Contains(out, "the owner did not allow the script scripts/check.sh") || len(*asks) != 1 {
		t.Fatal(out, *asks)
	}
	noJobs(t, tool)
	// An error of the gate, for example no Prompter, is a refusal too.
	env.Gate = jobGate{err: security.ErrNoPrompter, asks: asks}
	if out := runToolEnvErr(t, tool, args, env); !strings.Contains(out, "the owner did not allow the script scripts/check.sh") {
		t.Fatal(out)
	}
	// An Env with no gate is a refusal too.
	if out := runToolEnvErr(t, tool, args, tgEnv("cli:user", "primary")); !strings.Contains(out, "the owner did not allow the script scripts/check.sh") {
		t.Fatal(out)
	}
	noJobs(t, tool)
	// A tool with no scripts folder cannot read a script.
	bare := cronTool(t)
	before := len(*asks)
	runToolEnvErr(t, bare, args, env)
	if len(*asks) != before {
		t.Fatal("no card goes out for a script that the tool cannot read")
	}
	noJobs(t, bare)
}

func TestUpdateScriptCard(t *testing.T) {
	tool := cronScriptTool(t, "a.sh", "echo a\n")
	if err := os.WriteFile(filepath.Join(tool.ScriptsDir, "b.sh"), []byte("echo b\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env, asks := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","name":"n","schedule":"every 1h","prompt":"p","script":"a.sh"}`, env)
	id := onlyJob(t, tool).ID
	update := func(fields string) string { return fmt.Sprintf(`{"action":"update","job_id":%q,%s}`, id, fields) }
	*asks = nil
	// A change of other fields asks nothing and keeps the hash. An equal script value is no change.
	for _, fields := range []string{`"schedule":"every 2h"`, `"prompt":"q"`, `"script":" a.sh "`, `"no_agent":false`} {
		runToolEnv(t, tool, update(fields), env)
	}
	if j := onlyJob(t, tool); len(*asks) != 0 || j.ScriptSHA256 != cronSHA("echo a\n") {
		t.Fatalf("%+v %+v", *asks, j)
	}
	// A change of script, no_agent, or workdir asks, and the allow stores the hash of the card.
	dir := t.TempDir()
	for i, fields := range []string{`"script":"b.sh"`, `"no_agent":true`, fmt.Sprintf(`"workdir":%q`, dir)} {
		runToolEnv(t, tool, update(fields), env)
		if len(*asks) != i+1 || (*asks)[i].Card != security.JobCardScript {
			t.Fatalf("%s: %+v", fields, *asks)
		}
	}
	last := (*asks)[2].Body
	if !strings.HasPrefix(last, "Job: n · every 2h · no agent\nScript: scripts/b.sh\nFolder: "+dir+"\nsha256 ") ||
		!strings.HasSuffix(last, "\n\necho b\n") {
		t.Fatalf("%q", last)
	}
	if j := onlyJob(t, tool); j.Script != "b.sh" || j.ScriptSHA256 != cronSHA("echo b\n") || !j.NoAgent || j.Workdir != dir {
		t.Fatalf("%+v", j)
	}
	// A deny keeps the row.
	env.Gate = jobGate{allow: false, asks: asks}
	if out := runToolEnvErr(t, tool, update(`"script":"a.sh"`), env); !strings.Contains(out, "the owner did not allow the script scripts/a.sh") {
		t.Fatal(out)
	}
	if j := onlyJob(t, tool); j.Script != "b.sh" || j.ScriptSHA256 != cronSHA("echo b\n") {
		t.Fatalf("a deny must keep the row: %+v", j)
	}
	// An update that removes the script asks nothing.
	before := len(*asks)
	runToolEnv(t, tool, update(`"script":"","no_agent":false,"prompt":"p"`), env)
	if len(*asks) != before {
		t.Fatal("a job with no script after the update gets no card")
	}
}

func TestScriptAboveTheLimitGetsNoCard(t *testing.T) {
	tool := cronScriptTool(t, "big.sh", strings.Repeat("#", 1<<20+1))
	env, asks := cronScriptEnv(true)
	out := runToolEnvErr(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"big.sh"}`, env)
	if !strings.Contains(out, "the script scripts/big.sh is larger than 1 MB") || len(*asks) != 0 {
		t.Fatal(out, len(*asks))
	}
	noJobs(t, tool)
	// A script of exactly 1 MB gets its card.
	if err := os.WriteFile(filepath.Join(tool.ScriptsDir, "big.sh"), []byte(strings.Repeat("#", 1<<20)), 0o755); err != nil {
		t.Fatal(err)
	}
	runToolEnv(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"big.sh"}`, env)
	if len(*asks) != 1 {
		t.Fatal(len(*asks))
	}
}

// A script file that is deleted after the path check and before the read gives an error and
// no job row.
func TestScriptDeletedBeforeTheRead(t *testing.T) {
	tool := cronScriptTool(t, "check.sh", "echo hi\n")
	path := filepath.Join(tool.ScriptsDir, "check.sh")
	tool.afterCheck = func() {
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	}
	env, asks := cronScriptEnv(true)
	runToolEnvErr(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"check.sh"}`, env)
	if len(*asks) != 0 {
		t.Fatal("no card goes out for a file that is gone")
	}
	noJobs(t, tool)
}

// A job that the store refuses gets its error before the script card.
func TestBadJobGetsNoScriptCard(t *testing.T) {
	tool := cronScriptTool(t, "check.sh", "echo hi\n")
	if err := os.WriteFile(filepath.Join(tool.ScriptsDir, "next.sh"), []byte("echo next\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env, asks := cronScriptEnv(true)
	for _, args := range []string{
		`{"action":"create","schedule":"not a schedule","no_agent":true,"script":"check.sh"}`,
		`{"action":"create","schedule":"2026-10-27T09:00:00","no_agent":true,"script":"check.sh"}`,
		`{"action":"create","schedule":"30m","no_agent":true,"script":"check.sh","effort":"huge"}`,
	} {
		out := runToolEnvErr(t, tool, args, env)
		if !strings.Contains(out, "schedule") && !strings.Contains(out, "effort") {
			t.Errorf("%s: %q", args, out)
		}
	}
	if len(*asks) != 0 {
		t.Fatalf("no card goes out for a job that the store refuses: %+v", *asks)
	}
	noJobs(t, tool)

	draft := draftJob(t, tool, env, "mail", `,"script":"check.sh"`)
	*asks = nil
	for _, fields := range []string{
		`"script":"next.sh","schedule":"not a schedule"`,
		`"draft_only":false,"schedule":"not a schedule"`,
		`"script":"next.sh","schedule":"2026-10-27T09:00:00"`,
	} {
		out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,%s}`, draft.ID, fields), env)
		if !strings.Contains(out, "schedule") {
			t.Errorf("%s: %q", fields, out)
		}
	}
	if len(*asks) != 0 {
		t.Fatalf("no card goes out for a change that the store refuses: %+v", *asks)
	}
	if j := onlyJob(t, tool); j.Script != "check.sh" || !j.DraftOnly || j.Schedule != draft.Schedule {
		t.Fatalf("a refused change must keep the row: %+v", j)
	}
}

// The dashboard form is an owner call: no card, and the hash of the file at the create. A later
// edit keeps it.
func TestOwnerFormStoresTheHashWithNoCard(t *testing.T) {
	tool := cronScriptTool(t, "check.sh", "echo hi\n")
	env, asks := cronScriptEnv(false)
	env.OwnerForm = true
	runToolEnv(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"check.sh"}`, env)
	j := onlyJob(t, tool)
	if len(*asks) != 0 || j.ScriptSHA256 != cronSHA("echo hi\n") {
		t.Fatalf("%+v %+v", *asks, j)
	}
	if err := os.WriteFile(filepath.Join(tool.ScriptsDir, "check.sh"), []byte("echo new\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"script":"check.sh","no_agent":false,"prompt":"p"}`, j.ID), env)
	if j = onlyJob(t, tool); len(*asks) != 0 || j.ScriptSHA256 != cronSHA("echo hi\n") {
		t.Fatalf("%+v %+v", *asks, j)
	}
}

func TestOwnerFormEditKeepsTheApprovedHash(t *testing.T) {
	const old, changed = "echo hi\n", "echo new\n"
	setup := func(t *testing.T) (CronJobTool, *Env, cron.Job) {
		tool := cronScriptTool(t, "check.sh", old)
		env, _ := cronScriptEnv(false)
		env.OwnerForm = true
		runToolEnv(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"check.sh"}`, env)
		for name, body := range map[string]string{"check.sh": changed, "next.sh": "echo next\n"} {
			if err := os.WriteFile(filepath.Join(tool.ScriptsDir, name), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return tool, env, onlyJob(t, tool)
	}
	for name, c := range map[string]struct{ fields, want string }{
		"the work folder":      {`"workdir":"` + t.TempDir() + `"`, cronSHA(old)},
		"the same script name": {`"script":" check.sh ","no_agent":false,"prompt":"p"`, cronSHA(old)},
		"a new script name":    {`"script":"next.sh"`, cronSHA("echo next\n")},
	} {
		t.Run(name, func(t *testing.T) {
			tool, env, j := setup(t)
			runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,%s}`, j.ID, c.fields), env)
			if got := onlyJob(t, tool).ScriptSHA256; got != c.want {
				t.Fatalf("hash %q, want %q", got, c.want)
			}
		})
	}
	t.Run("a job with no stored hash", func(t *testing.T) {
		tool, env, j := setup(t)
		empty := ""
		if _, err := tool.Store.Update(context.Background(), j.ID, cron.JobPatch{ScriptSHA256: &empty}); err != nil {
			t.Fatal(err)
		}
		runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"no_agent":false,"prompt":"p"}`, j.ID), env)
		if got := onlyJob(t, tool).ScriptSHA256; got != cronSHA(changed) {
			t.Fatalf("hash %q", got)
		}
	})
	t.Run("a card still approves the present script in a chat", func(t *testing.T) {
		tool, _, j := setup(t)
		env, asks := cronScriptEnv(true)
		runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"no_agent":false,"prompt":"p"}`, j.ID), env)
		if got := onlyJob(t, tool).ScriptSHA256; len(*asks) != 1 || got != cronSHA(changed) {
			t.Fatalf("%d cards, hash %q", len(*asks), got)
		}
	})
}

func TestCreateStoresTheTelegramUser(t *testing.T) {
	for _, c := range []struct{ channel, user, want string }{
		{"telegram", "7", "7"},
		{"telegram", "", ""},
		{"cli", "7", ""},
		{"dashboard", "7", ""},
	} {
		tool := cronTool(t)
		env := &Env{SessionID: "sess1", SessionKey: "telegram:group:-100:9", Channel: c.channel, UserID: c.user}
		runToolEnv(t, tool, `{"action":"create","schedule":"30m","prompt":"p"}`, env)
		if j := onlyJob(t, tool); j.Origin.UserID != c.want || j.Origin.Kept {
			t.Fatalf("%s %q: %+v", c.channel, c.user, j.Origin)
		}
	}
}
