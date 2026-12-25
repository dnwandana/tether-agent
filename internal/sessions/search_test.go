package sessions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// seedSession creates a session with n messages that alternate between the
// user and the assistant. Message 37 (1-based) holds "hetzner cx22 volume".
func seedSession(t *testing.T, s *Store, n int) *Session {
	t.Helper()
	ctx := context.Background()
	sess, err := s.Create(ctx, Session{Key: "cli:user", Source: "cli", Title: "infra talk"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= n; i++ {
		role := provider.RoleUser
		if i%2 == 0 {
			role = provider.RoleAssistant
		}
		text := fmt.Sprintf("message %d about the weather", i)
		if i == 37 {
			text = "the hetzner cx22 volume is full"
		}
		if _, err := s.Append(ctx, sess.ID, provider.Message{Role: role, Content: text}, MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	return sess
}

func TestSearchFindsOldPhraseAndScrolls(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	sess := seedSession(t, s, 200)
	hits, err := s.Search(ctx, `"hetzner cx22"`, 5, Scope{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].SessionID != sess.ID || !strings.Contains(hits[0].Snippet, "[hetzner") {
		t.Fatalf("%+v", hits)
	}
	if hits[0].Title != "infra talk" || hits[0].Date.IsZero() || hits[0].MessageID == 0 {
		t.Fatalf("%+v", hits[0])
	}
	ms, err := s.Around(ctx, sess.ID, hits[0].MessageID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 21 || ms[10].ID != hits[0].MessageID {
		t.Fatal(len(ms))
	}
	for i := 1; i < len(ms); i++ {
		if ms[i].ID <= ms[i-1].ID {
			t.Fatal("Around must return the messages in id order")
		}
	}
}

func TestAroundAtSessionEdges(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	sess := seedSession(t, s, 30)
	all, _ := s.Messages(ctx, sess.ID)
	ms, err := s.Around(ctx, sess.ID, all[2].ID, 10)
	if err != nil || len(ms) != 13 || ms[0].ID != all[0].ID {
		t.Fatal(len(ms), err)
	}
	ms, err = s.Around(ctx, sess.ID, all[29].ID, 5)
	if err != nil || len(ms) != 6 {
		t.Fatal(len(ms), err)
	}
}

func TestAroundOtherSessionMessageIsError(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	a := seedSession(t, s, 3)
	b := seedSession(t, s, 3)
	bm, _ := s.Messages(ctx, b.ID)
	if _, err := s.Around(ctx, a.ID, bm[0].ID, 5); err == nil {
		t.Fatal("a message of another session must be an error")
	}
}

func TestSearchNewestFirstAndLimit(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	seedSession(t, s, 20)
	hits, err := s.Search(ctx, "weather", 5, Scope{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 5 {
		t.Fatal(len(hits))
	}
	for i := 1; i < len(hits); i++ {
		if hits[i].MessageID >= hits[i-1].MessageID {
			t.Fatal("hits must be newest first")
		}
	}
}

func TestObservedMessagesSearchable(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	sess, _ := s.Create(ctx, Session{Key: "tg:group:1"})
	if _, err := s.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: "[ana|7]\nthe zanzibar plan"}, MessageMeta{Observed: true}); err != nil {
		t.Fatal(err)
	}
	hits, err := s.Search(ctx, "zanzibar", 5, Scope{All: true})
	if err != nil || len(hits) != 1 {
		t.Fatal(hits, err)
	}
}

func TestArchivedSessionsSearchable(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	sess, _ := s.Create(ctx, Session{Key: "cli:user", Archived: true})
	s.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: "quokka facts"}, MessageMeta{})
	if hits, err := s.Search(ctx, "quokka", 5, Scope{All: true}); err != nil || len(hits) != 1 {
		t.Fatal(hits, err)
	}
}

func TestBadFTSQueryIsHelpfulError(t *testing.T) {
	s := New(openTestDB(t))
	seedSession(t, s, 3)
	for _, q := range []string{`***`, `AND`, `NOT alpha`, `alpha OR NOT beta`} {
		_, err := s.Search(context.Background(), q, 5, Scope{All: true})
		if err == nil || !strings.Contains(err.Error(), "FTS5 query syntax") || !errors.Is(err, ErrQuerySyntax) {
			t.Errorf("%s: %v", q, err)
		}
	}
}

func TestSearchSkipsGoalJudgeSessions(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	chat, _ := s.Create(ctx, Session{Key: "telegram:1", Source: "telegram", Title: "cron fix"})
	judge, _ := s.Create(ctx, Session{Source: "telegram", Kind: KindGoalJudge, ParentID: chat.ID})
	for _, id := range []string{chat.ID, judge.ID} {
		if _, err := s.Append(ctx, id, provider.Message{Role: provider.RoleUser, Content: "the zebracron test is flaky"}, MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := s.Search(ctx, "zebracron", 10, Scope{All: true})
	if err != nil || len(hits) != 1 || hits[0].SessionID != chat.ID {
		t.Fatalf("%+v %v", hits, err)
	}
}

func TestSearchSkipsReviewSessions(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	chat, _ := s.Create(ctx, Session{Key: "telegram:1", Source: "telegram", Title: "deploy"})
	review, _ := s.Create(ctx, Session{Source: "telegram", Kind: "review", ParentID: chat.ID})
	cron, _ := s.Create(ctx, Session{Source: "cron", Kind: "cron"})
	child, _ := s.Create(ctx, Session{Source: "telegram", Kind: "subagent", ParentID: chat.ID})
	// The review session gets its message last, so it is the newest hit.
	for _, id := range []string{chat.ID, cron.ID, child.ID, review.ID} {
		if _, err := s.Append(ctx, id, provider.Message{Role: provider.RoleUser, Content: "the yakdeploy step failed"}, MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := s.Search(ctx, "yakdeploy", 10, Scope{All: true})
	if err != nil || len(hits) != 3 {
		t.Fatalf("%+v %v", hits, err)
	}
	for _, h := range hits {
		if h.SessionID == review.ID {
			t.Fatalf("the search returned the review session: %+v", hits)
		}
	}
	if hits[0].SessionID != child.ID || hits[1].SessionID != cron.ID || hits[2].SessionID != chat.ID {
		t.Fatalf("%+v", hits)
	}
}

func TestSearchSkipsAuxSessions(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	chat, _ := s.Create(ctx, Session{Key: "telegram:1", Source: "telegram", Title: "notes"})
	aux, _ := s.Create(ctx, Session{Source: "telegram", Kind: KindAux, ParentID: chat.ID, Title: "side calls"})
	if _, err := s.Append(ctx, chat.ID, provider.Message{Role: provider.RoleUser, Content: "start the compaction now"}, MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	// The aux row is the newest hit when the filter is missing.
	if _, err := s.Append(ctx, aux.ID, provider.Message{Role: provider.RoleAssistant, Content: "compaction"}, MessageMeta{Model: "glm-5.3"}); err != nil {
		t.Fatal(err)
	}
	hits, err := s.Search(ctx, "compaction", 10, Scope{All: true})
	if err != nil || len(hits) != 1 || hits[0].SessionID != chat.ID {
		t.Fatalf("%+v %v", hits, err)
	}
}

// SearchFiltered pages the hits and filters them by source, kind, and archived state in SQL.
func TestSearchFilteredPagesAndFilters(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	add := func(sess Session, text string) {
		t.Helper()
		created, err := s.Create(ctx, sess)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(ctx, created.ID, provider.Message{Role: provider.RoleUser, Content: text}, MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	add(Session{Key: "dashboard:owner", Source: "dashboard", Kind: "chat"}, "otter one")
	add(Session{Key: "telegram:dm:1", Source: "telegram", Kind: "chat"}, "otter two")
	add(Session{Key: "cron:j1", Source: "cron", Kind: "cron"}, "otter three")
	add(Session{Key: "dashboard:owner", Source: "dashboard", Kind: "chat", Archived: true}, "otter four")
	yes, no := true, false
	for _, c := range []struct {
		name string
		f    SearchFilter
		want []string
	}{
		{"all", SearchFilter{Limit: 10}, []string{"[otter] four", "[otter] three", "[otter] two", "[otter] one"}},
		{"second page", SearchFilter{Limit: 2, Offset: 2}, []string{"[otter] two", "[otter] one"}},
		{"source", SearchFilter{Limit: 10, Source: "telegram"}, []string{"[otter] two"}},
		{"kind", SearchFilter{Limit: 10, Kind: "cron"}, []string{"[otter] three"}},
		{"archived", SearchFilter{Limit: 10, Archived: &yes}, []string{"[otter] four"}},
		{"active dashboard", SearchFilter{Limit: 10, Source: "dashboard", Archived: &no}, []string{"[otter] one"}},
	} {
		hits, err := s.SearchFiltered(ctx, "otter", c.f, Scope{All: true})
		if err != nil {
			t.Fatal(c.name, err)
		}
		var got []string
		for _, h := range hits {
			got = append(got, h.Snippet)
		}
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	hits, err := s.SearchFiltered(ctx, "three", SearchFilter{Limit: 10}, Scope{All: true})
	if err != nil || len(hits) != 1 || hits[0].Source != "cron" || hits[0].Kind != "cron" {
		t.Fatalf("a hit names its source and kind: %+v %v", hits, err)
	}
}

func TestSearchSkipsTidySessions(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	chat, _ := s.Create(ctx, Session{Key: "telegram:1", Source: "telegram", Title: "rules"})
	tidy, _ := s.Create(ctx, Session{Source: "telegram", Kind: KindTidy, ParentID: chat.ID})
	for _, id := range []string{chat.ID, tidy.ID} {
		if _, err := s.Append(ctx, id, provider.Message{Role: provider.RoleUser, Content: "rules tidy marker"}, MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []SearchFilter{{}, {Source: "telegram"}} {
		hits, err := s.SearchFiltered(ctx, "rules tidy marker", f, Scope{All: true})
		if err != nil || len(hits) != 1 || hits[0].SessionID != chat.ID {
			t.Fatalf("%+v %+v %v", f, hits, err)
		}
	}
	hits, err := s.Search(ctx, "rules tidy marker", 10, Scope{All: true})
	if err != nil || len(hits) != 1 || hits[0].SessionID != chat.ID {
		t.Fatalf("%+v %v", hits, err)
	}
}

// SearchFiltered repairs a query that SQLite refuses. The words of a repaired query are plain.
func TestSearchRepairsARefusedQuery(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	sess, err := s.Create(ctx, Session{Key: "cli:user", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"the unbalanced tree", "a plan", "foo:bar is set", "x marks", "c++ code", "editor-write on 2026-12-15",
		"日本語-検索 works", "alpha only", "alpha and beta"} {
		if _, err := s.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: text}, MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ query, want string }{
		{`"unbalanced`, "the [unbalanced] tree"},
		{`a AND`, "[a] plan"},
		{`foo:bar`, "[foo:bar] is set"},
		{`(x`, "[x] marks"},
		{`c++`, "[c]++ code"},
		{`editor-write`, "[editor-write] on 2026-12-15"},
		{`2026-12-15`, "editor-write on [2026-12-15]"},
		{`alpha AND NOT beta`, "[alpha] only"},
		{`日本語-検索`, "[日本語-検索] works"},
	} {
		hits, err := s.Search(ctx, tc.query, 5, Scope{All: true})
		if err != nil || len(hits) != 1 || hits[0].Snippet != tc.want {
			t.Errorf("%s: got %+v %v, want one hit %q", tc.query, hits, err, tc.want)
		}
	}
	// A repaired query with no match gives no hit and no error.
	if hits, err := s.Search(ctx, "no-such-word", 5, Scope{All: true}); err != nil || len(hits) != 0 {
		t.Fatalf("%+v %v", hits, err)
	}
}

// The second search uses the filter, the page, and the scope of the first one.
func TestRepairedSearchKeepsTheFilter(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	for _, c := range []struct{ key, source, text string }{
		{"telegram:dm:1", "telegram", "web-app one"},
		{"telegram:dm:1", "telegram", "web-app two"},
		{"telegram:dm:1", "telegram", "web-app three"},
		{"cli:user", "cli", "web-app four"},
	} {
		sess, err := s.Create(ctx, Session{Key: c.key, Source: c.source})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: c.text}, MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name string
		f    SearchFilter
		sc   Scope
		want string
	}{
		{"source", SearchFilter{Source: "telegram"}, Scope{All: true}, "[web-app] three|[web-app] two|[web-app] one"},
		{"limit and offset", SearchFilter{Limit: 2, Offset: 1}, Scope{All: true}, "[web-app] three|[web-app] two"},
		{"scope", SearchFilter{}, Scope{Keys: []string{"cli:user"}}, "[web-app] four"},
		{"empty scope", SearchFilter{}, Scope{}, ""},
		{"offset after the last hit", SearchFilter{Offset: 4}, Scope{All: true}, ""},
	} {
		hits, err := s.SearchFiltered(ctx, "web-app", c.f, c.sc)
		if err != nil {
			t.Fatal(c.name, err)
		}
		var got []string
		for _, h := range hits {
			got = append(got, h.Snippet)
		}
		if strings.Join(got, "|") != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
