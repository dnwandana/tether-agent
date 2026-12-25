package security

import (
	"fmt"
	"slices"
	"sync"
	"testing"
)

// A chat session and its child share one root.
func TestAutoRootAndChild(t *testing.T) {
	chat := ApprovalRequest{SessionID: "chat1", Kind: "chat"}
	child := ApprovalRequest{SessionID: "child9", RootSessionID: "chat1", Kind: "subagent"}
	if autoRoot(chat) != "chat1" || autoRoot(child) != "chat1" {
		t.Fatal(autoRoot(chat), autoRoot(child))
	}
	if childRequest(chat) || !childRequest(child) || childRequest(ApprovalRequest{Kind: "cron"}) {
		t.Fatal("childRequest is true only for the kind subagent")
	}
	if autoBlocksInRow != 3 || autoBlocksTotal != 10 {
		t.Fatal(autoBlocksInRow, autoBlocksTotal)
	}
	var s autoStates
	s.addBlock(autoRoot(child), 0, "h1", "rm -rf a", "deletes a")
	if reason, ok := s.repeat(autoRoot(chat), "h1"); !ok || reason != "deletes a" {
		t.Fatal("the chat session must see the block of its child:", reason, ok)
	}
	if _, ok := s.repeat("chat2", "h1"); ok || len(s.previews("chat2")) != 0 || s.atLimit("chat2") {
		t.Fatal("two root sessions must not share the state")
	}
}

func block(s *autoStates, root string, n int) {
	for i := range n {
		s.addBlock(root, s.ownerSeen(root), fmt.Sprintf("h%d", i), fmt.Sprintf("cmd %d", i), fmt.Sprintf("reason %d", i))
	}
}

func TestAutoStateLimits(t *testing.T) {
	var s autoStates
	if s.atLimit("r") || s.latched("r") {
		t.Fatal("an empty state is not at the limit")
	}
	block(&s, "r", 2)
	if s.atLimit("r") {
		t.Fatal("2 blocks in a row are under the limit")
	}
	block(&s, "r", 1)
	if !s.atLimit("r") {
		t.Fatal("3 blocks in a row are the limit")
	}
	s.allowed("r", 0)
	if s.atLimit("r") {
		t.Fatal("an allow sets the blocks in a row to 0")
	}
	// 3 blocks are in the total. 6 more with an allow after each one give 9.
	for range 6 {
		block(&s, "r", 1)
		s.allowed("r", 0)
	}
	if s.atLimit("r") {
		t.Fatal("9 blocks in total are under the limit")
	}
	block(&s, "r", 1)
	s.allowed("r", 0)
	if !s.atLimit("r") {
		t.Fatal("10 blocks in total are the limit, also after an allow")
	}
}

// Two owner messages with the same text have two ids, so the counters reset two times.
func TestAutoStateOwnerReset(t *testing.T) {
	var s autoStates
	s.owner("r", 5) // "ok"
	block(&s, "r", 3)
	s.deny("r", 5)
	if !s.atLimit("r") || !s.latched("r") {
		t.Fatal("3 blocks and a denied card")
	}
	s.owner("r", 5)
	s.owner("r", 4)
	s.owner("r", 0)
	if !s.atLimit("r") || !s.latched("r") {
		t.Fatal("an equal id, a lower id, and the id 0 change nothing")
	}
	s.owner("r", 6) // "ok" again
	if s.atLimit("r") || s.latched("r") {
		t.Fatal("a new owner message resets the counters and the latch")
	}
	block(&s, "r", 3)
	if !s.atLimit("r") {
		t.Fatal("3 blocks after the reset")
	}
	s.owner("r", 7)
	if s.atLimit("r") {
		t.Fatal("the second reset")
	}
}

func TestAutoStateRepeatAndPreviews(t *testing.T) {
	var s autoStates
	s.owner("r", 1)
	s.addBlock("r", 1, "h1", "rm -rf a", "deletes a")
	if reason, ok := s.repeat("r", "h1"); !ok || reason != "deletes a" {
		t.Fatal(reason, ok)
	}
	if _, ok := s.repeat("r", "h2"); ok {
		t.Fatal("another hash is not a repeat")
	}
	if got := s.previews("r"); !slices.Equal(got, []string{"rm -rf a"}) {
		t.Fatal(got)
	}
	if got := s.previews("r"); !slices.Equal(got, []string{"rm -rf a"}) {
		t.Fatal("a read with no new owner message keeps the actions:", got)
	}
	s.owner("r", 2)
	if _, ok := s.repeat("r", "h1"); ok {
		t.Fatal("a new owner message ends the repeat")
	}
	for range 2 {
		if got := s.previews("r"); !slices.Equal(got, []string{"rm -rf a"}) {
			t.Fatal("each check until the next owner message sees the blocked actions:", got)
		}
	}
	// A block after the owner message comes after the older action. Only the new one is a repeat.
	s.addBlock("r", 2, "h3", "rm -rf c", "deletes c")
	if got := s.previews("r"); !slices.Equal(got, []string{"rm -rf a", "rm -rf c"}) {
		t.Fatal(got)
	}
	if _, ok := s.repeat("r", "h1"); ok {
		t.Fatal("h1 is old")
	}
	if reason, ok := s.repeat("r", "h3"); !ok || reason != "deletes c" {
		t.Fatal(reason, ok)
	}
	s.owner("r", 3)
	if got := s.previews("r"); !slices.Equal(got, []string{"rm -rf c"}) {
		t.Fatal("the actions of the first period go after the second owner message:", got)
	}
	s.owner("r", 4)
	if got := s.previews("r"); len(got) != 0 {
		t.Fatal("a period with no block leaves no action:", got)
	}
}

