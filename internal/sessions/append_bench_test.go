package sessions

import (
	"context"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
)

// newAppendBench opens a durable DB and creates one session. It returns the store and the
// session id.
func newAppendBench(tb testing.TB) (*Store, string) {
	tb.Helper()
	d := dbtest.Open(tb, dbtest.Durable())
	s := New(d)
	sess, err := s.Create(context.Background(), Session{Key: "bench:append", Source: "cli"})
	if err != nil {
		tb.Fatal(err)
	}
	return s, sess.ID
}

func TestAppendBenchFixture(t *testing.T) {
	s, id := newAppendBench(t)
	if _, err := s.Append(context.Background(), id, provider.Message{Role: provider.RoleAssistant, Content: "ok"},
		MessageMeta{Model: "test-model", Provider: "primary", CostUSD: 0.001}); err != nil {
		t.Fatal(err)
	}
	var sync int
	if err := s.db.QueryRow("PRAGMA synchronous").Scan(&sync); err != nil || sync != 2 {
		t.Fatalf("the append benchmark needs synchronous FULL (2), got %d: %v", sync, err)
	}
}

// BenchmarkAppend writes one message with the production pragmas on a disk that is not tmpfs.
func BenchmarkAppend(b *testing.B) {
	ctx := context.Background()
	cases := []struct {
		name string
		msg  provider.Message
		meta MessageMeta
	}{
		{"tool", provider.Message{Role: provider.RoleTool, Content: strings.Repeat("x", 4096),
			ToolCallID: "call-1", ToolName: "terminal"}, MessageMeta{}},
		{"assistant", provider.Message{Role: provider.RoleAssistant, Content: "ok"},
			MessageMeta{Model: "test-model", Provider: "primary", CostUSD: 0.001}},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			s, id := newAppendBench(b)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := s.Append(ctx, id, c.msg, c.meta); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
