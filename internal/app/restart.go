package app

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dnwandana/tether-agent/internal/gateway"
)

// StopRequest asks the gateway loop to stop.
type StopRequest struct {
	// Reason is the stop reason: "signal", "reload", or "restart".
	Reason string
	// Key is the session key that sent /restart. That chat gets no stop notice, because
	// the command reply tells it already.
	Key string
}

// RestartNotifyKey is the kv key of the chat that sent /restart. The value is the JSON of
// restartNotify. The next gateway tells that chat that it is back.
const RestartNotifyKey = "gateway.restart_notify"

// restartNotify is the value of RestartNotifyKey.
type restartNotify struct {
	Source   string `json:"source"`
	ChatID   string `json:"chat_id"`
	ThreadID string `json:"thread_id"`
	// At is the time of the request, in Unix ms.
	At int64 `json:"at"`
}

// Restarts returns the channel of the /restart requests. It has a buffer of one request.
func (a *App) Restarts() <-chan StopRequest { return a.restarts }

// MarkStopping marks the start of a stop. It returns true for the first caller only. After
// it, a /restart starts no new stop.
func (a *App) MarkStopping() bool { return a.stopping.CompareAndSwap(false, true) }

// codingTasks returns the agent ids of the running acp_delegate calls. It returns nil with
// no ACP manager.
func (a *App) codingTasks() []string {
	if a.ACP == nil {
		return nil
	}
	return a.ACP.Busy()
}

// requestRestart is the RestartRequest of /restart. It saves the chat of key for the next
// gateway and counts the busy keys. The returned start func sends the stop request.
func (a *App) requestRestart(ctx context.Context, key string, to gateway.Target) (gateway.RestartState, func()) {
	if a.stopping.Load() {
		return gateway.RestartState{Already: true}, nil
	}
	b, err := json.Marshal(restartNotify{Source: to.Source, ChatID: to.ChatID, ThreadID: to.ThreadID, At: time.Now().UnixMilli()})
	if err == nil {
		err = a.DB.KVSet(ctx, RestartNotifyKey, string(b))
	}
	if err != nil {
		a.Log.Warn("gateway: cannot save the chat of /restart, so it gets no message after the restart",
			"key", key, "err", err.Error())
	}
	st := gateway.RestartState{Busy: len(a.Gateway().BusyKeys()), CodingTasks: a.codingTasks()}
	return st, func() {
		// A second /restart at the same time sends nothing.
		if !a.MarkStopping() {
			return
		}
		select {
		case a.restarts <- StopRequest{Reason: "restart", Key: key}:
		default:
		}
	}
}
