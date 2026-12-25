package app

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/tools"
)

func TestJoinOwnerWords(t *testing.T) {
	steerID := int64(math.MaxInt64/2 + 1)
	read := func(_ context.Context, root string) ([]string, int64, error) {
		if root == "bad" {
			return nil, 0, errors.New("the database is closed")
		}
		return []string{"w1", "w2"}, 7, nil
	}
	steers := func(id string) ([]string, int64) {
		if id == "s1" {
			return []string{"yes"}, steerID
		}
		return nil, 0
	}
	f := joinOwnerWords(read, steers)
	// The steers come last, and newest is the higher value.
	words, newest, err := f(ctx, "s1")
	if err != nil || !reflect.DeepEqual(words, []string{"w1", "w2", "yes"}) || newest != steerID {
		t.Fatalf("%q %d %v", words, newest, err)
	}
	words, newest, err = f(ctx, "s2")
	if err != nil || !reflect.DeepEqual(words, []string{"w1", "w2"}) || newest != 7 {
		t.Fatalf("%q %d %v", words, newest, err)
	}
	// An error of the reader comes back, with no words and no id.
	words, newest, err = f(ctx, "bad")
	if err == nil || len(words) != 0 || newest != 0 {
		t.Fatalf("%q %d %v", words, newest, err)
	}
	// With no gateway, the function gives no steers.
	words, newest, err = joinOwnerWords(read, nil)(ctx, "s1")
	if err != nil || !reflect.DeepEqual(words, []string{"w1", "w2"}) || newest != 7 {
		t.Fatalf("%q %d %v", words, newest, err)
	}
}

func TestJoinOwnerWordsLimits(t *testing.T) {
	read := func(context.Context, string) ([]string, int64, error) {
		return []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}, 9, nil
	}
	steers := func(string) ([]string, int64) {
		return []string{"s1", "s2", strings.Repeat("é", 2500)}, math.MaxInt64/2 + 3
	}
	words, _, err := joinOwnerWords(read, steers)(ctx, "x")
	if err != nil || len(words) != 10 || words[0] != "c" || words[8] != "s2" {
		t.Fatalf("%q %v", words, err)
	}
	if n := utf8.RuneCountInString(words[9]); n != 2000 {
		t.Fatalf("the last entry has %d characters", n)
	}
}

func TestAutoModeWiring(t *testing.T) {
	a := gatewayApp(t, "", "")
	chk, ok := a.Gate.AutoCheck.(security.ProviderAutoChecker)
	if !ok {
		t.Fatalf("Gate.AutoCheck is %T", a.Gate.AutoCheck)
	}
	wantLimit := time.Duration(a.Cfg.Approvals.SmartTimeoutS) * time.Second
	if chk.Prov == nil || chk.Record == nil || chk.Timeout != wantLimit {
		t.Fatalf("%+v, want the time limit %s", chk, wantLimit)
	}
	if a.Gate.OwnerWords == nil {
		t.Fatal("Gate.OwnerWords is nil")
	}
	// The function works before a turn ran: an unknown session gives no words and no error.
	words, newest, err := a.Gate.OwnerWords(ctx, "no-such-session")
	if err != nil || len(words) != 0 || newest != 0 {
		t.Fatalf("%q %d %v", words, newest, err)
	}
	b := a.Batches
	if b.SpillDir != filepath.Join(a.DataDir, "cache", "spill") ||
		b.SpillDays != a.Cfg.Context.SpillRetentionDays || b.SpillDays != 7 || b.Redact == nil {
		t.Fatalf("SpillDir = %q, SpillDays = %d, Redact nil = %v", b.SpillDir, b.SpillDays, b.Redact == nil)
	}
}

// The reader of the owner words knows the marks of the real skill command text.
func TestOwnerWordsOfARealSkillCommand(t *testing.T) {
	a := newApp(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte("echo"), 0o600); err != nil {
		t.Fatal(err)
	}
	sess, err := a.Store.Create(ctx, sessions.Session{Key: "cli:t", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{"only the test server", ""} {
		text := tools.SkillInvocationText(skills.Skill{Name: "deploy", Dir: dir, RequiredEnv: []string{"K"}}, "Run it.", args, nil)
		if _, err := a.Store.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: text}, sessions.MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	words, _, err := a.Gate.OwnerWords(ctx, sess.ID)
	want := []string{"The owner started the skill deploy.\nonly the test server", "The owner started the skill deploy."}
	if err != nil || !reflect.DeepEqual(words, want) {
		t.Fatalf("words = %q, want %q, err = %v", words, want, err)
	}
}
