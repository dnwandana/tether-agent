package dashboard

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// The limits of the sessions routes.
const (
	sessListDefault   = 50
	sessListMax       = 200
	sessSearchDefault = 20
	sessSearchMax     = 50
	sessToolTextMax   = 16384
	sessAroundWindow  = 10
	sessAroundMax     = 100
	// sessEdgeStep is the number of rows that one query reads when a page edge moves.
	sessEdgeStep = 200
	// sessEdgeMax is the maximum number of rows that the edges of one page add.
	sessEdgeMax = 2000
)

// SessionRow is one row of the sessions page.
type SessionRow struct {
	ID          string       `json:"id"`
	Title       string       `json:"title"`
	Kind        string       `json:"kind"`
	ParentID    string       `json:"parent_id"`
	Source      string       `json:"source"`
	SourceLabel string       `json:"source_label"`
	LastActive  time.Time    `json:"last_active"`
	Started     time.Time    `json:"started"`
	Messages    int          `json:"messages"`
	CostUSD     float64      `json:"cost_usd"`
	Archived    bool         `json:"archived"`
	ReadOnly    bool         `json:"read_only"`
	Children    []SessionRow `json:"children"`
	ParentTitle string       `json:"parent_title,omitempty"`
}

// SessionPage is one page of the sessions list and the count of all matches.
type SessionPage struct {
	Rows          []SessionRow `json:"rows"`
	Total         int          `json:"total"`
	ActiveTotal   int          `json:"active_total"`
	ArchivedTotal int          `json:"archived_total"`
}

// MessageView is one saved message of a transcript. A negative ID marks a compaction summary.
type MessageView struct {
	ID              int64      `json:"id"`
	Role            string     `json:"role"`
	Created         time.Time  `json:"created"`
	Text            string     `json:"text"`
	Reasoning       string     `json:"reasoning"`
	ReasoningTokens int        `json:"reasoning_tokens"`
	Model           string     `json:"model"`
	Provider        string     `json:"provider"`
	In              int64      `json:"in"`
	Out             int64      `json:"out"`
	Cached          int64      `json:"cached"`
	LatencyMS       int64      `json:"latency_ms"`
	FirstMS         int64      `json:"first_ms"`
	CostUSD         float64    `json:"cost_usd"`
	Unpriced        bool       `json:"unpriced"`
	AnsweredBy      string     `json:"answered_by"`
	Compacted       bool       `json:"compacted"`
	Files           []FileRef  `json:"files"`
	Tools           []ToolView `json:"tools"`
}

// MessagePage is one page of a transcript. A tool result merges into the view of its call, so
// Rows can have fewer items than the page has saved messages. FirstID and LastID are the
// smallest and the largest saved message ids of the page, tool results included. Send FirstID
// as "before" for the older page and LastID as "after" for the newer page. HasOlder and
// HasNewer tell if saved messages exist before FirstID and after LastID. An empty page has
// the ids 0. A page never puts a tool call and its results on two different pages.
type MessagePage struct {
	Rows     []MessageView `json:"rows"`
	FirstID  int64         `json:"first_id"`
	LastID   int64         `json:"last_id"`
	HasOlder bool          `json:"has_older"`
	HasNewer bool          `json:"has_newer"`
}

// SearchHitView is one full-text search hit.
type SearchHitView struct {
	SessionID string    `json:"session_id"`
	Title     string    `json:"title"`
	Snippet   string    `json:"snippet"`
	MessageID int64     `json:"message_id"`
	Date      time.Time `json:"date"`
	Source    string    `json:"source"`
	Kind      string    `json:"kind"`
}

func init() { registerAPI(SessionRow{}, SessionPage{}, MessageView{}, MessagePage{}, SearchHitView{}) }

// SessionsAPI serves the sessions page, the transcript, the search, and the export. Files nil
// gives no file links. ChatTitle nil gives the chat id as the Telegram label. ChatTitle must
// read a cache only and never call Telegram.
type SessionsAPI struct {
	D         Deps
	Files     *Files
	ChatTitle func(chatID, threadID string) (chat, topic string, ok bool)
}