// The input of a check holds at most 10 actions of the two periods. The oldest goes first.
func TestAutoStatePreviewsMax(t *testing.T) {
	var s autoStates
	block(&s, "r", 10)
	s.owner("r", 1)
	s.addBlock("r", 1, "n1", "new 1", "r")
	s.addBlock("r", 1, "h5", "cmd 5", "r")
	got := s.previews("r")
	if len(got) != 10 || got[0] != "cmd 1" || got[8] != "new 1" || got[9] != "cmd 5" {
		t.Fatal(got)
	}
}

// A block, an allow, a denied card, and a notice for an older owner message change no state.
func TestAutoStateLateCalls(t *testing.T) {
	var s autoStates
	s.owner("r", 5)
	block(&s, "r", 3)
	s.addBlock("r", 4, "late", "rm -rf late", "late")
	s.allowed("r", 4)
	s.deny("r", 4)
	if _, ok := s.repeat("r", "late"); ok || len(s.previews("r")) != 3 || !s.atLimit("r") || s.latched("r") {
		t.Fatalf("%+v", s.m["r"])
	}
	for range 5 {
		if send, last := s.notice("r", 4, false); !send || last {
			t.Fatal("a late block still shows its notice")
		}
	}
	if send, last := s.notice("r", 5, false); !send || last {
		t.Fatal("a late notice does not count")
	}
}

// The state keeps at most 10 blocked actions. The oldest goes first.
func TestAutoStateBlockedMax(t *testing.T) {
	var s autoStates
	block(&s, "r", 12)
	got := s.previews("r")
	if len(got) != 10 || got[0] != "cmd 2" || got[9] != "cmd 11" {
		t.Fatal(got)
	}
	if _, ok := s.repeat("r", "h0"); ok {
		t.Fatal("the oldest action is gone")
	}
	if reason, ok := s.repeat("r", "h11"); !ok || reason != "reason 11" {
		t.Fatal(reason, ok)
	}
	// The same hash again replaces the stored action.
	s.addBlock("r", 0, "h11", "cmd 11", "a new reason")
	if got := s.previews("r"); len(got) != 10 {
		t.Fatal(got)
	}
	if reason, _ := s.repeat("r", "h11"); reason != "a new reason" {
		t.Fatal(reason)
	}
}

func TestAutoStateNotice(t *testing.T) {
	type r struct{ send, last bool }
	call := func(s *autoStates, noAnswer bool) r {
		send, last := s.notice("r", s.ownerSeen("r"), noAnswer)
		return r{send, last}
	}
	var s autoStates
	s.owner("r", 1)
	for i, want := range []r{{true, false}, {true, false}, {true, true}, {false, false}, {false, false}} {
		if got := call(&s, false); got != want {
			t.Fatalf("notice %d: %+v", i+1, got)
		}
	}
	s.owner("r", 2)
	if got := call(&s, false); got != (r{true, false}) {
		t.Fatal("a new owner message permits 3 more notices:", got)
	}
	// A block with no answer sends a notice only the first time for a root session.
	var n autoStates
	n.owner("r", 1)
	if got := call(&n, true); got != (r{true, false}) {
		t.Fatal(got)
	}
	if got := call(&n, true); got != (r{false, false}) {
		t.Fatal("the second no answer notice:", got)
	}
	if got := call(&n, false); got != (r{true, false}) {
		t.Fatal("the no answer notice is one of the 3:", got)
	}
	if got := call(&n, false); got != (r{true, true}) {
		t.Fatal(got)
	}
	n.owner("r", 2)
	if got := call(&n, true); got != (r{false, false}) {
		t.Fatal("a new owner message permits no second no answer notice:", got)
	}
	if got := call(&n, false); got != (r{true, false}) {
		t.Fatal(got)
	}
}

// ResetSession of the root session deletes the state.
func TestAutoStateDrop(t *testing.T) {
	g := &Gate{}
	g.auto.owner("s1", 4)
	block(&g.auto, "s1", 3)
	g.auto.deny("s1", 4)
	g.auto.notice("s1", 4, true)
	block(&g.auto, "s2", 1)
	g.ResetSession("s1")
	if g.auto.atLimit("s1") || g.auto.latched("s1") || len(g.auto.previews("s1")) != 0 {
		t.Fatal("the state of s1 must be gone")
	}
	if _, ok := g.auto.repeat("s1", "h0"); ok {
		t.Fatal("the blocked actions of s1 must be gone")
	}
	if send, _ := g.auto.notice("s1", 4, true); !send {
		t.Fatal("a new state can send the no answer notice again")
	}
	if got := g.auto.previews("s2"); len(got) != 1 {
		t.Fatal("the state of s2 must stay:", got)
	}
}

// Five requests use one root session at the same time. Run this test with the race detector.
func TestAutoStateRace(t *testing.T) {
	var s autoStates
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			for j := range 200 {
				h := fmt.Sprintf("h%d-%d", i, j)
				s.owner("r", int64(j))
				s.repeat("r", h)
				s.atLimit("r")
				s.latched("r")
				s.previews("r")
				s.addBlock("r", int64(j), h, "cmd", "reason")
				s.notice("r", int64(j), j%2 == 0)
				s.allowed("r", int64(j))
				if j%50 == 49 {
					s.deny("r", int64(j))
					s.drop("r")
				}
			}
		})
	}
	wg.Wait()
	if got := s.previews("r"); len(got) > 10 {
		t.Fatal(len(got))
	}
}
