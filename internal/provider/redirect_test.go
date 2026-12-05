package provider

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckRedirect(t *testing.T) {
	get := func(u string) *http.Request {
		t.Helper()
		r, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	cases := []struct {
		name, from, to string
		via            int
		want           string // "" means that the redirect is followed
	}{
		{"same host", "https://opencode.ai/inference/go/v1/models", "https://opencode.ai/inference/go/v1/models/", 1, ""},
		{"same host, other case", "https://opencode.ai/inference/v1/models", "https://OpenCode.AI/inference/v1/models", 1, ""},
		{"other host", "https://opencode.ai/inference/v1/models", "https://evil.example/v1/models", 1,
			"provider: a redirect to evil.example is refused. Set base_url to the final URL"},
		{"other port", "https://opencode.ai/inference/v1/models", "https://opencode.ai:8443/inference/v1/models", 1,
			"provider: a redirect to opencode.ai:8443 is refused. Set base_url to the final URL"},
		{"https to http", "https://api.minimax.io/anthropic/v1/messages", "http://api.minimax.io/anthropic/v1/messages", 1,
			"provider: a redirect to api.minimax.io is refused. Set base_url to the final URL"},
		{"http to http on a local server", "http://localhost:11434/v1/models", "http://localhost:11434/v1/models/", 1, ""},
		{"http to https", "http://localhost:11434/v1/models", "https://localhost:11434/v1/models", 1, ""},
		{"nine redirects", "https://opencode.ai/a", "https://opencode.ai/b", 9, ""},
		{"the limit of 10 stays", "https://opencode.ai/a", "https://opencode.ai/b", 10, "stopped after 10 redirects"},
	}
	for _, c := range cases {
		via := make([]*http.Request, c.via)
		for i := range via {
			via[i] = get(c.from)
		}
		got := ""
		if err := CheckRedirect(get(c.to), via); err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	// A real client follows a redirect on the same host and stops at a redirect to another
	// host. The two test servers have other ports, so they are other hosts.
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "final")
	}))
	t.Cleanup(final.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/ok":
			_, _ = io.WriteString(w, "ok")
		default:
			http.Redirect(w, r, final.URL+"/x", http.StatusTemporaryRedirect)
		}
	}))
	t.Cleanup(srv.Close)
	hc := &http.Client{CheckRedirect: CheckRedirect}
	resp, err := hc.Get(srv.URL + "/same")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	eq(t, resp.Request.URL.Path, "/ok")
	_, err = hc.Get(srv.URL + "/other")
	want := "provider: a redirect to " + strings.TrimPrefix(final.URL, "http://") + " is refused. Set base_url to the final URL"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
}
