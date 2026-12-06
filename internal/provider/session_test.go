package provider

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
)

// sessionIDPattern matches the random session id of a call with no cache key.
var sessionIDPattern = regexp.MustCompile(`^tether-[0-9a-f]{16}$`)

func TestNewSessionID(t *testing.T) {
	a, b := newSessionID(), newSessionID()
	if !sessionIDPattern.MatchString(a) || !sessionIDPattern.MatchString(b) || a == b {
		t.Fatalf("%q %q", a, b)
	}
}

func TestIsOpenCodeHost(t *testing.T) {
	cases := map[string]bool{
		"https://opencode.ai/inference":              true,
		"https://opencode.ai/inference/go/openai/v1": true,
		"https://OpenCode.AI/inference":              true,
		"https://opencode.ai:443/inference":          true,
		"https://api.openai.com/v1":                  false,
		"https://opencode.ai.example.com/v1":         false,
		"https://example.com/opencode.ai":            false,
		"":                                           false,
	}
	for url, want := range cases {
		if got := isOpenCodeHost(url); got != want {
			t.Errorf("%q: got %v, want %v", url, got, want)
		}
	}
}

func TestOpenCodeSessionHeader(t *testing.T) {
	e := endpoint{name: "p", format: "openai", model: "m", quirks: map[string]bool{"opencode_session": true}}
	_, hdr := chatBody(t, e, Request{CacheKey: "sess-1"})
	eq(t, hdr.Get("x-opencode-session"), "sess-1")

	// An empty cache key still sends the header, with a new id on each call.
	_, a := chatBody(t, e, Request{})
	_, b := chatBody(t, e, Request{})
	ida, idb := a.Get("x-opencode-session"), b.Get("x-opencode-session")
	if !sessionIDPattern.MatchString(ida) || !sessionIDPattern.MatchString(idb) || ida == idb {
		t.Fatalf("empty cache key: %q %q", ida, idb)
	}

	// Without the quirk, no header.
	_, hdr = chatBody(t, endpoint{name: "p", format: "openai", model: "m"}, Request{CacheKey: "sess-1"})
	eq(t, hdr.Get("x-opencode-session"), "")
}

func TestOpenCodeSessionByHost(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("x-opencode-session"))
		serveFile(w, "testdata/openai_text_stream.sse")
	}))
	t.Cleanup(srv.Close)
	// A custom entry on opencode.ai gets the header. An entry on another host gets none.
	for _, base := range []string{"https://opencode.ai/inference/go/openai/v1", "https://api.example.com/v1"} {
		p, err := New("custom", config.Provider{Format: "openai", BaseURL: base, APIKey: "k", Model: "m"}, orClient(srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		ch, err := p.Stream(ctx, Request{CacheKey: "sess-1"})
		if err != nil {
			t.Fatal(base, err)
		}
		_, _ = Collect(ch, nil)
	}
	if len(got) != 2 || got[0] != "sess-1" || got[1] != "" {
		t.Fatalf("%q", got)
	}
}

// anHeader sends req through the Anthropic adapter of e to a fake server and returns the
// request headers.
func anHeader(t *testing.T, e endpoint, req Request) http.Header {
	t.Helper()
	var hdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr = r.Header.Clone()
		serveFile(w, "testdata/anthropic_tool_stream.sse")
	}))
	t.Cleanup(srv.Close)
	e.baseURL, e.hc = srv.URL, srv.Client()
	if ch, err := newAnthropic(e).Stream(ctx, req); err == nil {
		_, _ = Collect(ch, nil)
	}
	return hdr
}

func TestOpenCodeSessionHeaderOtherFormats(t *testing.T) {
	send := map[string]func(endpoint, Request) http.Header{
		"anthropic": func(e endpoint, r Request) http.Header { return anHeader(t, e, r) },
		"responses": func(e endpoint, r Request) http.Header { _, h := rsBody(t, e, r); return h },
	}
	for format, call := range send {
		e := endpoint{name: "p", format: format, apiKey: "k", model: "m", quirks: map[string]bool{"opencode_session": true}}
		if got := call(e, Request{CacheKey: "sess-1"}).Get("x-opencode-session"); got != "sess-1" {
			t.Errorf("%s: got %q, want sess-1", format, got)
		}
		// An empty cache key still sends the header, with a new id on each call.
		a := call(e, Request{}).Get("x-opencode-session")
		b := call(e, Request{}).Get("x-opencode-session")
		if !sessionIDPattern.MatchString(a) || !sessionIDPattern.MatchString(b) || a == b {
			t.Errorf("%s: empty cache key: %q %q", format, a, b)
		}
		e.quirks = nil
		if got := call(e, Request{CacheKey: "sess-1"}).Get("x-opencode-session"); got != "" {
			t.Errorf("%s without the quirk: %q", format, got)
		}
	}
}

func TestSetSessionOrder(t *testing.T) {
	e := endpoint{quirks: map[string]bool{"opencode_session": true}}
	for _, c := range []struct{ key, session, want string }{
		{"sess-1", "chat-1", "sess-1"}, // the cache key wins
		{"", "chat-1", "chat-1"},       // a call with no cache key uses Request.Session
	} {
		h := http.Header{}
		e.setSession(h, c.key, c.session)
		eq(t, h.Get("x-opencode-session"), c.want)
	}
	h := http.Header{}
	e.setSession(h, "", "")
	if !sessionIDPattern.MatchString(h.Get("x-opencode-session")) {
		t.Fatalf("no key and no session: %q", h.Get("x-opencode-session"))
	}
	// The flag off keeps the header, because OpenCode Go refuses a call without it.
	e.noCache = true
	h = http.Header{}
	e.setSession(h, "sess-1", "")
	eq(t, h.Get("x-opencode-session"), "sess-1")
	// Without the quirk, no header.
	h = http.Header{}
	endpoint{}.setSession(h, "sess-1", "chat-1")
	eq(t, h.Get("x-opencode-session"), "")
}

// TestOpenCodeSessionFromRequestSession checks that each format passes Request.Session to
// setSession.
func TestOpenCodeSessionFromRequestSession(t *testing.T) {
	send := map[string]func(endpoint, Request) http.Header{
		"openai":    func(e endpoint, r Request) http.Header { _, h := chatBody(t, e, r); return h },
		"anthropic": func(e endpoint, r Request) http.Header { return anHeader(t, e, r) },
		"responses": func(e endpoint, r Request) http.Header { _, h := rsBody(t, e, r); return h },
	}
	for format, call := range send {
		e := endpoint{name: "p", format: format, apiKey: "k", model: "m", quirks: map[string]bool{"opencode_session": true}}
		if got := call(e, Request{Session: "chat-1"}).Get("x-opencode-session"); got != "chat-1" {
			t.Errorf("%s: got %q, want chat-1", format, got)
		}
	}
}
