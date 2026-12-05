package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The setup and doctor client follows a redirect on the same host and refuses a redirect
// to another host. The two test servers have other ports, so they are other hosts.
func TestCLIClientRefusesOtherHost(t *testing.T) {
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
			http.Redirect(w, r, final.URL+"/v1/models", http.StatusTemporaryRedirect)
		}
	}))
	t.Cleanup(srv.Close)

	c := newCLIClient()
	if c.CheckRedirect == nil {
		t.Fatal("the CLI client must set CheckRedirect")
	}
	resp, err := c.Get(srv.URL + "/same")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Request.URL.Path != "/ok" {
		t.Fatalf("the redirect on the same host was not followed: %s", resp.Request.URL)
	}
	_, err = c.Get(srv.URL + "/models")
	want := "provider: a redirect to " + strings.TrimPrefix(final.URL, "http://") + " is refused. Set base_url to the final URL"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
}
