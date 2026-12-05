package dashboard

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/gateway"
)

// TestCommandRouteRefreshAfterSlowCommand checks that the dashboard reads the session again
// after a slow command ends, not when Submit returns.
func TestCommandRouteRefreshAfterSlowCommand(t *testing.T) {
	gate := make(chan struct{})
	gateway.Register(gateway.Command{Name: "dashslowrename", Slow: func(string) bool { return true },
		Run: func(ctx context.Context, c *gateway.CommandCtx, _ string) error {
			<-gate
			return c.Deps.Store.Rename(ctx, c.Session.ID, "after the slow command")
		}})
	t.Cleanup(func() { gateway.Unregister("dashslowrename") })
	old := firstReplyWait
	firstReplyWait = 50 * time.Millisecond
	t.Cleanup(func() { firstReplyWait = old })
	h := newCmdHarness(t, &cmdProv{})
	ev := cmdEvents(t, h.ch.Hub())
	if code, got := h.post(t, "/api/command", `{"text": "/dashslowrename"}`); code != http.StatusAccepted {
		close(gate)
		t.Fatal(code, got)
	}
	close(gate)
	cmdEvent(t, ev, "session", "after the slow command")
}
