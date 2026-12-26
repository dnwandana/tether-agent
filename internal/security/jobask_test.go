package security

import (
	"context"
	"errors"
	"testing"
	"time"
)

// jobReq returns the request of a job card with the body of a script card.
func jobReq(card string) ApprovalRequest {
	return ApprovalRequest{SessionID: "s1", Scope: "telegram:42:0", JobCard: card,
		Command: "Job: nightly · every 1h · no agent\nScript: scripts/job.sh\nsha256 3f2a…91c0 · 1 lines\n\necho hi\n"}
}

func TestAskJobChangeCards(t *testing.T) {
	for _, c := range []struct{ card, rule, description string }{
		{JobCardScript, "cron_script_binding", "schedule a script that runs with no approval"},
		{JobCardDraft, "cron_draft_clear", "remove the draft-only limit of a job"},
	} {
		for _, a := range []struct {
			scope            Scope
			want             bool
			decision, logged string
		}{
			{ScopeOnce, true, DecisionAllowed, "once"},
			{ScopeAlways, true, DecisionAllowed, "once"},
			{ScopeDeny, false, DecisionDenied, ""},
		} {
			g := newGate(t, "manual", "deny")
			p := &countingPrompter{answer: a.scope}
			ok, err := g.AskJobChange(context.Background(), jobReq(c.card), p)
			if ok != a.want || err != nil || p.n != 1 {
				t.Fatalf("%s %s: got %v %v, %d prompts", c.card, a.scope, ok, err, p.n)
			}
			if !p.last.TapOnly || !p.last.NoSession || !p.last.NoAlways || p.last.JobCard != c.card ||
				p.last.PatternID != c.rule || p.last.Description != c.description || p.last.Tool != "cronjob" {
				t.Fatalf("%s: the prompter got %+v", c.card, p.last)
			}
			r := lastRow(t, g)
			if r.Tool != "cronjob" || r.Rule != c.rule || r.Decision != a.decision || r.Source != "owner" || r.Answer != a.logged {
				t.Fatalf("%s %s: row %+v", c.card, a.scope, r)
			}
		}
	}
}

func TestAskJobChangeRefusals(t *testing.T) {
	g := newGate(t, "manual", "deny")
	if ok, err := g.AskJobChange(context.Background(), jobReq(JobCardScript), nil); ok || !errors.Is(err, ErrNoPrompter) {
		t.Fatalf("got %v %v", ok, err)
	}
	if r := lastRow(t, g); r.Decision != DecisionBlocked || r.Source != "no-prompter" || r.Rule != "cron_script_binding" {
		t.Fatalf("%+v", r)
	}
	// A member turn gets no prompt.
	req := jobReq(JobCardDraft)
	req.Member = true
	p := &countingPrompter{answer: ScopeOnce}
	if ok, err := g.AskJobChange(context.Background(), req, p); ok || err != nil || p.n != 0 {
		t.Fatalf("got %v %v, %d prompts", ok, err, p.n)
	}
	if r := lastRow(t, g); r.Decision != DecisionBlocked || r.Source != "member" {
		t.Fatalf("%+v", r)
	}
	// No answer is a deny.
	g.Timeout = 50 * time.Millisecond
	if ok, err := g.AskJobChange(context.Background(), jobReq(JobCardScript), neverAnswers{}); ok || err != nil {
		t.Fatalf("got %v %v", ok, err)
	}
	if r := lastRow(t, g); r.Decision != DecisionDenied || r.Source != "timeout" {
		t.Fatalf("%+v", r)
	}
	// A request with no card value is refused with no prompt.
	p = &countingPrompter{answer: ScopeOnce}
	if ok, err := g.AskJobChange(context.Background(), jobReq(""), p); ok || err == nil || p.n != 0 {
		t.Fatalf("got %v %v, %d prompts", ok, err, p.n)
	}
}

func TestAskJobChangeTargetCard(t *testing.T) {
	if JobCardTarget != "target" {
		t.Fatal(JobCardTarget)
	}
	for _, a := range []struct {
		scope            Scope
		want             bool
		decision, logged string
	}{
		{ScopeOnce, true, DecisionAllowed, "once"},
		{ScopeAlways, true, DecisionAllowed, "once"},
		{ScopeDeny, false, DecisionDenied, ""},
	} {
		g := newGate(t, "manual", "deny")
		p := &countingPrompter{answer: a.scope}
		req := jobReq(JobCardTarget)
		req.Command = "Job: digest · every 1h\nNow: origin\nAfter: telegram:-1001234567890 (Team, group)"
		ok, err := g.AskJobChange(context.Background(), req, p)
		if ok != a.want || err != nil || p.n != 1 {
			t.Fatalf("%s: got %v %v, %d prompts", a.scope, ok, err, p.n)
		}
		if !p.last.TapOnly || !p.last.NoSession || !p.last.NoAlways || p.last.JobCard != JobCardTarget ||
			p.last.PatternID != "cron_deliver_target" || p.last.Description != "deliver the output of a job to another chat" ||
			p.last.Tool != "cronjob" || p.last.Command != req.Command {
			t.Fatalf("the prompter got %+v", p.last)
		}
		r := lastRow(t, g)
		if r.Tool != "cronjob" || r.Rule != "cron_deliver_target" || r.Decision != a.decision || r.Source != "owner" || r.Answer != a.logged {
			t.Fatalf("%s: row %+v", a.scope, r)
		}
	}
	// No prompter and a member turn refuse, as for each job card.
	g := newGate(t, "manual", "deny")
	if ok, err := g.AskJobChange(context.Background(), jobReq(JobCardTarget), nil); ok || !errors.Is(err, ErrNoPrompter) {
		t.Fatalf("got %v %v", ok, err)
	}
	member := jobReq(JobCardTarget)
	member.Member = true
	p := &countingPrompter{answer: ScopeOnce}
	if ok, err := g.AskJobChange(context.Background(), member, p); ok || err != nil || p.n != 0 {
		t.Fatalf("got %v %v, %d prompts", ok, err, p.n)
	}
}
