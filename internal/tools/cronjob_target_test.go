package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/security"
)

// targetTool returns a cronjob tool whose TargetInfo names each chat "Team", a group.
func targetTool(t *testing.T) CronJobTool {
	t.Helper()
	tool := cronTool(t)
	tool.TargetInfo = func(_ context.Context, to cron.Target) cron.TargetInfo {
		return cron.TargetInfo{Title: "Team\nNow: local", Kind: "group"}
	}
	return tool
}

func TestCronTargetCardAtCreate(t *testing.T) {
	tool := targetTool(t)
	env, asks := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","name":"digest","schedule":"every 1h","prompt":"p","deliver":" telegram:-1001234567890:7 "}`, env)
	want := "Job: digest · every 1h\nNow: origin\nAfter: telegram:-1001234567890:7 (Team Now: local, group)"
	if len(*asks) != 1 || (*asks)[0].Card != security.JobCardTarget || (*asks)[0].Body != want {
		t.Fatalf("got  %+v\nwant %q", *asks, want)
	}
	if j := onlyJob(t, tool); j.Deliver != "telegram:-1001234567890:7" {
		t.Fatalf("%+v", j)
	}
	// A tool with no TargetInfo, and a chat with no title, show "unknown chat".
	for _, info := range []func(context.Context, cron.Target) cron.TargetInfo{
		nil,
		func(context.Context, cron.Target) cron.TargetInfo { return cron.TargetInfo{} },
	} {
		bare := cronTool(t)
		bare.TargetInfo = info
		*asks = nil
		runToolEnv(t, bare, `{"action":"create","name":"digest","schedule":"every 1h","prompt":"p","deliver":"telegram:-5"}`, env)
		if len(*asks) != 1 || (*asks)[0].Body != "Job: digest · every 1h\nNow: origin\nAfter: telegram:-5 (unknown chat)" {
			t.Fatalf("%+v", *asks)
		}
	}
}

// With no name, the card shows the name that the store gives the job.
func TestCronTargetCardDefaultName(t *testing.T) {
	for _, name := range []string{``, `"name":" ",`} {
		tool := targetTool(t)
		env, asks := cronScriptEnv(true)
		runToolEnv(t, tool, `{"action":"create",`+name+`"schedule":"every 1h","prompt":"Send the  weather of Jakarta","deliver":"telegram:-5"}`, env)
		if len(*asks) != 1 || !strings.HasPrefix((*asks)[0].Body, "Job: Send the weather of Jakarta · every 1h\n") {
			t.Fatalf("%+v", *asks)
		}
		if j := onlyJob(t, tool); j.Name != "Send the weather of Jakarta" {
			t.Fatalf("%+v", j)
		}
	}
}

func TestCronTargetCardNotNeeded(t *testing.T) {
	tool := targetTool(t)
	env, asks := cronScriptEnv(true)
	// No target, origin, and local ask nothing.
	for _, deliver := range []string{``, `,"deliver":""`, `,"deliver":"origin"`, `,"deliver":" local "`} {
		runToolEnv(t, tool, `{"action":"create","schedule":"every 1h","prompt":"p"`+deliver+`}`, env)
	}
	// The form of the owner asks nothing.
	form := tgEnv("dashboard", "primary")
	form.OwnerForm = true
	runToolEnv(t, tool, `{"action":"create","schedule":"every 1h","prompt":"p","deliver":"telegram:-5"}`, form)
	// A Telegram caller can set only its own chat, and that target is the origin chat.
	tg := tgEnv("telegram:group:-100:17", "primary")
	tg.Gate = jobGate{allow: true, asks: asks}
	runToolEnv(t, tool, `{"action":"create","name":"own","schedule":"every 1h","prompt":"p","deliver":"telegram:-100"}`, tg)
	if len(*asks) != 0 {
		t.Fatalf("no card: %+v", *asks)
	}
}

func TestCronTargetCardAtUpdate(t *testing.T) {
	tool := targetTool(t)
	env, asks := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","name":"digest","schedule":"every 1h","prompt":"p","deliver":"local"}`, env)
	id := onlyJob(t, tool).ID
	update := func(fields string) string { return fmt.Sprintf(`{"action":"update","job_id":%q,%s}`, id, fields) }
	// A change of other fields, and a change to origin or local, ask nothing.
	for _, fields := range []string{`"prompt":"q"`, `"deliver":"origin"`, `"deliver":"local"`} {
		runToolEnv(t, tool, update(fields), env)
	}
	if len(*asks) != 0 {
		t.Fatalf("no card: %+v", *asks)
	}
	// A new target in another chat asks, and the card shows the stored value.
	runToolEnv(t, tool, update(`"deliver":"telegram:-5"`), env)
	want := "Job: digest · every 1h\nNow: local\nAfter: telegram:-5 (Team Now: local, group)"
	if len(*asks) != 1 || (*asks)[0].Card != security.JobCardTarget || (*asks)[0].Body != want {
		t.Fatalf("got  %+v\nwant %q", *asks, want)
	}
	// The same target, and a change of only the thread in the same chat, ask nothing.
	for _, fields := range []string{`"deliver":"telegram:-5"`, `"deliver":" telegram:-5:7 "`, `"deliver":"telegram:-5:9"`, `"deliver":"telegram:-5"`} {
		runToolEnv(t, tool, update(fields), env)
	}
	if len(*asks) != 1 || onlyJob(t, tool).Deliver != "telegram:-5" {
		t.Fatalf("%+v %+v", *asks, onlyJob(t, tool))
	}
	// Another chat asks again.
	runToolEnv(t, tool, update(`"deliver":"telegram:-6"`), env)
	if len(*asks) != 2 || !strings.Contains((*asks)[1].Body, "\nNow: telegram:-5\nAfter: telegram:-6 (") {
		t.Fatalf("%+v", *asks)
	}
}

