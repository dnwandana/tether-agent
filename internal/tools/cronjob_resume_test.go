package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/security"
)

// resumeScriptTool returns a cronjob tool with a scripts folder that holds check.sh and next.sh.
func resumeScriptTool(t *testing.T) CronJobTool {
	t.Helper()
	tool := cronTool(t)
	tool.ScriptsDir = t.TempDir()
	tool.Store.ScriptsDir = tool.ScriptsDir
	for name, text := range map[string]string{"check.sh": "echo hi\n", "next.sh": "echo next\n"} {
		if err := os.WriteFile(filepath.Join(tool.ScriptsDir, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return tool
}

// pauseCronJob disables the job id with the pause reason, as the scheduler does.
func pauseCronJob(t *testing.T, tool CronJobTool, id, reason string) {
	t.Helper()
	if _, err := tool.Store.DB.ExecContext(context.Background(),
		`UPDATE cron_jobs SET enabled=0, pause_reason=? WHERE id=?`, reason, id); err != nil {
		t.Fatal(err)
	}
}

func TestCronResumeScriptPauseAsksTheScriptCard(t *testing.T) {
	tool := resumeScriptTool(t)
	env, asks := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"check.sh"}`, env)
	id := onlyJob(t, tool).ID
	if err := os.WriteFile(filepath.Join(tool.ScriptsDir, "check.sh"), []byte("echo changed\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pauseCronJob(t, tool, id, cron.PauseScript)
	before := len(*asks)
	out := runToolEnv(t, tool, fmt.Sprintf(`{"action":"resume","job_id":%q}`, id), env)
	if len(*asks) != before+1 {
		t.Fatalf("the resume must ask one card: %+v", *asks)
	}
	ask := (*asks)[before]
	if ask.Card != security.JobCardScript || !strings.Contains(ask.Body, "echo changed") {
		t.Fatalf("%+v", ask)
	}
	j := onlyJob(t, tool)
	want := fmt.Sprintf("%x", sha256.Sum256([]byte("echo changed\n")))
	if !j.Enabled || j.PauseReason != "" || j.ScriptSHA256 != want || !strings.HasPrefix(out, "resumed job "+id) {
		t.Fatalf("%+v %q", j, out)
	}
}

func TestCronResumeScriptPauseDenied(t *testing.T) {
	tool := resumeScriptTool(t)
	allow, _ := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"check.sh"}`, allow)
	old := onlyJob(t, tool)
	pauseCronJob(t, tool, old.ID, cron.PauseScript)
	args := fmt.Sprintf(`{"action":"resume","job_id":%q}`, old.ID)
	deny, asks := cronScriptEnv(false)
	for _, env := range []*Env{deny, tgEnv("cli:user", "primary")} {
		out := runToolEnvErr(t, tool, args, env)
		if !strings.HasPrefix(out, "the owner did not allow the script ") || !strings.Contains(out, "check.sh") {
			t.Fatalf("%q", out)
		}
		if j := onlyJob(t, tool); j.Enabled || j.PauseReason != cron.PauseScript || j.ScriptSHA256 != old.ScriptSHA256 {
			t.Fatalf("a deny must keep the row: %+v", j)
		}
	}
	if len(*asks) != 1 {
		t.Fatalf("%+v", *asks)
	}
}

// The reason of the pause changes to owner while the script card waits. The allow of the card
// must not keep the job of a user who is no longer an owner.
func TestCronResumeReasonChangedWhileTheCardWaits(t *testing.T) {
	tool := resumeScriptTool(t)
	env, asks := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","schedule":"30m","no_agent":true,"script":"check.sh"}`, env)
	old := onlyJob(t, tool)
	pauseCronJob(t, tool, old.ID, cron.PauseScript)
	tool.afterCheck = func() { pauseCronJob(t, tool, old.ID, cron.PauseOwner) }
	before := len(*asks)
	out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"resume","job_id":%q}`, old.ID), env)
	if len(*asks) != before+1 || out != "cron: job "+old.ID+" changed while it resumed. Try again" {
		t.Fatalf("%q %+v", out, *asks)
	}
	if j := onlyJob(t, tool); j.Enabled || j.PauseReason != cron.PauseOwner || j.Origin.Kept || j.ScriptSHA256 != old.ScriptSHA256 {
		t.Fatalf("the resume must not change the row: %+v", j)
	}
}

// A resume that cannot work for its schedule fails before the script card.
func TestCronResumeOfAPastOneShotGetsNoCard(t *testing.T) {
	tool := resumeScriptTool(t)
	env, asks := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","schedule":"2026-10-27T11:00:00","no_agent":true,"script":"check.sh"}`, env)
	id := onlyJob(t, tool).ID
	pauseCronJob(t, tool, id, cron.PauseScript)
	tool.Store.Now = func() time.Time { return cronNow.Add(3 * time.Hour) }
	before := len(*asks)
	out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"resume","job_id":%q}`, id), env)
	if !strings.Contains(out, "Update the schedule first") || len(*asks) != before {
		t.Fatalf("%q %+v", out, *asks)
	}
	if j := onlyJob(t, tool); j.Enabled || j.PauseReason != cron.PauseScript {
		t.Fatalf("%+v", j)
	}
}

func TestCronResumeOwnerPauseIsRefused(t *testing.T) {
	tool := cronTool(t)
	env, asks := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","schedule":"every 2h","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	pauseCronJob(t, tool, id, cron.PauseOwner)
	out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"resume","job_id":%q}`, id), env)
	want := "the job " + id + " is paused, because the user who made it is no longer an owner. " +
		"Only the owner can resume it. Tell the owner to send /jobs"
	if out != want {
		t.Fatalf("%q", out)
	}
	if j := onlyJob(t, tool); j.Enabled || j.PauseReason != cron.PauseOwner || len(*asks) != 0 {
		t.Fatalf("%+v %+v", j, *asks)
	}
}

