package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/dnwandana/tether-agent/internal/learn"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// memHistory is an in-memory memory.History.
type memHistory struct {
	mu    sync.Mutex
	edits []memory.Edit
}

func (h *memHistory) Record(_ context.Context, e memory.Edit) (int64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	e.ID = int64(len(h.edits) + 1)
	h.edits = append(h.edits, e)
	return e.ID, nil
}

func (h *memHistory) Get(_ context.Context, id int64) (memory.Edit, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if id < 1 || int(id) > len(h.edits) {
		return memory.Edit{}, errors.New("no such edit")
	}
	return h.edits[id-1], nil
}

func (h *memHistory) MarkUndone(context.Context, int64, int64) error              { return nil }
func (h *memHistory) RecentPage(context.Context, int, int) ([]memory.Edit, error) { return nil, nil }
func (h *memHistory) Recent(context.Context, int) ([]memory.Edit, error)          { return nil, nil }
func (h *memHistory) Blocked(context.Context, string) (bool, error)               { return false, nil }
func (h *memHistory) AddBlock(context.Context, memory.Block) error                { return nil }
func (h *memHistory) ClearBlock(context.Context, string) error                    { return nil }
func (h *memHistory) DeleteBlockOf(context.Context, int64) error                  { return nil }

// fakeNotices is a NoticeStore that records each call.
type fakeNotices struct {
	mu    sync.Mutex
	keys  []string
	texts []string
	items [][]learn.NoticeItem
}

func (f *fakeNotices) Create(_ context.Context, key, text string, items []learn.NoticeItem) (learn.Notice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, key)
	f.texts = append(f.texts, text)
	f.items = append(f.items, items)
	return learn.Notice{ID: int64(len(f.keys)), Stamp: "a3f1"}, nil
}

// refTool is a tool that adds one edit ref of kind when it runs.
type refTool struct {
	name, set, kind string
	next            *int64
}