func TestCronTargetCardDenied(t *testing.T) {
	tool := targetTool(t)
	const create = `{"action":"create","name":"digest","schedule":"every 1h","prompt":"p","deliver":"telegram:-5"}`
	deny, asks := cronScriptEnv(false)
	noPrompter, _ := cronScriptEnv(false)
	noPrompter.Gate = jobGate{err: security.ErrNoPrompter, asks: asks}
	// A deny, a gate with no prompter, and an Env with no gate store nothing.
	for _, env := range []*Env{deny, noPrompter, tgEnv("cli:user", "primary")} {
		if out := runToolEnvErr(t, tool, create, env); out != "the owner did not allow the delivery target telegram:-5" {
			t.Fatalf("%q", out)
		}
		noJobs(t, tool)
	}
	if len(*asks) != 2 {
		t.Fatalf("%+v", *asks)
	}
	// A denied change keeps the row.
	allow, _ := cronScriptEnv(true)
	runToolEnv(t, tool, `{"action":"create","name":"digest","schedule":"every 1h","prompt":"p"}`, allow)
	id := onlyJob(t, tool).ID
	out := runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"deliver":"telegram:-5","prompt":"q"}`, id), deny)
	if out != "the owner did not allow the delivery target telegram:-5" {
		t.Fatalf("%q", out)
	}
	if j := onlyJob(t, tool); j.Deliver != "" || j.Prompt != "p" {
		t.Fatalf("a deny must keep the row: %+v", j)
	}
}

func TestBadTargetGetsNoCard(t *testing.T) {
	tool := targetTool(t)
	env, asks := cronScriptEnv(true)
	for _, args := range []string{
		// A line break in the value would put a forged line on the card.
		`{"action":"create","schedule":"every 1h","prompt":"p","deliver":"telegram:-5\nAfter: telegram:1 (Home, private chat)"}`,
		`{"action":"create","schedule":"every 1h","prompt":"p","deliver":"telegram:-5:7\nx"}`,
		`{"action":"create","schedule":"every 1h","prompt":"p","deliver":"slack:general"}`,
		// The store refuses the job for another field.
		`{"action":"create","schedule":"not a schedule","prompt":"p","deliver":"telegram:-5"}`,
	} {
		runToolEnvErr(t, tool, args, env)
	}
	noJobs(t, tool)
	runToolEnv(t, tool, `{"action":"create","name":"digest","schedule":"every 1h","prompt":"p"}`, env)
	id := onlyJob(t, tool).ID
	for _, fields := range []string{
		`"deliver":"telegram:-5\nAfter: telegram:1 (Home, private chat)"`,
		`"deliver":"telegram:-5","schedule":"not a schedule"`,
	} {
		runToolEnvErr(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,%s}`, id, fields), env)
	}
	if len(*asks) != 0 {
		t.Fatalf("no card goes out for a job that the store refuses: %+v", *asks)
	}
	if j := onlyJob(t, tool); j.Deliver != "" {
		t.Fatalf("%+v", j)
	}
}

func TestCronTargetJoinsTheScriptCard(t *testing.T) {
	tool := cronScriptTool(t, "check.sh", "echo hi\n")
	tool.TargetInfo = func(context.Context, cron.Target) cron.TargetInfo {
		return cron.TargetInfo{Title: "Team", Kind: "group"}
	}
	env, asks := cronScriptEnv(true)
	// A create that binds a script and sets a target shows one card: the script card.
	runToolEnv(t, tool, `{"action":"create","name":"nightly","schedule":"every 1h","no_agent":true,"script":"check.sh","deliver":"telegram:-5"}`, env)
	if len(*asks) != 1 {
		t.Fatalf("one card for the two changes: %+v", *asks)
	}
	head, text, ok := strings.Cut((*asks)[0].Body, "\n\n")
	if (*asks)[0].Card != security.JobCardScript || !ok || text != "echo hi\n" ||
		!strings.HasSuffix(head, " lines\nNow: origin\nAfter: telegram:-5 (Team, group)") {
		t.Fatalf("%+v", (*asks)[0])
	}
	if j := onlyJob(t, tool); j.Deliver != "telegram:-5" || j.ScriptSHA256 != cronSHA("echo hi\n") {
		t.Fatalf("%+v", j)
	}
}

func TestCronTargetJoinsTheDraftCard(t *testing.T) {
	tool := targetTool(t)
	tool.Store.IsPrivate = func(context.Context, cron.Target) bool { return true }
	env, asks := cronScriptEnv(true)
	j := draftJob(t, tool, env, "mail", "")
	*asks = nil
	runToolEnv(t, tool, fmt.Sprintf(`{"action":"update","job_id":%q,"draft_only":false,"deliver":"telegram:-5"}`, j.ID), env)
	want := "Job: mail · " + j.Schedule + "\n" + draftNow + "\n" + draftAfter + "\nNow: local\nAfter: telegram:-5 (Team Now: local, group)"
	if len(*asks) != 1 || (*asks)[0].Card != security.JobCardDraft || (*asks)[0].Body != want {
		t.Fatalf("got  %+v\nwant %q", *asks, want)
	}
	if got := onlyJob(t, tool); got.DraftOnly || got.Deliver != "telegram:-5" {
		t.Fatalf("%+v", got)
	}
}

func TestCronSchemaDeliverNamesTheCard(t *testing.T) {
	if s := string(CronJobTool{}.Schema().Parameters); !strings.Contains(s, "The owner gets a card before a job stores a target in another chat.") {
		t.Fatal("the deliver description must name the card")
	}
}
