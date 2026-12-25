package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// quotaFailure returns the error of a chain with one entry whose quota is used up, with no
// known reset time.
func quotaFailure() error {
	body := `{"type":"error","error":{"type":"GoUsageLimitError","message":"Go usage limit exceeded"}}`
	return errors.Join(&provider.ClassedError{Entry: "primary", Class: provider.ClassQuota,
		Err: fmt.Errorf("provider primary: %w: %w: %s", provider.ErrBeforeFirstByte,
			&provider.HTTPStatusError{Code: 429, Body: body}, body)})
}

// A failed turn with a used-up quota shows the quota text. The turn end keeps the raw error
// for the log. Another error keeps its raw text.
func TestQuotaFailReplyInGateway(t *testing.T) {
	ctx := context.Background()
	g := &Gateway{Deps: testDeps(t, &fakeProv{script: []step{{err: quotaFailure()}}})}
	// This test is for the text with the waits off.
	g.Deps.Cfg.Agent.LimitWaitMaxS = 0
	f := &recFactory{}

	end := g.turn(ctx, &pendingTurn{in: inb("k1", "hi"), newRenderer: f.new})
	if end.err == nil || !strings.Contains(end.err.Error(), "GoUsageLimitError") {
		t.Fatal(end.err)
	}
	want := fmt.Sprintf(agent.NoteQuotaAloneUnknown, "primary")
	if r := f.list[0]; r.err == nil || r.err.Error() != want || !errors.Is(r.err, provider.ErrBeforeFirstByte) {
		t.Fatalf("%v", r.err)
	}

	// The first gateway skips the entry until the reset, so the other error needs a new one.
	g = &Gateway{Deps: testDeps(t, &fakeProv{script: []step{{err: errors.New("provider down")}}})}
	end = g.turn(ctx, &pendingTurn{in: inb("k1", "again"), newRenderer: f.new})
	if r := f.list[1]; end.err == nil || r.err == nil || !strings.Contains(r.err.Error(), "provider down") {
		t.Fatalf("%v", r.err)
	}
}

// The CLI prints the quota text in place of "error: <raw error>".
func TestQuotaFailReplyInCLI(t *testing.T) {
	var out bytes.Buffer
	c := &CLI{In: strings.NewReader("hi\nagain\n"), Out: &out, Deps: &Deps{Store: sessions.New(openTestDB(t))}, Key: "cli:test",
		Turn: func(_ context.Context, _ *sessions.Session, text string, _ io.Writer) (agent.TurnResult, error) {
			if text == "hi" {
				return agent.TurnResult{}, fmt.Errorf("agent: the model call to primary failed: %w", quotaFailure())
			}
			return agent.TurnResult{}, errors.New("provider down")
		}}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	want := fmt.Sprintf(agent.NoteQuotaAloneUnknown, "primary") + "\n"
	if !strings.Contains(got, want) || strings.Contains(got, "GoUsageLimitError") || !strings.Contains(got, "error: provider down\n") {
		t.Fatalf("%q", got)
	}
}

// A member sees no account state. The owner sees the text for an account with no credit.
func TestLimitReplyByRole(t *testing.T) {
	ctx := context.Background()
	noCredit := errors.Join(&provider.ClassedError{Entry: "primary", Class: provider.ClassNoCredit,
		Err: &provider.HTTPStatusError{Code: 402}})
	for _, c := range []struct {
		name  string
		err   error
		owner bool
		want  string
	}{
		{"member, quota", quotaFailure(), false, limitwait.TextMemberTurn},
		{"member, no credit", noCredit, false, limitwait.TextMemberTurn},
		{"owner, no credit", noCredit, true, limitwait.NoCreditText("primary")},
	} {
		g := &Gateway{Deps: testDeps(t, &fakeProv{script: []step{{err: c.err}}})}
		f := &recFactory{}
		in := inb("k1", "hi")
		in.Owner = c.owner
		g.turn(ctx, &pendingTurn{in: in, newRenderer: f.new})
		if r := f.list[0]; r.err == nil || r.err.Error() != c.want {
			t.Errorf("%s: %v", c.name, r.err)
		}
	}
}

// ReplyText gives the text of a reply error of Tether Agent, also through a wrap. A raw
// error, a quota error with no reply text, and nil give false.
func TestReplyText(t *testing.T) {
	q := &replyError{text: fmt.Sprintf(agent.NoteQuotaAloneUnknown, "primary"), err: quotaFailure()}
	if text, ok := ReplyText(q); !ok || text != q.text {
		t.Fatalf("%q %v", text, ok)
	}
	if text, ok := ReplyText(fmt.Errorf("turn: %w", q)); !ok || text != q.text {
		t.Fatalf("wrapped: %q %v", text, ok)
	}
	for _, err := range []error{nil, errors.New("provider down"), quotaFailure()} {
		if text, ok := ReplyText(err); ok || text != "" {
			t.Fatalf("%v: %q %v", err, text, ok)
		}
	}
}
