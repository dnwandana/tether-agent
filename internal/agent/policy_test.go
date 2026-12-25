package agent

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

func TestTurnPolicyOf(t *testing.T) {
	chat := &sessions.Session{Kind: "chat"}
	rest := turnPolicy{rollbackNote: true, compact: true, checkpoint: true}
	member := turnPolicy{rememberShape: true, chatCard: true, rollbackNote: true, compact: true, checkpoint: true}
	owner := member
	owner.startReviews = true
	for _, c := range []struct {
		name string
		t    Turn
		sess *sessions.Session
		want turnPolicy
	}{
		{"owner", Turn{}, chat, owner},
		{"member", Turn{Member: true}, chat, member},
		{"read-only", Turn{Mode: security.ModeReadOnly}, chat, member},
		{"cron", Turn{}, &sessions.Session{Kind: "cron"}, rest},
		{"subagent", Turn{}, &sessions.Session{Kind: KindSubagent}, rest},
		{"review", Turn{review: &reviewOpts{}}, &sessions.Session{Kind: KindReview}, turnPolicy{review: true}},
		{"tidy", Turn{}, &sessions.Session{Kind: sessions.KindTidy}, rest},
	} {
		c.t.Session = c.sess
		if got := turnPolicyOf(&c.t, c.sess); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestReviewOptsNilSafe(t *testing.T) {
	var o *reviewOpts
	visible := map[string]bool{"terminal": true}
	schemas := []provider.ToolSchema{{Name: "terminal"}}
	v, s, d := o.tools(visible, schemas, "member deny")
	if !reflect.DeepEqual(v, visible) || !reflect.DeepEqual(s, schemas) || d != "member deny" {
		t.Fatal(v, s, d)
	}
	if o.gate(ctx) != ctx {
		t.Fatal("a nil reviewOpts must keep the context")
	}
	o.observe([]provider.ToolCall{{Name: "memory"}}, []tools.Result{{}})
}

func TestReviewOptsGateCapsSkillCalls(t *testing.T) {
	o := &reviewOpts{skillLimit: 1}
	g := o.gate(ctx)
	call := provider.ToolCall{Name: "skill_manage"}
	if txt := gateText(g, call); txt != "" {
		t.Fatal("the first skill change must pass:", txt)
	}
	if txt := gateText(g, call); txt != fmt.Sprintf(reviewSkillCap, 1) {
		t.Fatal(txt)
	}
}

// A member turn that compacts starts no review: the compaction hook sees NoReview.
func TestMemberCompactionStartsNoReview(t *testing.T) {
	a, sess, reviews := reviewAgent(t, scriptedForever(text(okSum)))
	p := a.Cfg.Providers["primary"]
	p.ContextWindow = 2000
	a.Cfg.Providers["primary"] = p
	a.Compactor = &ctxmgr.Compactor{Store: a.Store, DB: a.DB, Cfg: a.Cfg.Context, OnCompact: a.ReviewOnCompaction}
	seedHistory(t, a, sess.ID, 80)
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "new", Member: true, Toolsets: all(), Sink: &recSink{}}); err != nil {
		t.Fatal(err)
	}
	if comps, err := ctxmgr.LoadCompactions(ctx, a.DB, sess.ID); err != nil || len(comps) == 0 {
		t.Fatal("the turn must compact, else the hook does not run:", len(comps), err)
	}
	time.Sleep(20 * time.Millisecond)
	if n := len(reviews()); n != 0 {
		t.Fatal("a member turn must start no review, got", n)
	}
}

func TestLiveNoticesFollowsPolicy(t *testing.T) {
	chat := &sessions.Session{Kind: "chat"}
	sink := &recSink{}
	for _, c := range []struct {
		name string
		t    Turn
		want bool
	}{
		{"owner chat", Turn{Session: chat, Sink: sink}, true},
		{"no sink", Turn{Session: chat}, false},
		{"member", Turn{Session: chat, Sink: sink, Member: true}, false},
		{"review", Turn{Session: &sessions.Session{Kind: KindReview}, Sink: sink, review: &reviewOpts{}}, false},
		{"cron", Turn{Session: &sessions.Session{Kind: "cron"}, Sink: sink}, false},
	} {
		if got := liveNotices(c.t); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestTurnSystemOfReviewRunKeepsParentPrompt(t *testing.T) {
	a, sess := newAgent(t, scripted(text("ok")))
	builds := 0
	a.Prompts = NewPromptCache(func(context.Context, *sessions.Session, PromptKey, string) (string, time.Time) {
		builds++
		return "OWN", time.Time{}
	})
	got, at := a.turnSystem(ctx, Turn{Session: sess, review: &reviewOpts{}}, "cli")
	if got != "" || !at.IsZero() || builds != 0 {
		t.Fatalf("a review run sends the prompt of the parent: %q %v %d", got, at, builds)
	}
}
