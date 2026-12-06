package provider

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
)

// newSessionID returns "tether-" plus 16 random lower-case hex characters. It is the
// x-opencode-session value of a call with no cache key.
func newSessionID() string {
	var b [8]byte
	// crypto/rand.Read never returns an error on a supported platform.
	_, _ = rand.Read(b[:])
	return "tether-" + hex.EncodeToString(b[:])
}

// isOpenCodeHost reports whether the host of baseURL is opencode.ai.
func isOpenCodeHost(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "opencode.ai")
}

// setSession sets x-opencode-session on h when the endpoint has the quirk
// opencode_session. The value is cacheKey, else session, else a new random id,
// because OpenCode Go refuses a call with no session (HTTP 400 MissingSessionID).
// session is the chat session of a call outside a turn, for example the compactor.
func (e endpoint) setSession(h http.Header, cacheKey, session string) {
	if !e.has("opencode_session") {
		return
	}
	id := cacheKey
	if id == "" {
		id = session
	}
	if id == "" {
		id = newSessionID()
	}
	h.Set("x-opencode-session", id)
}