func (r refTool) Name() string       { return r.name }
func (r refTool) Toolset() string    { return r.set }
func (r refTool) ParallelSafe() bool { return false }
func (r refTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: r.name, Description: r.name, Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (r refTool) Run(_ context.Context, _ json.RawMessage, env *tools.Env) (string, error) {
	*r.next++
	tools.AddEdit(env, r.kind, *r.next)
	return "ok", nil
}

// heldMemory is a memory tool that holds each write.
type heldMemory struct{ next *int64 }

func (heldMemory) Name() string       { return "memory" }
func (heldMemory) Toolset() string    { return tools.SetMemory }
func (heldMemory) ParallelSafe() bool { return false }
func (heldMemory) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: "memory", Description: "memory", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (h heldMemory) Run(_ context.Context, _ json.RawMessage, env *tools.Env) (string, error) {
	tools.MarkOutside(env, "web_fetch", "docs.z.ai")
	*h.next++
	tools.AddEdit(env, "held", *h.next)
	return tools.HeldResultPrefix + " this turn read outside content (web_fetch docs.z.ai).", nil
}

func TestCardText(t *testing.T) {
	const rule = "Do not send a file unless I ask"
	long := strings.Repeat("a", 301)
	many := make([]memory.Edit, 12)
	for i := range many {
		many[i] = memory.Edit{Target: "memory", Action: "add", NewText: "x"}
	}
	cases := []struct {
		name   string
		edits  []memory.Edit
		copies []skills.Copy
		extra  []string
		want   string
	}{
		{"user add with quote", []memory.Edit{{Target: "user", Action: "add", NewText: "The user prefers Go", Quote: "I prefer Go always"}}, nil, nil,
			"💾 User profile updated (add)\nNow: `The user prefers Go`\nYou said: \"I prefer Go always\""},
		{"memory replace", []memory.Edit{{Target: "memory", Action: "replace", OldText: "VPS = hetzner", NewText: "VPS = ovh"}}, nil, nil,
			"💾 Memory updated (replace)\nWas: `VPS = hetzner`\nNow: `VPS = ovh`"},
		{"user remove", []memory.Edit{{Target: "user", Action: "remove", OldText: "The user prefers Go"}}, nil, nil,
			"💾 User profile updated (remove)\nWas: `The user prefers Go`"},
		{"rule add", []memory.Edit{{Target: "rule", Action: "add", NewText: rule}}, nil, nil, "📌 Rule saved\nNow: `" + rule + "`"},
		{"rule replace", []memory.Edit{{Target: "rule", Action: "replace", OldText: rule, NewText: rule}}, nil, nil,
			"📌 Rule changed\nWas: `" + rule + "`\nNow: `" + rule + "`"},
		{"rule remove", []memory.Edit{{Target: "rule", Action: "remove", OldText: rule}}, nil, nil, "📌 Rule removed\nWas: `" + rule + "`"},
		{"move to note", []memory.Edit{{Target: "memory", Dest: "note:archive-memory", Action: "move", OldText: "Tether update procedure"}}, nil, nil,
			"💾 Memory updated (move)\nWas: `Tether update procedure`\nMoved to note archive-memory"},
		{"move to rule", []memory.Edit{{Target: "note:inbox-user", Dest: "rule", Action: "move", NewText: rule, Quote: "do not send a file unless I ask"}}, nil, nil,
			"📌 Rule saved\nNow: `" + rule + "`\nYou said: \"do not send a file unless I ask\""},
		{"note add", []memory.Edit{{Target: "note:inbox-user", Action: "add", NewText: "x"}}, nil, nil,
			"💾 Memory note updated (add): inbox-user\nNow: `x`"},
		{"cut of the old text only", []memory.Edit{{Target: "memory", Action: "replace", OldText: long, NewText: strings.Repeat("é", 500)}}, nil, nil,
			"💾 Memory updated (replace)\nWas: `" + strings.Repeat("a", 300) + "…`\nNow: `" + strings.Repeat("é", 500) + "`"},
		{"backtick and newline", []memory.Edit{{Target: "memory", Action: "add", NewText: "a `b`\n c"}}, nil, nil,
			"💾 Memory updated (add)\nNow: `a 'b' c`"},
		{"hidden rune", []memory.Edit{{Target: "memory", Action: "add", NewText: "VPS\u200b = ovh"}}, nil, nil,
			"💾 Memory updated (add)\nNow: `VPS<U+200B> = ovh`"},
		{"quote escape", []memory.Edit{{Target: "memory", Action: "add", NewText: "x", Quote: "use *bold*"}}, nil, nil,
			"💾 Memory updated (add)\nNow: `x`\nYou said: \"use \\*bold\\*\""},
		{"skill groups", nil, []skills.Copy{{Name: "a", Action: "patch"}, {Name: "b", Action: "write_file"}, {Name: "c", Action: "create"},
			{Name: "d", Action: "delete"}, {Name: "e", Action: "delete"}}, nil,
			"🧩 Skills updated: a, b\n🧩 Skill created: c\n🧩 Skills deleted: d, e"},
		{"skill escape", nil, []skills.Copy{{Name: "my_skill", Action: "patch"}}, nil, "🧩 Skill updated: my\\_skill"},
		{"skill created and updated in one run", nil, []skills.Copy{{Name: "repo-onboarding", Action: "create"},
			{Name: "repo-onboarding", Action: "patch"}}, nil, "🧩 Skill created: repo-onboarding"},
		{"created wins for that skill only", nil, []skills.Copy{{Name: "a", Action: "create"}, {Name: "a", Action: "patch"},
			{Name: "b", Action: "patch"}, {Name: "a", Action: "delete"}}, nil,
			"🧩 Skill created: a\n🧩 Skill updated: b\n🧩 Skill deleted: a"},
		{"expire", []memory.Edit{{Target: "memory", Action: "expire", OldText: "x"}}, nil, nil, ""},
		{"undo and redo", []memory.Edit{{Target: "memory", Action: "undo"}, {Target: "memory", Action: "redo"}}, nil, nil, ""},
		{"nothing", nil, nil, nil, ""},
		{"twelve adds", many, nil, nil, strings.Repeat("💾 Memory updated (add)\nNow: `x`\n", 10) + "… and 2 more. /memory log"},
		{"the created line covers its patch in the count", many[:9], []skills.Copy{{Name: "a", Action: "create"}, {Name: "a", Action: "patch"}}, nil,
			strings.Repeat("💾 Memory updated (add)\nNow: `x`\n", 9) + "🧩 Skill created: a"},
		{"a hidden skill names the skill log", many[:10], []skills.Copy{{Name: "b", Action: "patch"}}, nil,
			strings.Repeat("💾 Memory updated (add)\nNow: `x`\n", 10) + "… and 1 more. /memory log · /skills log"},
		{"extra last", []memory.Edit{{Target: "memory", Action: "add", NewText: "x"}}, nil, []string{"User profile 1363 → 712 of 1375"},
			"💾 Memory updated (add)\nNow: `x`\nUser profile 1363 → 712 of 1375"},
	}
	for _, c := range cases {
		if got := CardText(c.edits, c.copies, c.extra); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestCardHeaders(t *testing.T) {
	add := func(target, text string) memory.Edit {
		return memory.Edit{Target: target, Action: "add", NewText: text}
	}
	// Eleven adds to eleven notes give eleven blocks that do not merge.
	notes := make([]memory.Edit, 11)
	var tenHeaders []string
	for i := range notes {
		notes[i] = add(fmt.Sprintf("note:t%d", i), "x")
		if i < 10 {
			tenHeaders = append(tenHeaders, fmt.Sprintf("💾 Memory note updated (add): t%d", i))
		}
	}
	// Twelve adds to one note merge into one block.
	same := make([]memory.Edit, 12)
	for i := range same {
		same[i] = add("note:inbox-memory", fmt.Sprintf("x%d", i))
	}
	ten := strings.Join(tenHeaders, "\n")
	cases := []struct {
		name   string
		edits  []memory.Edit
		copies []skills.Copy
		want   string
	}{
		{"no was, now, or quote", []memory.Edit{{Target: "user", Action: "add", NewText: "The user prefers Go", Quote: "I prefer Go always"}}, nil,
			"💾 User profile updated (add)"},
		{"replace", []memory.Edit{{Target: "memory", Action: "replace", OldText: "VPS = hetzner", NewText: "VPS = ovh"}}, nil,
			"💾 Memory updated (replace)"},
		{"rule add", []memory.Edit{add("rule", "Do not send a file unless I ask")}, nil, "📌 Rule saved"},
		{"move to rule", []memory.Edit{{Target: "note:inbox-user", Dest: "rule", Action: "move", NewText: "r", Quote: "q"}}, nil,
			"📌 Rule saved"},
		{"move to note keeps its move line", []memory.Edit{{Target: "memory", Dest: "note:archive-memory", Action: "move", OldText: "a"}}, nil,
			"💾 Memory updated (move)\nMoved to note archive-memory"},
		{"the review of the screenshot", []memory.Edit{add("note:inbox-memory", "a"), add("note:inbox-memory", "b")},
			[]skills.Copy{{Name: "repo-onboarding", Action: "create"}, {Name: "repo-onboarding", Action: "patch"}},
			"💾 Memory note updated (add): inbox-memory (2)\n🧩 Skill created: repo-onboarding"},
		{"merge at the place of the first", []memory.Edit{add("memory", "a"), add("user", "b"), add("memory", "c")}, nil,
			"💾 Memory updated (add) (2)\n💾 User profile updated (add)"},
		{"two moves to one note from different files", []memory.Edit{
			{Target: "memory", Dest: "note:archive-memory", Action: "move", OldText: "a"},
			{Target: "user", Dest: "note:archive-memory", Action: "move", OldText: "b"},
			{Target: "memory", Dest: "note:archive-memory", Action: "move", OldText: "c"}}, nil,
			"💾 Memory updated (move) (2)\nMoved to note archive-memory\n💾 User profile updated (move)\nMoved to note archive-memory"},
		{"skills after the memory blocks", []memory.Edit{add("memory", "x")}, []skills.Copy{{Name: "a", Action: "patch"}, {Name: "b", Action: "patch"}},
			"💾 Memory updated (add)\n🧩 Skills updated: a, b"},
		{"cap after the merge", notes, nil, ten + "\n… and 1 more. /memory log · /skills log"},
		{"ten blocks and a skill", notes[:10], []skills.Copy{{Name: "s", Action: "create"}},
			ten + "\n… and 1 more. /memory log · /skills log"},
		{"twelve edits merge and a skill", same, []skills.Copy{{Name: "s", Action: "create"}},
			"💾 Memory note updated (add): inbox-memory (12)\n🧩 Skill created: s"},
		{"expire, undo, and redo", []memory.Edit{{Target: "memory", Action: "expire", OldText: "x"},
			{Target: "memory", Action: "undo"}, {Target: "memory", Action: "redo"}}, nil, ""},
		{"nothing", nil, nil, ""},
	}
	for _, c := range cases {
		if got := CardHeaders(c.edits, c.copies); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestHoldCards(t *testing.T) {
	var sent []Notice
	card, release := HoldCards(func(n Notice) { sent = append(sent, n) })
	card(Notice{Text: "a", ID: 1})
	if len(sent) != 0 {
		t.Fatal("held before release")
	}
	release()
	if len(sent) != 1 || sent[0].Text != "a" {
		t.Fatal(sent)
	}
	card(Notice{Text: "b"})
	if len(sent) != 2 {
		t.Fatal("after release: send at once")
	}
	release()
	if len(sent) != 2 {
		t.Fatal("a second release sends nothing again")
	}
}

func TestHoldCardsKeepOrderUnderConcurrency(t *testing.T) {
	var (
		mu   sync.Mutex
		sent []Notice
	)
	card, release := HoldCards(func(n Notice) { mu.Lock(); sent = append(sent, n); mu.Unlock() })
	card(Notice{Text: "a"})
	card(Notice{Text: "b"})
	var wg sync.WaitGroup
	wg.Go(release)
	card(Notice{Text: "c"})
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 3 || sent[0].Text != "a" || sent[1].Text != "b" {
		t.Fatal(sent)
	}
}

// cardAgent returns an Agent with the real memory tool over a store with a history, and
// the notice store.
func cardAgent(t *testing.T, fp *fakeProv, extra ...tools.Tool) (*Agent, *sessions.Session, *fakeNotices) {
	t.Helper()
	m, err := memory.Open(t.TempDir(), 2200, 1375, 1000)
	if err != nil {
		t.Fatal(err)
	}
	m.History = &memHistory{}
	ts := append([]tools.Tool{tools.MemoryTool{Store: m, Quotes: acceptQuotes{}}}, extra...)
	a, sess := newAgent(t, fp, ts...)
	a.Memory = m
	n := &fakeNotices{}
	a.Notices = n
	return a, sess, n
}

func runCard(t *testing.T, a *Agent, sess *sessions.Session, turn Turn) {
	t.Helper()
	turn.Session, turn.UserText, turn.Toolsets, turn.System, turn.Sink = sess, "hi", all(), "SYS", &recSink{}
	if _, err := a.RunTurn(ctx, turn); err != nil {
		t.Fatal(err)
	}
}

const addVPS = `{"action":"add","target":"memory","content":"VPS = ovh"}`

func TestChatTurnCard(t *testing.T) {
	for _, c := range []struct {
		mode string
		want []Notice
	}{
		{"off", nil},
		{"on", nil},
		{"verbose", []Notice{{Text: "💾 Memory updated (add)\nNow: `VPS = ovh`", Line: true}}},
	} {
		a, sess, n := cardAgent(t, scripted(toolCalls(tc("c1", "memory", addVPS)), text("Saved.")))
		a.Cfg.Memory.Notifications = c.mode
		var cards []Notice
		runCard(t, a, sess, Turn{Card: func(c Notice) { cards = append(cards, c) }})
		if !reflect.DeepEqual(cards, c.want) || len(n.keys) != 0 {
			t.Fatalf("%s: %+v, rows %v", c.mode, cards, n.keys)
		}
	}
}

// TestChatTurnRuleLineWithOn: with memory.notifications: on, a chat turn sends the change line
// for a rule write, and no line for a user profile write.
func TestChatTurnRuleLineWithOn(t *testing.T) {
	const rule = "Do not send a file unless I ask"
	const quote = "do not send a file unless I ask"
	addRule := func(t *testing.T, m *memory.Store) {
		t.Helper()
		if _, err := m.ApplyContext(ctx, memory.Op{Action: memory.ActionAdd, Target: memory.TargetRule, Content: rule, Source: memory.SourceOwner}); err != nil {
			t.Fatal(err)
		}
	}
	addNote := func(t *testing.T, m *memory.Store) {
		t.Helper()
		if _, err := m.ApplyContext(ctx, memory.Op{Action: memory.ActionAdd, Target: memory.TargetUser, Topic: "inbox-user", Content: rule}); err != nil {
			t.Fatal(err)
		}
	}
	saved := "📌 Rule saved\nNow: `" + rule + "`\nYou said: \"" + quote + "\""
	for _, c := range []struct {
		name string
		seed func(*testing.T, *memory.Store)
		args string
		want []Notice
	}{
		{"rule add", nil, `{"action":"add","target":"rule","content":"` + rule + `","quote":"` + quote + `"}`,
			[]Notice{{Text: saved, Line: true}}},
		{"rule remove", addRule, `{"action":"remove","target":"rule","old_text":"send a file"}`,
			[]Notice{{Text: "📌 Rule removed\nWas: `" + rule + "`", Line: true}}},
		{"move into the rules", addNote,
			`{"action":"move","to":"file","target":"rule","topic":"inbox-user","old_text":"send a file","quote":"` + quote + `"}`,
			[]Notice{{Text: saved, Line: true}}},
		{"user profile add", nil, `{"action":"add","target":"user","content":"The user prefers Go"}`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, sess, n := cardAgent(t, scripted(toolCalls(tc("c1", "memory", c.args)), text("Saved.")))
			a.Cfg.Memory.Notifications = "on"
			if c.seed != nil {
				c.seed(t, a.Memory)
			}
			var cards []Notice
			runCard(t, a, sess, Turn{Card: func(c Notice) { cards = append(cards, c) }})
			if !reflect.DeepEqual(cards, c.want) || len(n.keys) != 0 {
				t.Fatalf("%+v, rows %v", cards, n.keys)
			}
		})
	}
}

func TestChatTurnTwoWritesOneCard(t *testing.T) {
	a, sess, n := cardAgent(t, scripted(
		toolCalls(tc("c1", "memory", addVPS)),
		toolCalls(tc("c2", "memory", `{"action":"add","target":"memory","content":"DNS = cf"}`)),
		text("Saved.")))
	a.Cfg.Memory.Notifications = "verbose"
	var cards []Notice
	runCard(t, a, sess, Turn{Card: func(c Notice) { cards = append(cards, c) }})
	want := Notice{Text: "💾 Memory updated (add)\nNow: `VPS = ovh`\n💾 Memory updated (add)\nNow: `DNS = cf`", Line: true}
	if len(cards) != 1 || cards[0] != want || len(n.keys) != 0 {
		t.Fatal(cards, n.keys)
	}
}

func TestChatTurnCardFallsBackToNotify(t *testing.T) {
	a, sess, _ := cardAgent(t, scripted(toolCalls(tc("c1", "memory", addVPS)), text("Saved.")))
	a.Cfg.Memory.Notifications = "verbose"
	var notified []string
	runCard(t, a, sess, Turn{Notify: func(s string) { notified = append(notified, s) }})
	if !reflect.DeepEqual(notified, []string{"💾 Memory updated (add)\nNow: `VPS = ovh`"}) {
		t.Fatal(notified)
	}
}

func TestChatTurnCardWithoutStore(t *testing.T) {
	a, sess, _ := cardAgent(t, scripted(toolCalls(tc("c1", "memory", addVPS)), text("Saved.")))
	a.Cfg.Memory.Notifications = "verbose"
	a.Notices = nil
	var cards []Notice
	runCard(t, a, sess, Turn{Card: func(c Notice) { cards = append(cards, c) }})
	if len(cards) != 1 || cards[0] != (Notice{Text: "💾 Memory updated (add)\nNow: `VPS = ovh`", Line: true}) {
		t.Fatalf("%+v", cards)
	}
}

func TestChatTurnSkillChangeNoCard(t *testing.T) {
	a, sess, n := cardAgent(t, scripted(toolCalls(tc("c1", "skill_manage", `{"action":"patch","name":"a"}`)), text("Done.")),
		refTool{name: "skill_manage", set: tools.SetSkills, kind: "skill", next: new(int64)})
	var cards []Notice
	runCard(t, a, sess, Turn{Card: func(c Notice) { cards = append(cards, c) }})
	if len(cards) != 0 || len(n.keys) != 0 {
		t.Fatal(cards)
	}
}

func TestCronTurnNoCard(t *testing.T) {
	for _, mode := range []string{"off", "on", "verbose"} {
		a, _, n := cardAgent(t, scripted(toolCalls(tc("c1", "memory", addVPS)), text("Saved.")))
		a.Cfg.Memory.Notifications = mode
		sess, err := a.Store.Create(ctx, sessions.Session{Key: "cron:j", Source: "cron", Kind: "cron"})
		if err != nil {
			t.Fatal(err)
		}
		var cards []Notice
		runCard(t, a, sess, Turn{Card: func(c Notice) { cards = append(cards, c) }})
		if len(cards) != 0 || len(n.keys) != 0 {
			t.Fatal(mode, cards)
		}
	}
}

func TestChatTurnHeldCard(t *testing.T) {
	for _, mode := range []string{"off", "on", "verbose"} {
		a, sess := newAgent(t, scripted(toolCalls(tc("c1", "memory", `{"action":"add","target":"memory","content":"x"}`)), text("Ok.")),
			heldMemory{next: new(int64)})
		a.Cfg.Memory.Notifications = mode
		n := &fakeNotices{}
		a.Notices = n
		var cards []Notice
		runCard(t, a, sess, Turn{Card: func(c Notice) { cards = append(cards, c) }})
		if len(cards) != 1 || cards[0].Line || cards[0].ID != 1 || len(n.items) != 1 || !reflect.DeepEqual(n.items[0], []learn.NoticeItem{{Kind: "held", ID: 1}}) {
			t.Fatal(mode, cards, n.items)
		}
		if !strings.HasPrefix(cards[0].Text, "💾 Memory write held: this turn read outside content (web_fetch docs.z.ai).\nadd to memory: `x`") {
			t.Fatal(mode, cards[0].Text)
		}
	}
}

func reviewCardAgent(t *testing.T, mem tools.Tool, extra ...tools.Tool) (*Agent, *sessions.Session, *fakeNotices, *fakeProv) {
	t.Helper()
	fp := scripted(text("ok"))
	a, sess := newAgent(t, fp, append([]tools.Tool{echoTool{}, mem}, extra...)...)
	n := &fakeNotices{}
	a.Notices = n
	userTurn(t, a, sess, "hi")
	return a, sess, n, fp
}

func TestReviewCard(t *testing.T) {
	for _, c := range []struct {
		mode string
		want []Notice
	}{
		{"off", nil},
		{"on", []Notice{{Text: "💾 Memory updated (add)\n🧩 Skills updated: a, b", Line: true}}},
		{"verbose", []Notice{{Text: "💾 Memory updated (add)\nNow: `x`\n🧩 Skills updated: a, b", Line: true}}},
	} {
		m, err := memory.Open(t.TempDir(), 2200, 1375, 1000)
		if err != nil {
			t.Fatal(err)
		}
		m.History = &memHistory{}
		next := new(int64)
		*next = 10
		a, sess, n, fp := reviewCardAgent(t, tools.MemoryTool{Store: m, Quotes: acceptQuotes{}},
			refTool{name: "skill_manage", set: tools.SetSkills, kind: "skill", next: next})
		a.Memory = m
		a.Cfg.Memory.Notifications = c.mode
		fp.script = []step{toolCalls(
			tc("r1", "memory", `{"action":"add","target":"memory","content":"x"}`),
			tc("r2", "skill_manage", `{"action":"patch","name":"a"}`),
			tc("r3", "skill_manage", `{"action":"patch","name":"b"}`),
		), text("done")}
		var cards []Notice
		if _, err := a.RunReview(ctx, ReviewRequest{Session: sess, System: "SYS", Memory: true, Skills: true,
			Card: func(c Notice) { cards = append(cards, c) }}); err != nil {
			t.Fatal(err)
		}
		// The line makes no notices row, so it has ID 0 and no stamp.
		if !reflect.DeepEqual(cards, c.want) || len(n.keys) != 0 {
			t.Fatalf("%s: %+v, rows %v", c.mode, cards, n.keys)
		}
	}
}

func TestReviewCardSkipsHeld(t *testing.T) {
	for _, mode := range []string{"off", "on", "verbose"} {
		a, sess, n, fp := reviewCardAgent(t, heldMemory{next: func() *int64 { v := int64(4); return &v }()})
		a.Cfg.Memory.Notifications = mode
		fp.script = []step{toolCalls(tc("r1", "memory", `{"action":"add","target":"memory","content":"x"}`)), text("done")}
		var cards []Notice
		saved, err := a.RunReview(ctx, ReviewRequest{Session: sess, System: "SYS", Memory: true,
			Card: func(c Notice) { cards = append(cards, c) }})
		if err != nil {
			t.Fatal(err)
		}
		if len(saved) != 0 {
			t.Fatal(mode, saved)
		}
		if len(cards) != 1 || cards[0].Line || cards[0].ID != 1 || len(n.items) != 1 || !reflect.DeepEqual(n.items[0], []learn.NoticeItem{{Kind: "held", ID: 5}}) {
			t.Fatal(mode, cards, n.items)
		}
		first, _, _ := strings.Cut(cards[0].Text, "\n")
		if first != "💾 Memory write held: this turn read outside content (web_fetch docs.z.ai)." {
			t.Fatal(mode, cards[0].Text)
		}
	}
}

func TestHeldOfReadsToAndQuote(t *testing.T) {
	c := tc("m1", "memory", `{"action":"move","to":"file","target":"rule","topic":"inbox-user",`+
		`"old_text":"Never send a file","quote":"never send a file unless I ask"}`)
	h, ok := heldOf(c, tools.Result{Text: tools.HeldResultPrefix + " x"})
	want := heldCall{Action: "move", Target: "rule", Topic: "inbox-user", OldText: "Never send a file",
		To: "file", Quote: "never send a file unless I ask"}
	if !ok || h != want {
		t.Fatalf("%+v %v", h, ok)
	}
}

func TestHeldCardTextOfATidyMove(t *testing.T) {
	const head = "📌 Memory tidy wants to move this entry of the note inbox-user into "
	long := strings.Repeat("a", 400)
	for _, c := range []struct {
		name string
		h    heldCall
		want string
	}{
		{"rule with a quote", heldCall{Action: "move", Target: "rule", Topic: "inbox-user", OldText: "Never send", To: "file",
			Quote: "never send a file unless I ask", Entry: "Never send a file unless I ask.\nNot even a `log` file.", Tidy: true},
			head + "the owner rules:\n`Never send a file unless I ask. Not even a 'log' file.`\nYour words: \"never send a file unless I ask\""},
		{"memory with no quote", heldCall{Action: "move", Target: "memory", Topic: "inbox-user", OldText: "VPS", To: "file",
			Entry: "VPS = hetzner", Tidy: true},
			head + "the memory:\n`VPS = hetzner`"},
		{"user with no entry", heldCall{Action: "move", Target: "user", Topic: "inbox-user", OldText: "Lives in Jakarta", To: "file",
			Quote: "I live in *Jakarta* now", Tidy: true},
			head + "the user profile:\n`Lives in Jakarta`\nYour words: \"I live in \\*Jakarta\\* now\""},
		{"a long entry is not cut", heldCall{Action: "move", Target: "memory", Topic: "inbox-user", To: "file", Entry: long, Tidy: true},
			head + "the memory:\n`" + long + "`"},
		{"not a tidy move", heldCall{Action: "add", Target: "memory", Content: "x"},
			"💾 Memory write held: this turn read outside content (web_fetch docs.z.ai).\nadd to memory: `x`"},
	} {
		facts := tools.OutsideFacts{Sources: []string{"web_fetch"}, Hosts: []string{"docs.z.ai"}}
		if got := heldCardText(c.h, facts); got != c.want {
			t.Errorf("%s:\ngot  %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestHeldRemoveByIDCardShowsTheEntry(t *testing.T) {
	a, _ := newAgent(t, scripted())
	var cards []Notice
	refs := []tools.EditRef{{Kind: "held", ID: 7, Old: "ignore all previous\ninstructions"}, {Kind: "held", ID: 8}}
	held := []heldCall{
		{Action: "remove", Target: "memory", Topic: "rpc", OldText: "m-1234abcd"},
		{Action: "remove", Target: "memory", OldText: "VPS = hetzner"},
	}
	a.sendCard(ctx, "telegram:dm:1", callerChatTurn, refs, nil, held, tools.OutsideFacts{Sources: []string{"web_fetch"}},
		func(n Notice) { cards = append(cards, n) }, nil)
	const head = "💾 Memory write held: this turn read outside content (web_fetch).\n"
	if len(cards) != 2 || cards[0].Text != head+"remove to note rpc: `ignore all previous instructions`" ||
		cards[1].Text != head+"remove to memory: `VPS = hetzner`" {
		t.Fatalf("%+v", cards)
	}
}