// A job that paused for its script and has no script now gets no card. Only the owner can
// resume it.
func TestCronResumeScriptPauseWithNoScriptIsRefused(t *testing.T) {
	tool := cronTool(t)
	env, asks := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","schedule":"every 2h","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	pauseCronJob(t, tool, id, cron.PauseScript)
	out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"resume","job_id":%q}`, id), env)
	want := "the job " + id + " is paused for its script, and the job has no script now. " +
		"Only the owner can resume it. Tell the owner to send /jobs"
	if out != want {
		t.Fatalf("%q", out)
	}
	if j := onlyJob(t, tool); j.Enabled || j.PauseReason != cron.PauseScript || len(*asks) != 0 {
		t.Fatalf("%+v %+v", j, *asks)
	}
}

// draftJob creates a draft-only job with the name and returns it.
func draftJob(t *testing.T, tool CronJobTool, env *Env, name, extra string) cron.Job {
	t.Helper()
	nameJSON, err := json.Marshal(name)
	if err != nil {
		t.Fatal(err)
	}
	runToolEnv(t, tool, `{"action":"create","name":`+string(nameJSON)+
		`,"schedule":"0 9 * * *","prompt":"Draft replies","draft_only":true,"deliver":"local"`+extra+`}`, env)
	return onlyJob(t, tool)
}

const (
	draftNow   = "Now: draft-only (no terminal, no web_fetch, no send)"
	draftAfter = "After: all tools of a cron job"
)

func TestCronUpdateClearsDraftOnlyWithACard(t *testing.T) {
	tool := cronTool(t)
	env, asks := cronScriptEnv(true)
	j := draftJob(t, tool, env, "mail\nJob: forged", "")
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"draft_only":false}`, j.ID), env)
	if len(*asks) != 1 {
		t.Fatalf("%+v", *asks)
	}
	want := "Job: mail Job: forged · " + j.Schedule + "\n" + draftNow + "\n" + draftAfter
	if a := (*asks)[0]; a.Card != security.JobCardDraft || a.Body != want {
		t.Fatalf("%+v", a)
	}
	if onlyJob(t, tool).DraftOnly {
		t.Fatal("an allow must clear draft_only")
	}
}

