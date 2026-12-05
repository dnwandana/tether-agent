package app

import (
	"net/http"
	"testing"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// The provider adapters get a client with the header timeout. The other clients keep a.HTTP,
// and the clone does not change the default transport.
func TestProviderClientHasHeaderTimeout(t *testing.T) {
	a := newApp(t)
	tr, ok := a.provHTTP.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout != provider.HeaderTimeout {
		t.Fatalf("the provider client must have a header timeout of %s: %#v", provider.HeaderTimeout, a.provHTTP.Transport)
	}
	if a.HTTP == a.provHTTP || a.HTTP.Transport != nil {
		t.Fatal("a.HTTP must stay a separate client with no timeout")
	}
	if d := http.DefaultTransport.(*http.Transport).ResponseHeaderTimeout; d != 0 {
		t.Fatal("the clone changed http.DefaultTransport:", d)
	}
}

// The provider client refuses a redirect to another host, so a redirect cannot send the
// API key of an entry to another server.
func TestProviderClientRefusesOtherHost(t *testing.T) {
	c := newProviderClient()
	if c.CheckRedirect == nil {
		t.Fatal("the provider client must set CheckRedirect")
	}
	from, _ := http.NewRequest(http.MethodGet, "https://opencode.ai/inference/v1/models", nil)
	to, _ := http.NewRequest(http.MethodGet, "https://evil.example/v1/models", nil)
	if err := c.CheckRedirect(to, []*http.Request{from}); err == nil {
		t.Fatal("a redirect to another host must be refused")
	}
}

// The client of the model list calls and the media endpoints refuses a redirect to another
// host, because these calls send the API key of the entry.
func TestKeyClientRefusesOtherHost(t *testing.T) {
	a := newApp(t)
	if a.Media == nil || a.Media.HC == nil || a.Media.HC.CheckRedirect == nil {
		t.Fatal("the media client must set CheckRedirect")
	}
	c := newKeyClient()
	if c.CheckRedirect == nil {
		t.Fatal("the key client must set CheckRedirect")
	}
	from, _ := http.NewRequest(http.MethodGet, "https://api.anthropic.com/v1/models", nil)
	to, _ := http.NewRequest(http.MethodGet, "https://evil.example/v1/models", nil)
	if err := c.CheckRedirect(to, []*http.Request{from}); err == nil {
		t.Fatal("a redirect to another host must be refused")
	}
}
