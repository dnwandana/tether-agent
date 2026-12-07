package gateway

import (
	"reflect"
	"sync"
	"testing"
)

// stubHandle is an AckHandle that records its Close calls.
type stubHandle struct {
	id     int
	mu     sync.Mutex
	closes []string
}

func (h *stubHandle) MsgID() int { return h.id }

func (h *stubHandle) Close(text string) <-chan struct{} {
	h.mu.Lock()
	h.closes = append(h.closes, text)
	h.mu.Unlock()
	done := make(chan struct{})
	close(done)
	return done
}

// stubHandleRenderer is a replyRenderer that returns a stubHandle for each sent ack.
type stubHandleRenderer struct {
	replyRenderer
	handles []*stubHandle
}

func (r *stubHandleRenderer) AckReplyHandle(rep Reply) AckHandle {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies = append(r.replies, rep)
	h := &stubHandle{id: 100 + len(r.handles)}
	r.handles = append(r.handles, h)
	return h
}

func TestAckReplyReturnsHandle(t *testing.T) {
	rep := Reply{Text: SteerAck, Buttons: [][]Button{nowButton(3)}}
	hr := &stubHandleRenderer{}
	h := ackReply(hr, rep)
	if h == nil || h.MsgID() != 100 || len(hr.replies) != 1 || !reflect.DeepEqual(hr.replies[0], rep) {
		t.Fatalf("%v %+v", h, hr.replies)
	}
	// A ReplyRenderer gets the reply with its buttons, and no handle comes back.
	rr := &replyRenderer{}
	if h := ackReply(rr, rep); h != nil || len(rr.replies) != 1 || len(rr.acks) != 0 {
		t.Fatalf("%v %+v %q", h, rr.replies, rr.acks)
	}
	// A plain Renderer gets the text only.
	pr := &recRenderer{}
	if h := ackReply(pr, rep); h != nil || !reflect.DeepEqual(pr.acks, []string{SteerAck}) {
		t.Fatalf("%v %q", h, pr.acks)
	}
}