// Register adds the routes of the sessions page to mux.
func (a *SessionsAPI) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions", a.list)
	mux.HandleFunc("GET /api/sessions/{id}", a.one)
	mux.HandleFunc("GET /api/sessions/{id}/messages", a.messages)
	mux.HandleFunc("GET /api/sessions/{id}/messages/{mid}", a.message)
	mux.HandleFunc("GET /api/sessions/{id}/tools/{call}", a.tool)
	mux.HandleFunc("GET /api/sessions/{id}/export", a.export)
	mux.HandleFunc("GET /api/search", a.search)
}

// row converts one row and its children to a SessionRow. It reads nothing.
func (a *SessionsAPI) row(s sessions.ListRow, kids []sessions.ListRow) SessionRow {
	r := SessionRow{
		ID: s.ID, Title: redactText(a.D.Redact, s.Title), Kind: s.Kind, ParentID: s.ParentID, Source: s.Source, SourceLabel: a.sourceLabel(s.Session),
		LastActive: s.LastActive, Started: s.StartedAt, Messages: s.MessageCount, Archived: s.Archived,
		ReadOnly:    s.Key != SessionKey || slices.Contains(sessions.HiddenChildKinds, s.Kind),
		CostUSD:     s.CostUSD,
		Children:    []SessionRow{},
		ParentTitle: redactText(a.D.Redact, s.ParentTitle),
	}
	for _, k := range kids {
		r.Children = append(r.Children, a.row(k, nil))
	}
	return r
}

// sourceLabel returns the label of the source column of the sessions page.
func (a *SessionsAPI) sourceLabel(s sessions.Session) string {
	switch s.Source {
	case ChannelName:
		return "Dashboard"
	case "cli":
		return "CLI"
	case "cron":
		return "Cron"
	case "telegram":
		return telegramLabel(a.ChatTitle, s.ChatID, s.ThreadID, func(s string) string { return redactText(a.D.Redact, s) })
	}
	return s.Source
}

func (a *SessionsAPI) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lq := sessions.ListAllQuery{Source: q.Get("source"), Kind: q.Get("kind"), Search: q.Get("search")}
	if v := q.Get("archived"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, `The value of "archived" is not a valid bool.`)
			return
		}
		lq.Archived = b
	}
	limit, err := queryInt(r, "limit", sessListDefault)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	offset, err := queryInt(r, "offset", 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if limit == 0 {
		limit = sessListDefault
	}
	lq.Limit, lq.Offset = int(min(limit, sessListMax)), int(offset)
	list, totals, err := a.D.Sessions.ListAllRows(r.Context(), lq)
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	total := totals.Active
	if lq.Archived {
		total = totals.Archived
	}
	page := SessionPage{Rows: make([]SessionRow, 0, len(list)), Total: total, ActiveTotal: totals.Active, ArchivedTotal: totals.Archived}
	ids := make([]string, 0, len(list))
	for _, s := range list {
		ids = append(ids, s.ID)
	}
	kids, err := a.D.Sessions.ChildrenOf(r.Context(), ids)
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	for _, s := range list {
		page.Rows = append(page.Rows, a.row(s, kids[s.ID]))
	}
	respondJSON(w, http.StatusOK, page)
}

func (a *SessionsAPI) one(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx := r.Context()
	self, err := a.D.Sessions.Row(ctx, id)
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	kids, err := a.D.Sessions.ChildrenOf(ctx, []string{id})
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	respondJSON(w, http.StatusOK, a.row(self, kids[id]))
}

