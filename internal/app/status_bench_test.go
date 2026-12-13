package app

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// newStatusBench builds an App with only the parts that dashboardStatus reads. It makes no
// network call.
func newStatusBench(tb testing.TB) *App {
	tb.Helper()
	d := dbtest.Open(tb, dbtest.Seeded())
	log := slog.New(slog.DiscardHandler)
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{
		"primary": {Format: "openai", Model: "test-model", BaseURL: "http://127.0.0.1:1"},
	}
	set, err := provider.FromConfig(&cfg, http.DefaultClient, log)
	if err != nil {
		tb.Fatal(err)
	}
	store := sessions.New(d)
	return &App{
		Cfg:   &cfg,
		DB:    d,
		Store: store,
		Agent: &agent.Agent{Chains: set, Cfg: &cfg, Store: store, DB: d, Log: log},
		Gate:  security.NewGate(cfg.Approvals, d),
		Log:   log,
	}
}

func TestStatusBenchFixture(t *testing.T) {
	a := newStatusBench(t)
	st := a.dashboardStatus(context.Background())
	if st.Entry != "primary" || st.Model != "test-model" || st.Mode != security.ModeFull || !st.ModeDefault {
		t.Fatalf("%+v", st)
	}
	// The template of the day ends at its build time. Near the end of that UTC day, the
	// 24-hour window can hold no seeded assistant row, so the spend check needs one.
	var newest int64
	if err := a.DB.QueryRow(`SELECT COALESCE(MAX(timestamp), 0) FROM messages WHERE role = 'assistant'`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if time.Since(time.UnixMilli(newest)) < 23*time.Hour && st.Spend24h <= 0 {
		t.Fatalf("the seed has no spend in the last 24 hours: %+v", st)
	}
}

// BenchmarkDashboardStatus reads the status bar of the dashboard on the seeded DB.
func BenchmarkDashboardStatus(b *testing.B) {
	a := newStatusBench(b)
	ctx := context.Background()
	for b.Loop() {
		_ = a.dashboardStatus(ctx)
	}
}
