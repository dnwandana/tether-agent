package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// firstReplyWait is the longest time that POST /api/command waits for the first reply.
// Tests change it.
var firstReplyWait = 2 * time.Second

const (
	cmdBodyMax      = 64 << 10
	textNotBuiltIn  = "This route takes only a built-in command. Send other text to /api/messages."
	textCardClosed  = "This card is already answered."
	textBulkAnswers = "Bulk answers are deny or once."
	textBadCmdBody  = "The request body is not valid."
)

// CommandRequest is the body of POST /api/command.
type CommandRequest struct {
	Text   string `json:"text"`
	Button int    `json:"button"`
}

// Accepted is the 202 body of POST /api/command when no reply came in time.
type Accepted struct {
	RequestID string `json:"request_id"`
}

// BulkRequest is the body of POST /api/cards/bulk.
type BulkRequest struct {
	Answer string   `json:"answer"`
	IDs    []string `json:"ids"`
}

// BulkResult is the answer of POST /api/cards/bulk.
type BulkResult struct {
	Answered int `json:"answered"`
}

// CardsView is the body of GET /api/cards. A page reads it after a 409.
type CardsView struct {
	Open     []Card         `json:"open"`
	Answered []AnsweredCard `json:"answered"`
}

func init() { registerAPI(CommandRequest{}, Accepted{}, BulkRequest{}, BulkResult{}, CardsView{}) }

type commandAPI struct {
	ch     *Channel
	redact func(string) string
}

// NewCommandAPI returns the command route and the card routes of ch. redact masks the
// reply text of the HTTP answer.
func NewCommandAPI(ch *Channel, redact func(string) string) Routes {
	if redact == nil {
		redact = func(s string) string { return s }
	}
	return &commandAPI{ch: ch, redact: redact}
}

// Register adds POST /api/command, GET /api/cards, POST /api/cards/bulk, and POST /api/cards/{id}.
func (a *commandAPI) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/cards", a.cards)
	mux.HandleFunc("POST /api/command", a.command)
	mux.HandleFunc("POST /api/cards/bulk", a.bulk)
	mux.HandleFunc("POST /api/cards/{id}", a.card)
}

// cards sends the open cards and the answered-card ring. Both lists are never nil.
func (a *commandAPI) cards(w http.ResponseWriter, r *http.Request) {
	answered := a.ch.hub.Answered()
	if answered == nil {
		answered = []AnsweredCard{}
	}
	respondJSON(w, http.StatusOK, CardsView{Open: a.ch.Cards().Open(), Answered: answered})
}

func (a *commandAPI) command(w http.ResponseWriter, r *http.Request) {
	ch := a.ch
	if ch.Stopping() {
		writeErr(w, http.StatusServiceUnavailable, textStopping)
		return
	}
	var req CommandRequest
	if !decodeBody(w, r, cmdBodyMax, &req, decodeOptions{AllowEmpty: true, BadText: textBadCmdBody}) {
		return
	}
	text := strings.TrimSpace(req.Text)
	id, err := randHex(8)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, textBadCmdBody)
		return
	}
	tap := &replyTap{first: make(chan gateway.Reply, 1)}
	if reply, ok := ch.Cards().Local(text); ok {
		tap.wrap(ch.NewRenderer(id)).Ack(reply)
		respondJSON(w, http.StatusOK, ReplyView{RequestID: id, Text: a.redact(reply)})
		return
	}
	name, _, ok := gateway.IsCommand(text)
	if _, built := gateway.Commands()[name]; !ok || !built {
		writeErr(w, http.StatusBadRequest, textNotBuiltIn)
		return
	}
	gw := ch.Gateway()
	if gw == nil {
		writeErr(w, http.StatusServiceUnavailable, textStopping)
		return
	}
	in := ch.Inbound(text)
	in.ButtonMsgID = req.Button
	work := ch.WorkCtx()
	go func() {
		// A command can change the active session, its title, or its model. A slow command
		// ends after Submit returns, so the refresh runs when the command ends.
		gw.Submit(work, in, func() gateway.Renderer { return tap.wrap(ch.NewRenderer(id)) },
			func(error) { ch.refreshSession(context.Background()) })
	}()
	timer := time.NewTimer(firstReplyWait)
	defer timer.Stop()
	select {
	case rep := <-tap.first:
		buttons := make([][]Button, 0, len(rep.Buttons))
		for _, row := range rep.Buttons {
			out := make([]Button, 0, len(row))
			for _, b := range row {
				out = append(out, Button{Text: b.Text, Data: b.Data})
			}
			buttons = append(buttons, out)
		}
		respondJSON(w, http.StatusOK, ReplyView{RequestID: id, Text: a.redact(rep.Text), Buttons: buttons, Edit: rep.Edit})
	case <-timer.C:
		respondJSON(w, http.StatusAccepted, Accepted{RequestID: id})
	case <-r.Context().Done():
		respondJSON(w, http.StatusAccepted, Accepted{RequestID: id})
	}
}