func TestCronUpdateClearDraftOnlyDenied(t *testing.T) {
	tool := cronTool(t)
	allow, _ := cronScriptEnv(true)
	j := draftJob(t, tool, allow, "mail", "")
	args := fmt.Sprintf(`{"action":"update","job_id":%q,"draft_only":false,"name":"renamed"}`, j.ID)
	deny, asks := cronScriptEnv(false)
	for _, env := range []*Env{deny, tgEnv("cli:user", "primary")} {
		out := runToolEnvErr(t, tool, args, env)
		if out != "the owner did not allow the change of draft_only for the job "+j.ID {
			t.Fatalf("%q", out)
		}
		if got := onlyJob(t, tool); !got.DraftOnly || got.Name != "mail" {
			t.Fatalf("a deny must keep the row: %+v", got)
		}
	}
	if len(*asks) != 1 {
		t.Fatalf("%+v", *asks)
	}
}

func TestCronUpdateDraftOnlyWithNoCard(t *testing.T) {
	tool := cronTool(t)
	env, asks := cronScriptEnv(false)
	j := draftJob(t, tool, env, "mail", "")
	// The update sets the value that the job has.
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"draft_only":true}`, j.ID), env)
	// The form of the owner asks nothing.
	form := tgEnv("cli:user", "primary")
	form.OwnerForm = true
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"draft_only":false}`, j.ID), form)
	if onlyJob(t, tool).DraftOnly {
		t.Fatal("the form must clear draft_only")
	}
	// The job is not draft-only now, so false changes nothing and asks nothing.
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"draft_only":false}`, j.ID), env)
	if len(*asks) != 0 {
		t.Fatalf("no card: %+v", *asks)
	}
}

func TestCronUpdateScriptAndDraftOnlyGiveOneCard(t *testing.T) {
	tool := resumeScriptTool(t)
	env, asks := cronScriptEnv(true)
	j := draftJob(t, tool, env, "mail", `,"script":"check.sh"`)
	before := len(*asks)
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"script":"next.sh","draft_only":false}`, j.ID), env)
	if len(*asks) != before+1 {
		t.Fatalf("one card for the two changes: %+v", *asks)
	}
	a := (*asks)[before]
	head, text, ok := strings.Cut(a.Body, "\n\n")
	if a.Card != security.JobCardScript || !ok || !strings.HasSuffix(head, "\n"+draftNow+"\n"+draftAfter) ||
		!strings.Contains(text, "echo next") {
		t.Fatalf("%+v", a)
	}
	got := onlyJob(t, tool)
	if got.DraftOnly || got.Script != "next.sh" || got.ScriptSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("echo next\n"))) {
		t.Fatalf("%+v", got)
	}
}

func TestJobLineShowsThePauseReason(t *testing.T) {
	tool := cronTool(t)
	env := tgEnv("cli:user", "primary")
	runToolEnv(t, tool, `{"action":"create","name":"digest","schedule":"every 1h","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	for _, c := range []struct{ reason, want string }{
		{cron.PauseScript, " · Paused: its script changed after you approved it.\n"},
		{cron.PauseOwner, " · Paused: the user who made it is no longer an owner.\n"},
	} {
		pauseCronJob(t, tool, id, c.reason)
		if out := runToolEnv(t, tool, `{"action":"list"}`, env); !strings.Contains(out, " · digest · paused · agent · ") ||
			!strings.HasSuffix(out, c.want) {
			t.Errorf("%s: %s", c.reason, out)
		}
	}
	// A reason that this binary does not know gives the general line.
	for _, reason := range []string{"future", cron.PauseFailures, ""} {
		pauseCronJob(t, tool, id, reason)
		if line := tool.jobLine(onlyJob(t, tool)); strings.Contains(line, "Paused:") || !strings.Contains(line, " · paused · ") {
			t.Errorf("%q: %s", reason, line)
		}
	}
}

func TestCronSchemaDraftOnlyText(t *testing.T) {
	var s struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(CronJobTool{}.Schema().Parameters, &s); err != nil {
		t.Fatal(err)
	}
	want := "Default false. Set true to make the job draft-only: it can read MCP data, search the web, " +
		"and use the media tools, which send their input to an outside service, " +
		"and it can write drafts, but it cannot send or fetch a URL. The run has no terminal, execute_code, " +
		"web_fetch, browser tools, or delegate_task. It has MCP read tools, except a tool that takes a URL " +
		"or a tool that only the server hint classes as read, " +
		"and each MCP draft tool that the owner approved with Always. A draft-only job delivers only to a " +
		"private chat or local, and it cannot use no_agent. On update, pass false to clear."
	if got := s.Properties["draft_only"].Description; got != want {
		t.Fatalf("%q", got)
	}
}