func (a *SessionsAPI) messages(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	before, err1 := queryInt(r, "before", 0)
	after, err2 := queryInt(r, "after", 0)
	around, err3 := queryInt(r, "around", 0)
	limit, err4 := queryInt(r, "limit", 0)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if before > 0 && after > 0 {
		writeErr(w, http.StatusBadRequest, `Use "before" or "after", not both.`)
		return
	}
	ctx := r.Context()
	if _, err := a.D.Sessions.Get(ctx, id); err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	var page []sessions.StoredMessage
	var err error
	if around > 0 {
		window := sessAroundWindow
		if limit > 0 {
			window = int(min(limit, sessAroundMax))
		}
		page, err = a.D.Sessions.Around(ctx, id, around, window)
	} else {
		page, err = a.D.Sessions.MessagesPage(ctx, id, before, after, int(limit))
	}
	if err == nil {
		page, err = a.whole(ctx, id, page, true)
	}
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	out := MessagePage{}
	if out.Rows, err = a.views(ctx, id, page, true); err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	if len(page) > 0 {
		out.FirstID, out.LastID = page[0].ID, page[len(page)-1].ID
		out.HasOlder, err = a.D.Sessions.HasMessage(ctx, id, "<", out.FirstID)
		if err == nil {
			out.HasNewer, err = a.D.Sessions.HasMessage(ctx, id, ">", out.LastID)
		}
	} else if before > 0 {
		// No message is older than before. Messages can exist from before on.
		out.HasNewer, err = a.D.Sessions.HasMessage(ctx, id, ">=", before)
	} else if after > 0 {
		out.HasOlder, err = a.D.Sessions.HasMessage(ctx, id, "<=", after)
	}
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// isToolCall tells if m is an assistant message with tool calls.
func isToolCall(m sessions.StoredMessage) bool {
	return m.Msg.Role == provider.RoleAssistant && len(m.Msg.ToolCalls) > 0
}

// isToolResult tells if m is the result of a tool call.
func isToolResult(m sessions.StoredMessage) bool { return m.Msg.Role == provider.RoleTool }

// whole moves the edges of page, so that a tool call and its results stay on the same page.
// The agent saves the results of a call directly after the call. When the page ends with a
// call or a result, the end moves forward over the next results. When back is true and the
// page starts with results, the start moves back to their call. The page then can have rows
// that the client has already, and the client replaces them. page has the rows in id order.
// Each query closes its rows before the next query starts.
func (a *SessionsAPI) whole(ctx context.Context, sessionID string, page []sessions.StoredMessage, back bool) ([]sessions.StoredMessage, error) {
	added := 0
	for back && len(page) > 0 && isToolResult(page[0]) && added < sessEdgeMax {
		prev, err := a.D.Sessions.MessagesPage(ctx, sessionID, page[0].ID, 0, sessEdgeStep)
		if err != nil {
			return nil, err
		}
		i := len(prev)
		for i > 0 && isToolResult(prev[i-1]) {
			i--
		}
		// A row that is not a result, or the start of the session, ends the move.
		stop := i > 0 || len(prev) < sessEdgeStep
		if i > 0 && isToolCall(prev[i-1]) {
			i--
		}
		page = append(slices.Clone(prev[i:]), page...)
		added += len(prev) - i
		if stop {
			break
		}
	}
	for len(page) > 0 && added < sessEdgeMax {
		last := page[len(page)-1]
		if !isToolCall(last) && !isToolResult(last) {
			break
		}
		next, err := a.D.Sessions.MessagesPage(ctx, sessionID, 0, last.ID, sessEdgeStep)
		if err != nil {
			return nil, err
		}
		n := 0
		for n < len(next) && isToolResult(next[n]) {
			n++
		}
		page = append(page, next[:n]...)
		added += n
		if n < len(next) || len(next) < sessEdgeStep {
			break
		}
	}
	return page, nil
}

func (a *SessionsAPI) message(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	mid, err := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	if err != nil || mid <= 0 {
		writeErr(w, http.StatusNotFound, "Not found.")
		return
	}
	// The page also reads the results of the calls of the message, so their full text shows.
	page, err := a.D.Sessions.Around(r.Context(), id, mid, 0)
	if err == nil {
		page, err = a.whole(r.Context(), id, page, false)
	}
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	out, err := a.views(r.Context(), id, page, false)
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	for _, v := range out {
		if v.ID == mid {
			respondJSON(w, http.StatusOK, v)
			return
		}
	}
	writeErr(w, http.StatusNotFound, "Not found.")
}

// codeCalls returns the inner calls of one execute_code call in the window from to to (Unix ms;
// a to of 0 has no upper bound), with the args redacted.
func (a *SessionsAPI) codeCalls(ctx context.Context, sessionID, call string, from, to int64) ([]CodeCallView, error) {
	rows, err := a.D.Sessions.CodeCalls(ctx, sessionID, call, from, to)
	if err != nil {
		return nil, err
	}
	var out []CodeCallView
	for _, c := range rows {
		out = append(out, CodeCallView{Seq: c.Seq, Tool: c.Tool, Args: redactText(a.D.Redact, c.ArgsHead), DurationMS: c.DurationMS, Failed: c.IsError})
	}
	return out, nil
}

// tool answers with one ToolView that has the full result text of the tool call. An execute_code
// call also has its inner calls. A script with no tool row gets the state running or interrupted,
// its inner calls, and no text.
func (a *SessionsAPI) tool(w http.ResponseWriter, r *http.Request) {
	id, call := r.PathValue("id"), r.PathValue("call")
	ctx := r.Context()
	res, err := a.D.Sessions.ToolResult(ctx, id, call)
	if errors.Is(err, sessions.ErrNotFound) {
		a.scriptNoRow(w, r, id, call)
		return
	}
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	name, text := res.Msg.ToolName, res.Msg.Content
	var args string
	var from int64
	raw, at, err := a.D.Sessions.ToolCallArgs(ctx, id, call, res.ID, "")
	if err != nil && !errors.Is(err, sessions.ErrNotFound) {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	if err == nil {
		args, from = string(raw), at.UnixMilli()
	}
	v := ToolView{Call: call, Name: name, Emoji: tools.Emoji(name), Preview: redactText(a.D.Redact, tools.ArgPreview(name, args, 0)),
		Args: redactText(a.D.Redact, args), State: "done", Text: redactText(a.D.Redact, text)}
	if name == "execute_code" {
		if v.Calls, err = a.codeCalls(ctx, id, call, from, res.At.UnixMilli()); err != nil {
			fail(w, a.D.Log, a.D.Redact, err)
			return
		}
	}
	respondJSON(w, http.StatusOK, v)
}

// scriptNoRow answers the tool route for a call with no tool row. Only an execute_code call
// answers. Another tool gives 404.
func (a *SessionsAPI) scriptNoRow(w http.ResponseWriter, r *http.Request, id, call string) {
	ctx := r.Context()
	raw, at, err := a.D.Sessions.ToolCallArgs(ctx, id, call, 0, "execute_code")
	if errors.Is(err, sessions.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "Not found.")
		return
	}
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	args, from := string(raw), at.UnixMilli()
	markers, err := a.D.Sessions.Markers(ctx)
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	state := "interrupted"
	for _, m := range markers {
		if m.SessionID == id {
			state = "running"
			break
		}
	}
	calls, err := a.codeCalls(ctx, id, call, from, 0)
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	v := ToolView{Call: call, Name: "execute_code", Emoji: tools.Emoji("execute_code"),
		Preview: redactText(a.D.Redact, tools.ArgPreview("execute_code", args, 0)), Args: redactText(a.D.Redact, args), State: state, Calls: calls}
	if state == "running" {
		v.StartedAt = at
	}
	respondJSON(w, http.StatusOK, v)
}

func (a *SessionsAPI) export(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx := r.Context()
	if _, err := a.D.Sessions.Get(ctx, id); err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	f, err := os.CreateTemp("", "tether-export-*.jsonl")
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	if _, err := a.D.Sessions.ExportJSONL(ctx, id, f); err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="`+id+`.jsonl"`)
	_, _ = io.Copy(w, f)
}

func (a *SessionsAPI) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		writeErr(w, http.StatusBadRequest, `The search needs a "q" value.`)
		return
	}
	limit, err := queryInt(r, "limit", sessSearchDefault)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if limit == 0 {
		limit = sessSearchDefault
	}
	offset, err := queryInt(r, "offset", 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	f := sessions.SearchFilter{Limit: int(min(limit, sessSearchMax)), Offset: int(min(offset, int64(1<<30))),
		Source: r.URL.Query().Get("source"), Kind: r.URL.Query().Get("kind")}
	if v := r.URL.Query().Get("archived"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, `The value of "archived" is not a valid bool.`)
			return
		}
		f.Archived = &b
	}
	hits, err := a.D.Sessions.SearchFiltered(r.Context(), q, f, sessions.Scope{All: true})
	if errors.Is(err, sessions.ErrQuerySyntax) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		fail(w, a.D.Log, a.D.Redact, err)
		return
	}
	out := make([]SearchHitView, 0, len(hits))
	for _, h := range hits {
		out = append(out, SearchHitView{SessionID: h.SessionID, Title: redactText(a.D.Redact, h.Title), Snippet: redactText(a.D.Redact, h.Snippet),
			MessageID: h.MessageID, Date: h.Date, Source: h.Source, Kind: h.Kind})
	}
	respondJSON(w, http.StatusOK, out)
}

// views converts one page of saved messages to MessageView values. cut is false for "Show all".
func (a *SessionsAPI) views(ctx context.Context, sessionID string, page []sessions.StoredMessage, cut bool) ([]MessageView, error) {
	comps, err := ctxmgr.LoadCompactions(ctx, a.D.DB, sessionID)
	if err != nil {
		return nil, err
	}
	// The model view does not use a bad summary, so its messages are not compacted.
	comps = slices.DeleteFunc(comps, func(c ctxmgr.Compaction) bool { return !ctxmgr.UsableSummary(c.Summary) })
	toolText := map[string]string{} // tool call id to the result text, for calls on this page
	hasCall := map[string]bool{}
	for _, m := range page {
		for _, c := range m.Msg.ToolCalls {
			hasCall[c.ID] = true
		}
	}
	for _, m := range page {
		if m.Msg.Role == provider.RoleTool && hasCall[m.Msg.ToolCallID] {
			toolText[m.Msg.ToolCallID] = m.Msg.Content
		}
	}
	limit := sessToolTextMax
	if !cut {
		limit = int(^uint(0) >> 1)
	}
	toolView := func(call, name, args, text string) ToolView {
		t, was := cutText(redactText(a.D.Redact, text), limit)
		return ToolView{Call: call, Name: name, Emoji: tools.Emoji(name), Preview: redactText(a.D.Redact, tools.ArgPreview(name, args, 0)),
			Args: redactText(a.D.Redact, args), State: "done", Text: t, Cut: was}
	}
	inRange := func(id int64) bool {
		for _, c := range comps {
			if id >= c.FromMessageID && id <= c.UptoMessageID {
				return true
			}
		}
		return false
	}
	out := make([]MessageView, 0, len(page))
	for _, m := range page {
		if m.Msg.Role == provider.RoleTool && hasCall[m.Msg.ToolCallID] {
			continue
		}
		v := MessageView{ID: m.ID, Role: string(m.Msg.Role), Created: m.At, Compacted: inRange(m.ID), Files: []FileRef{}, Tools: []ToolView{}}
		text := m.Msg.Content
		if a.Files != nil && (m.Msg.Role == provider.RoleUser || m.Msg.Role == provider.RoleAssistant) {
			var files []FileRef
			text, files = a.Files.Rewrite(text, true)
			if files != nil {
				v.Files = files
			}
		}
		if m.Msg.Role == provider.RoleTool {
			v.Tools = append(v.Tools, toolView(m.Msg.ToolCallID, m.Msg.ToolName, "", m.Msg.Content))
		} else {
			v.Text = redactText(a.D.Redact, text)
		}
		if r := m.Msg.Reasoning; r != nil {
			v.Reasoning = redactText(a.D.Redact, r.Text)
			v.ReasoningTokens = len(r.Text) / 4
		}
		u := m.Meta.Usage
		v.Model, v.Provider = m.Meta.Model, m.Meta.Provider
		v.In, v.Out, v.Cached = int64(u.PromptTokens()), int64(u.OutputTokens), int64(u.CacheReadTokens)
		v.LatencyMS, v.FirstMS = u.TotalMS, u.FirstTokenMS
		if m.Meta.CostUSD != nil {
			v.CostUSD = *m.Meta.CostUSD
		}
		v.Unpriced = m.Msg.Role == provider.RoleAssistant && m.Meta.Model != "" && m.Meta.CostUSD == nil
		for _, c := range m.Msg.ToolCalls {
			v.Tools = append(v.Tools, toolView(c.ID, c.Name, c.Args, toolText[c.ID]))
		}
		out = append(out, v)
		for _, c := range comps {
			if c.UptoMessageID == m.ID {
				out = append(out, MessageView{ID: -c.ID, Role: "summary", Created: m.At, Text: redactText(a.D.Redact, c.Summary), Compacted: true,
					Files: []FileRef{}, Tools: []ToolView{}})
			}
		}
	}
	return out, nil
}