func (a *commandAPI) card(w http.ResponseWriter, r *http.Request) {
	var ans CardAnswer
	if !decodeBody(w, r, cmdBodyMax, &ans, decodeOptions{AllowEmpty: true, BadText: textBadCmdBody}) {
		return
	}
	work := a.ch.WorkCtx()
	if work == nil || work.Err() != nil {
		writeErr(w, http.StatusServiceUnavailable, textStopping)
		return
	}
	err := a.ch.Cards().Answer(work, r.PathValue("id"), ans)
	switch {
	case errors.Is(err, ErrCardClosed):
		writeErr(w, http.StatusConflict, textCardClosed)
	case err != nil:
		writeErr(w, http.StatusBadRequest, a.fail(err, "dashboard: card answer failed"))
	default:
		respondJSON(w, http.StatusOK, map[string]string{})
	}
}

func (a *commandAPI) bulk(w http.ResponseWriter, r *http.Request) {
	var req BulkRequest
	if !decodeBody(w, r, cmdBodyMax, &req, decodeOptions{AllowEmpty: true, BadText: textBadCmdBody}) {
		return
	}
	if req.Answer != "deny" && req.Answer != "once" {
		writeErr(w, http.StatusBadRequest, textBulkAnswers)
		return
	}
	work := a.ch.WorkCtx()
	if work == nil || work.Err() != nil {
		writeErr(w, http.StatusServiceUnavailable, textStopping)
		return
	}
	n, err := a.ch.Cards().Bulk(work, req.IDs, req.Answer)
	if err != nil {
		writeErr(w, http.StatusBadRequest, a.fail(err, "dashboard: card answer failed"))
		return
	}
	respondJSON(w, http.StatusOK, BulkResult{Answered: n})
}

// replyTap gives the first command reply of one request to the HTTP handler.
type replyTap struct {
	once  sync.Once
	first chan gateway.Reply // capacity 1
}

func (t *replyTap) give(r gateway.Reply) { t.once.Do(func() { t.first <- r }) }

// wrap returns r with Ack and AckReply caught by the tap.
func (t *replyTap) wrap(r gateway.Renderer) gateway.Renderer {
	return &tapRenderer{Renderer: r, tap: t}
}

// tapRenderer forwards the capability interfaces that the gateway checks by type
// (ReplyRenderer, agent.PlanSink, and agent.ToolDetailSink) to the inner renderer.
type tapRenderer struct {
	gateway.Renderer
	tap *replyTap
}

func (r *tapRenderer) Ack(text string) {
	r.tap.give(gateway.Reply{Text: text})
	r.Renderer.Ack(text)
}

func (r *tapRenderer) AckReply(rep gateway.Reply) {
	r.tap.give(rep)
	if in, ok := r.Renderer.(gateway.ReplyRenderer); ok {
		in.AckReply(rep)
		return
	}
	r.Renderer.Ack(rep.Text)
}

func (r *tapRenderer) AckReplyHandle(rep gateway.Reply) gateway.AckHandle {
	r.tap.give(rep)
	return r.Renderer.AckReplyHandle(rep)
}

func (r *tapRenderer) Plan(before, after []tools.TodoItem) {
	if in, ok := r.Renderer.(agent.PlanSink); ok {
		in.Plan(before, after)
	}
}

func (r *tapRenderer) ToolCall(callID, name string, args json.RawMessage) {
	if in, ok := r.Renderer.(agent.ToolDetailSink); ok {
		in.ToolCall(callID, name, args)
	}
}

func (r *tapRenderer) ToolResult(callID, text string, isError bool, d time.Duration) {
	if in, ok := r.Renderer.(agent.ToolDetailSink); ok {
		in.ToolResult(callID, text, isError, d)
	}
}

// fail logs err with msg and returns its masked text for the page.
func (a *commandAPI) fail(err error, msg string) string {
	if a.ch != nil && a.ch.log != nil {
		a.ch.log.Warn(msg, "err", err.Error())
	}
	return maskErr(a.redact, err)
}
