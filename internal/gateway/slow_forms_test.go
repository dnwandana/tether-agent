package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/mcp"
	"github.com/dnwandana/tether-agent/internal/provider"
)

func TestSlowCommandForms(t *testing.T) {
	cmds := Commands()
	for _, c := range []struct {
		name, args string
		slow       bool
	}{
		{"compact", "", true},
		{"compact", "now", true},
		{"reload-mcp", "", true},
		{"model", "", false},
		{"model", "providers", false},
		{"model", "clear", false},
		{"model", "primary", true},
		{"model", "primary 2", true},
		{"model", "primary refresh", true},
		{"model", "primary use 3 ab12", true},
		{"model", "primary config", false},
		{"model", "primary:m1", false},
		{"model", "a b c", false},
		{"usage", "", false},
	} {
		cmd := cmds[c.name]
		if got := cmd.Slow != nil && cmd.Slow(c.args); got != c.slow {
			t.Errorf("/%s %q: slow %v, want %v", c.name, c.args, got, c.slow)
		}
	}
	if m := ReloadMCPCommand(&mcp.Manager{}); m.Slow == nil || !m.Slow("") {
		t.Error("ReloadMCPCommand must give a slow command")
	}
}

// TestStopWhileModelListLoads checks that /stop during the list call of /model sets no model
// and sends no reply after the stop reply.
func TestStopWhileModelListLoads(t *testing.T) {
	g, _ := gatewayWithSlowProvider(t, 0)
	asked := make(chan struct{}, 4)
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"},{"id":"m2"},{"id":"m3"}]}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(gate) })
	g.Deps.Cfg.Providers["primary"] = config.Provider{Format: "openai", BaseURL: srv.URL, Model: "m1"}
	g.Deps.Models = provider.NewModelCache(srv.Client())
	f := &recFactory{}
	done := make(chan error, 1)
	submitNow(t, g, inb("A", "/model primary use 3 "+stampOf([]string{"m1", "m2", "m3"})), f, func(err error) { done <- err })
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the model list call did not start")
	}
	submitNow(t, g, inb("A", "/stop"), f, nil)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("/model did not end after /stop")
	}
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	if acks := f.acks(); len(acks) == 0 || acks[len(acks)-1] != StopReply {
		t.Fatalf("no reply may come after the stop reply: %q", acks)
	}
	sess, err := g.Deps.Store.Active(context.Background(), "A")
	if err != nil || sess == nil || sess.ModelOverride != "" {
		t.Fatalf("a stopped /model must set no model: %+v %v", sess, err)
	}
}

// TestStopDoesNotCancelReloadMCP checks that /stop ends the wait of the key but does not
// cancel the reload of the MCP servers.
func TestStopDoesNotCancelReloadMCP(t *testing.T) {
	g, _ := gatewayWithSlowProvider(t, 0)
	asked := make(chan struct{}, 8)
	gate := make(chan struct{})
	var cancelled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asked <- struct{}{}:
		default:
		}
		select {
		case <-gate:
			http.Error(w, "test server", http.StatusInternalServerError)
		case <-r.Context().Done():
			cancelled.Store(true)
		}
	}))
	t.Cleanup(srv.Close)
	m := &mcp.Manager{CacheDir: t.TempDir(), LoadServers: func() (map[string]config.MCPServer, error) {
		s := config.DefaultMCPServer()
		s.Command, s.URL, s.Enabled, s.ConnectTimeoutS, s.MaxDialTries = nil, srv.URL, true, 10, 1
		return map[string]config.MCPServer{"web": s}, nil
	}}
	if err := m.Init(context.Background(), g.Deps.Agent.Tools); err != nil {
		t.Fatal(err)
	}
	Register(ReloadMCPCommand(m))
	t.Cleanup(func() { Register(ReloadMCPCommand(nil)) })
	f := &recFactory{}
	done := make(chan error, 1)
	submitNow(t, g, inb("A", "/reload-mcp"), f, func(err error) { done <- err })
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the reload did not reach the MCP server")
	}
	submitNow(t, g, inb("A", "/stop"), f, nil)
	if !slices.Contains(f.acks(), StopReply) {
		t.Fatalf("the key of /reload-mcp must be busy: %q", f.acks())
	}
	time.Sleep(200 * time.Millisecond)
	close(gate)
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("/reload-mcp did not end")
	}
	if cancelled.Load() {
		t.Fatal("/stop cancelled the reload of the MCP servers")
	}
	if m.Generation() != 1 {
		t.Fatalf("generation %d, want 1", m.Generation())
	}
}
