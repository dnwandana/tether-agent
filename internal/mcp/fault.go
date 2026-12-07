package mcp

import (
	"context"
	"errors"
	"io"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// fault is the class of a failed call.
type fault int

const (
	faultNone    fault = iota
	faultNotRun        // the call did not reach the server; a new connection can help
	faultBroken        // the connection broke after the write; the call may have run
	faultTimeout       // the call timed out; the call may have run
	faultOther         // a JSON-RPC error or a tool error; the model gets the text
)

// codeRejected is the JSON-RPC code of the "rejected by transport" error. The streamable
// HTTP client wraps each failed HTTP request in it, so the cause below it decides the fault.
const codeRejected = -32005

// callFault classifies a call error. It checks the error chain first. The text decides
// only for an error with no known cause in the chain, and only for the request prefix
// "mcp <server>: call <tool>". An error result of the tool has no "call", so a tool error
// never starts a second call.
//
// Only a closed connection or a broken pipe proves that the request was not written. A lost
// session or a refused reconnect can also end a call that the server already got, because
// the streamable HTTP client ends each pending call with the error of the connection. Thus
// such an error is faultNotRun only for a read call. For other classes, it is faultBroken.
func callFault(server, tool string, class Class, err error) fault {
	lost := faultNotRun
	if class != ClassRead {
		lost = faultBroken
	}
	var rpc *jsonrpc.Error
	switch {
	case errors.Is(err, sdk.ErrConnectionClosed), errors.Is(err, syscall.EPIPE):
		return faultNotRun
	case errors.Is(err, sdk.ErrSessionMissing), errors.Is(err, syscall.ECONNREFUSED):
		return lost
	case errors.As(err, &rpc) && rpc.Code != codeRejected:
		if rpc.Code == -32003 || rpc.Code == -32004 {
			return faultNotRun
		}
		return faultOther
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return faultBroken
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return faultTimeout
	}
	prefix := "mcp " + server + ": call " + tool
	msg, ok := strings.CutPrefix(err.Error(), prefix)
	if !ok {
		return faultOther
	}
	msg = strings.ToLower(msg)
	has := func(list ...string) bool {
		for _, s := range list {
			if strings.Contains(msg, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("connection closed", "client is closing", "server is closing", "broken pipe"):
		return faultNotRun
	case has("session not found", "connection refused"):
		return lost
	case has("connection reset", "eof"):
		return faultBroken
	case has("timed out"):
		return faultTimeout
	}
	return faultOther
}
