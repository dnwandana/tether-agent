package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// ctx is the context for the client calls in the tests.
var ctx = context.Background()

var (
	serverOnce sync.Once
	serverBin  string
	serverErr  error
	serverDir  string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if serverDir != "" {
		os.RemoveAll(serverDir)
	}
	os.Exit(code)
}

// buildTestServer builds testdata/echoserver once and returns the path of
// the binary.
func buildTestServer(t *testing.T) string {
	t.Helper()
	serverOnce.Do(func() {
		goBin, err := exec.LookPath("go")
		if err != nil {
			serverErr = err
			return
		}
		serverDir, serverErr = os.MkdirTemp("", "tether-mcp-test")
		if serverErr != nil {
			return
		}
		serverBin = filepath.Join(serverDir, "echoserver")
		cmd := exec.Command(goBin, "build", "-o", serverBin, "./testdata/echoserver")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			serverErr = errors.New(string(out))
		}
	})
	if errors.Is(serverErr, exec.ErrNotFound) {
		t.Skip("go is not on PATH")
	}
	if serverErr != nil {
		t.Fatal(serverErr)
	}
	return serverBin
}

// stdioServer returns the config entry for the test server.
func stdioServer(t *testing.T) config.MCPServer {
	s := config.DefaultMCPServer()
	s.Command = []string{buildTestServer(t)}
	s.TimeoutS, s.ConnectTimeoutS = 10, 10
	return s
}

func dial(t *testing.T, s config.MCPServer, dotenv map[string]string) *Client {
	t.Helper()
	c, err := Dial(ctx, "test", s, os.Environ(), dotenv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

type echoIn struct {
	Text string `json:"text"`
}

type sleepIn struct {
	Seconds float64 `json:"seconds"`
}

type none struct{}

// newTestServer returns an in-process MCP server with the tools echo, sleep,
// fail, mixed, and structured.
func newTestServer() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "inproc", Version: "v0.0.1"}, nil)
	sdk.AddTool(s, &sdk.Tool{Name: "echo", Description: "Returns the text."},
		func(_ context.Context, _ *sdk.CallToolRequest, in echoIn) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: in.Text}}}, nil, nil
		})
	sdk.AddTool(s, &sdk.Tool{Name: "sleep", Description: "Waits."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in sleepIn) (*sdk.CallToolResult, any, error) {
			select {
			case <-time.After(time.Duration(in.Seconds * float64(time.Second))):
			case <-ctx.Done():
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "slept"}}}, nil, nil
		})
	sdk.AddTool(s, &sdk.Tool{Name: "fail", Description: "Fails."},
		func(context.Context, *sdk.CallToolRequest, none) (*sdk.CallToolResult, any, error) {
			return nil, nil, errors.New("upstream refused Authorization: Bearer sk-abcdefghijklmnopqrstuv")
		})
	sdk.AddTool(s, &sdk.Tool{Name: "mixed", Description: "Returns several parts."},
		func(context.Context, *sdk.CallToolRequest, none) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{
				&sdk.TextContent{Text: "one"},
				&sdk.ImageContent{Data: []byte("png"), MIMEType: "image/png"},
				&sdk.TextContent{Text: "two"},
			}}, nil, nil
		})
	type out struct {
		N int `json:"n"`
	}
	sdk.AddTool(s, &sdk.Tool{Name: "structured", Description: "Returns structured content only."},
		func(context.Context, *sdk.CallToolRequest, none) (*sdk.CallToolResult, out, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{}}, out{N: 7}, nil
		})
	return s
}

// httpServer starts the in-process server over HTTP. It records the
// X-Test header of the last request.
func httpServer(t *testing.T, sse bool) (*httptest.Server, func() string) {
	t.Helper()
	s := newTestServer()
	var h http.Handler
	if sse {
		h = sdk.NewSSEHandler(func(*http.Request) *sdk.Server { return s }, nil)
	} else {
		h = sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil)
	}
	var (
		mu  sync.Mutex
		hdr string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hdr = r.Header.Get("X-Test")
		mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, func() string { mu.Lock(); defer mu.Unlock(); return hdr }
}

func TestStdioListAndCall(t *testing.T) {
	c := dial(t, stdioServer(t), nil)
	defs, err := c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var echo *ToolDef
	for i := range defs {
		if defs[i].Name == "echo" {
			echo = &defs[i]
		}
	}
	if len(defs) != 5 || echo == nil || echo.Description != "Returns the text." || !strings.Contains(string(echo.InputSchema), `"text"`) {
		t.Fatal(defs)
	}
	out, err := c.Call(ctx, "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil || out != "hi" {
		t.Fatal(out, err)
	}
}

func TestStdioEnvStripsSecretsKeepsOwnEnv(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-leak")
	t.Setenv("MY_DOTENV_NAME", "dotenv-value")
	s := stdioServer(t)
	s.Env = map[string]string{"GITHUB_TOKEN": "ghp_own", "HOME": "/custom/home"}
	c := dial(t, s, map[string]string{"MY_DOTENV_NAME": "dotenv-value"})
	out, err := c.Call(ctx, "env", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Do not print the env on failure: it holds the env of the test run.
	lines := strings.Split(out, "\n")
	if strings.Contains(out, "sk-leak") || strings.Contains(out, "dotenv-value") {
		t.Fatal("a secret reached the MCP server")
	}
	if !slices.Contains(lines, "GITHUB_TOKEN=ghp_own") {
		t.Fatal("the own env of the entry is missing")
	}
	homes := slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.HasPrefix(l, "HOME=") })
	if len(homes) != 1 || homes[0] != "HOME=/custom/home" {
		t.Fatal("own env must replace the base value", homes)
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "PATH=") }) {
		t.Fatal("PATH missing")
	}
}

func TestHTTPTransport(t *testing.T) {
	srv, hdr := httpServer(t, false)
	s := config.DefaultMCPServer()
	s.URL = srv.URL
	s.Headers = map[string]string{"X-Test": "hello"}
	c := dial(t, s, nil)
	defs, err := c.ListTools(ctx)
	if err != nil || len(defs) != 5 {
		t.Fatal(defs, err)
	}
	out, err := c.Call(ctx, "echo", json.RawMessage(`{"text":"over http"}`))
	if err != nil || out != "over http" {
		t.Fatal(out, err)
	}
	if hdr() != "hello" {
		t.Fatal("headers not sent", hdr())
	}
}

func TestSSETransport(t *testing.T) {
	srv, hdr := httpServer(t, true)
	s := config.DefaultMCPServer()
	s.URL, s.Transport = srv.URL, "sse"
	s.ConnectTimeoutS = 1
	s.Headers = map[string]string{"X-Test": "sse"}
	c := dial(t, s, nil)
	// The SSE stream must stay open after the connect timeout ends.
	time.Sleep(1200 * time.Millisecond)
	out, err := c.Call(ctx, "echo", json.RawMessage(`{"text":"over sse"}`))
	if err != nil || out != "over sse" {
		t.Fatal(out, err)
	}
	if hdr() != "sse" {
		t.Fatal("headers not sent", hdr())
	}
}

func TestCallTimeout(t *testing.T) {
	s := stdioServer(t)
	s.TimeoutS = 1
	c := dial(t, s, nil)
	start := time.Now()
	_, err := c.Call(ctx, "sleep", json.RawMessage(`{"seconds":3}`))
	if err == nil || !strings.Contains(err.Error(), "timed out after 1s") {
		t.Fatal(err)
	}
	if time.Since(start) > 2500*time.Millisecond {
		t.Fatal("the timeout did not stop the call", time.Since(start))
	}
	// The connection still works after a timeout.
	if out, err := c.Call(ctx, "echo", json.RawMessage(`{"text":"after"}`)); err != nil || out != "after" {
		t.Fatal(out, err)
	}
}

func TestErrorTextRedacted(t *testing.T) {
	srv, _ := httpServer(t, false)
	s := config.DefaultMCPServer()
	s.URL = srv.URL
	c := dial(t, s, nil)
	_, err := c.Call(ctx, "fail", nil)
	if err == nil || strings.Contains(err.Error(), "sk-abcdefghijklmnopqrstuv") || !strings.Contains(err.Error(), "upstream refused") {
		t.Fatal(err)
	}
	// The stdio server gives the same error.
	c2 := dial(t, stdioServer(t), nil)
	_, err = c2.Call(ctx, "fail", nil)
	if err == nil || strings.Contains(err.Error(), "sk-abcdefghijklmnopqrstuv") {
		t.Fatal(err)
	}
}

func TestErrorResultIsRemote(t *testing.T) {
	srv, _ := httpServer(t, false)
	s := config.DefaultMCPServer()
	s.URL = srv.URL
	c := dial(t, s, nil)
	_, err := c.Call(ctx, "fail", nil)
	var re *tools.RemoteError
	if !errors.As(err, &re) || strings.Contains(re.Text, "sk-abcdefghijklmnopqrstuv") || !strings.Contains(re.Text, "upstream refused") {
		t.Fatal(err)
	}
}

func TestErrorTextRedactsOwnValues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad key "+r.Header.Get("X-Api"), http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	s := config.DefaultMCPServer()
	s.URL = srv.URL
	s.ConnectTimeoutS = 5
	s.Headers = map[string]string{"X-Api": "plainsecretvalue123"}
	_, err := Dial(ctx, "bad", s, nil, nil)
	if err == nil || strings.Contains(err.Error(), "plainsecretvalue123") {
		t.Fatal(err)
	}
}

func TestContentParts(t *testing.T) {
	srv, _ := httpServer(t, false)
	s := config.DefaultMCPServer()
	s.URL = srv.URL
	c := dial(t, s, nil)
	out, err := c.Call(ctx, "mixed", nil)
	if err != nil || !strings.HasPrefix(out, "one\n") || !strings.HasSuffix(out, "\ntwo") || !strings.Contains(out, "image/png") {
		t.Fatal(out, err)
	}
	out, err = c.Call(ctx, "structured", nil)
	if err != nil || strings.ReplaceAll(out, " ", "") != `{"n":7}` {
		t.Fatal(out, err)
	}
}

func TestConnectTimeout(t *testing.T) {
	// A stdio command that never answers the handshake.
	s := config.DefaultMCPServer()
	s.Command = []string{"sleep", "30"}
	s.ConnectTimeoutS = 1
	start := time.Now()
	_, err := Dial(ctx, "slow", s, os.Environ(), nil)
	if err == nil || !strings.Contains(err.Error(), "timed out after 1s") {
		t.Fatal(err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("connect timeout too slow", time.Since(start))
	}
}

func TestDialErrors(t *testing.T) {
	for name, s := range map[string]config.MCPServer{
		"none":      {},
		"both":      {Command: []string{"x"}, URL: "http://127.0.0.1:1"},
		"transport": {URL: "http://127.0.0.1:1", Transport: "websocket"},
		"missing":   {Command: []string{"/no/such/binary-tether"}},
	} {
		if c, err := Dial(ctx, name, s, nil, nil); err == nil {
			c.Close()
			t.Fatal(name)
		}
	}
}

func TestCloseKillsProcessGroup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses /proc")
	}
	c, err := Dial(ctx, "spawn", stdioServer(t), os.Environ(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Call(ctx, "spawn", nil)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(out)
	if err != nil {
		t.Fatal(out)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal("second Close", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		b, err := os.ReadFile("/proc/" + out + "/stat")
		// A missing entry or a zombie means the process is dead.
		if err != nil || procState(string(b)) == "Z" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child %d of the MCP server is still alive", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := c.Call(ctx, "echo", json.RawMessage(`{"text":"x"}`)); err == nil {
		t.Fatal("call after Close must fail")
	}
}

// procState returns the state field of /proc/<pid>/stat.
func procState(stat string) string {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 || i+2 >= len(stat) {
		return ""
	}
	return stat[i+2 : i+3]
}

func TestDialErrorShowsStderrRedacted(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	s := config.DefaultMCPServer()
	s.Command = []string{"sh", "-c", "echo boom token=$X >&2; exit 3"}
	s.Env = map[string]string{"X": "plainsecretvalue123"}
	s.ConnectTimeoutS = 5
	_, err := Dial(ctx, "sh", s, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), "plainsecretvalue123") {
		t.Fatal(err)
	}
}

// recordServer starts a server that records the headers of its last request. A non-empty
// redirect sends each request on to redirect with the same path.
func recordServer(t *testing.T, redirect string) (*httptest.Server, func() http.Header) {
	t.Helper()
	var (
		mu  sync.Mutex
		hdr http.Header
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hdr = r.Header.Clone()
		mu.Unlock()
		if redirect != "" {
			http.Redirect(w, r, redirect+r.URL.Path, http.StatusTemporaryRedirect)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() http.Header { mu.Lock(); defer mu.Unlock(); return hdr }
}

func TestOriginOf(t *testing.T) {
	for raw, want := range map[string]string{
		"https://A":            "https://a:443",
		"https://a:443/x?y=1":  "https://a:443",
		"http://Example.COM/p": "http://example.com:80",
		"http://a:8080":        "http://a:8080",
		"http://[::1]:9/":      "http://[::1]:9",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := originOf(u); got != want {
			t.Errorf("originOf(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestHeaderTransportRedirect(t *testing.T) {
	b, hdrB := recordServer(t, "")
	a, hdrA := recordServer(t, b.URL)
	var buf bytes.Buffer
	ht, err := newHeaderTransport(a.URL, map[string]string{"X-Test": "hello", "Authorization": "Bearer s3cret"},
		false, http.DefaultTransport, slog.New(slog.NewTextHandler(&buf, nil)), "test")
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Transport: ht}
	for range 2 {
		resp, err := hc.Get(a.URL + "/mcp")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if h := hdrA(); h.Get("X-Test") != "hello" || h.Get("Authorization") != "Bearer s3cret" {
		t.Fatal("server A must get all configured headers", h)
	}
	if h := hdrB(); h.Get("X-Test") != "" || h.Get("Authorization") != "" {
		t.Fatal("server B must get no configured header", h)
	}
	bURL, _ := url.Parse(b.URL)
	if n := strings.Count(buf.String(), "origin="+originOf(bURL)); n != 1 {
		t.Fatalf("want one warning that names %s, got %d: %s", originOf(bURL), n, buf.String())
	}
}

func TestHeaderTransportSSEEndpoint(t *testing.T) {
	a, _ := recordServer(t, "")
	b, hdrB := recordServer(t, "")
	c, hdrC := recordServer(t, "")
	hdrs := map[string]string{"X-Test": "sse"}
	do := func(hc *http.Client, method, u string) {
		t.Helper()
		req, err := http.NewRequest(method, u, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	ht, err := newHeaderTransport(a.URL, hdrs, true, http.DefaultTransport, slog.New(slog.DiscardHandler), "test")
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Transport: ht}
	do(hc, http.MethodGet, a.URL)
	// The first POST of the SSE session goes to the URL of the endpoint event.
	do(hc, http.MethodPost, b.URL+"/?sessionid=1")
	if hdrB().Get("X-Test") != "sse" {
		t.Fatal("the endpoint origin must get the headers")
	}
	do(hc, http.MethodPost, c.URL)
	if hdrC().Get("X-Test") != "" {
		t.Fatal("only the first POST names the endpoint")
	}
	do(hc, http.MethodPost, b.URL+"/?sessionid=1")
	if hdrB().Get("X-Test") != "sse" {
		t.Fatal("the endpoint origin must stay trusted")
	}
	// The Streamable HTTP transport learns no endpoint.
	plain, err := newHeaderTransport(a.URL, hdrs, false, http.DefaultTransport, slog.New(slog.DiscardHandler), "test")
	if err != nil {
		t.Fatal(err)
	}
	d, hdrD := recordServer(t, "")
	do(&http.Client{Transport: plain}, http.MethodPost, d.URL)
	if hdrD().Get("X-Test") != "" {
		t.Fatal("a POST to another origin must get no configured header")
	}
}

// TestHeaderTransportNoLatchAfterRedirect: the SSE GET to A is redirected to B, which
// is not trusted. The first POST to B must not make B trusted.
func TestHeaderTransportNoLatchAfterRedirect(t *testing.T) {
	b, hdrB := recordServer(t, "")
	a, _ := recordServer(t, b.URL)
	var buf bytes.Buffer
	ht, err := newHeaderTransport(a.URL, map[string]string{"X-Test": "sse"}, true,
		http.DefaultTransport, slog.New(slog.NewTextHandler(&buf, nil)), "test")
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Transport: ht}
	do := func(method, u string) {
		t.Helper()
		req, err := http.NewRequest(method, u, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	do(http.MethodGet, a.URL+"/sse")
	do(http.MethodPost, b.URL+"/?sessionid=1")
	if hdrB().Get("X-Test") != "" {
		t.Fatal("the origin of a redirect must not become trusted")
	}
	bURL, _ := url.Parse(b.URL)
	if n := strings.Count(buf.String(), "origin="+originOf(bURL)); n != 1 {
		t.Fatalf("want one warning that names %s, got %d: %s", originOf(bURL), n, buf.String())
	}
	do(http.MethodPost, b.URL+"/?sessionid=1")
	if hdrB().Get("X-Test") != "" {
		t.Fatal("the origin of a redirect must stay not trusted")
	}
}

// TestHeaderTransportSameOriginRedirectKeepsLatch: /sse redirects to /sse/ on the same
// origin. The first POST to the endpoint origin C is still trusted.
func TestHeaderTransportSameOriginRedirectKeepsLatch(t *testing.T) {
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sse" {
			http.Redirect(w, r, "/sse/", http.StatusTemporaryRedirect)
		}
	}))
	t.Cleanup(a.Close)
	c, hdrC := recordServer(t, "")
	ht, err := newHeaderTransport(a.URL, map[string]string{"X-Test": "sse"}, true,
		http.DefaultTransport, slog.New(slog.DiscardHandler), "test")
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Transport: ht}
	do := func(method, u string) {
		t.Helper()
		req, err := http.NewRequest(method, u, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	do(http.MethodGet, a.URL+"/sse")
	do(http.MethodPost, c.URL+"/?sessionid=1")
	if hdrC().Get("X-Test") != "sse" {
		t.Fatal("a same-origin redirect must keep the endpoint latch")
	}
}

// TestSSEEndpointOtherOrigin runs the real SDK. Server A serves only the stream: it copies the
// stream of server B and gives an absolute endpoint URL on B, so the POSTs go to another origin.
func TestSSEEndpointOtherOrigin(t *testing.T) {
	srvB, hdrB := httpServer(t, true)
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, srvB.URL, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header.Set("Accept", "text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		br := bufio.NewReader(resp.Body)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			if rest, ok := strings.CutPrefix(line, "data: /"); ok {
				line = "data: " + srvB.URL + "/" + rest
			}
			io.WriteString(w, line)
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(srvA.Close)
	s := config.DefaultMCPServer()
	s.URL, s.Transport = srvA.URL, "sse"
	s.TimeoutS, s.ConnectTimeoutS = 10, 10
	s.Headers = map[string]string{"X-Test": "sse"}
	c := dial(t, s, nil)
	out, err := c.Call(ctx, "echo", json.RawMessage(`{"text":"via endpoint"}`))
	if err != nil || out != "via endpoint" {
		t.Fatal(out, err)
	}
	if hdrB() != "sse" {
		t.Fatal("the endpoint origin must get the headers", hdrB())
	}
}

func TestHeaderTransportNoHeadersNoWarning(t *testing.T) {
	b, _ := recordServer(t, "")
	a, _ := recordServer(t, b.URL)
	var buf bytes.Buffer
	ht, err := newHeaderTransport(a.URL, nil, false, http.DefaultTransport,
		slog.New(slog.NewTextHandler(&buf, nil)), "test")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: ht}).Get(a.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if buf.Len() != 0 {
		t.Fatalf("want no log for a server without headers, got: %s", buf.String())
	}
}

// hintServer starts an in-process MCP server over HTTP. Its tools have these hints: lookup is
// read-only, wipe is destructive, and plain has no annotations.
func hintServer(t *testing.T) *httptest.Server {
	t.Helper()
	yes := true
	s := sdk.NewServer(&sdk.Implementation{Name: "hints", Version: "v0.0.1"}, nil)
	ok := func(context.Context, *sdk.CallToolRequest, none) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil, nil
	}
	sdk.AddTool(s, &sdk.Tool{Name: "lookup", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}}, ok)
	sdk.AddTool(s, &sdk.Tool{Name: "wipe", Annotations: &sdk.ToolAnnotations{DestructiveHint: &yes}}, ok)
	sdk.AddTool(s, &sdk.Tool{Name: "plain"}, ok)
	srv := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil))
	t.Cleanup(srv.Close)
	return srv
}

func TestListToolsKeepsHints(t *testing.T) {
	s := config.DefaultMCPServer()
	s.URL = hintServer(t).URL
	defs, err := dial(t, s, nil).ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ToolDef{}
	for _, d := range defs {
		got[d.Name] = d
	}
	if d := got["lookup"]; !d.ReadOnly || d.Destructive != nil {
		t.Fatalf("lookup: %+v", d)
	}
	if d := got["wipe"]; d.ReadOnly || d.Destructive == nil || !*d.Destructive {
		t.Fatalf("wipe: %+v", d)
	}
	if d := got["plain"]; d.ReadOnly || d.Destructive != nil {
		t.Fatalf("plain: %+v", d)
	}
}

func TestCallKeepsErrorChain(t *testing.T) {
	srv, _ := httpServer(t, false)
	s := config.DefaultMCPServer()
	s.URL = srv.URL
	c := dial(t, s, nil)
	_, err := c.Call(ctx, "nope", nil)
	var we *jsonrpc.Error
	if !errors.As(err, &we) || we.Code != jsonrpc.CodeInvalidParams ||
		!strings.HasPrefix(err.Error(), "mcp test: call nope: ") || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatal(err)
	}
	st := stdioServer(t)
	st.TimeoutS = 1
	c2 := dial(t, st, nil)
	_, err = c2.Call(ctx, "sleep", json.RawMessage(`{"seconds":3}`))
	if !errors.Is(err, context.DeadlineExceeded) || err.Error() != "mcp test: call sleep timed out after 1s" {
		t.Fatal(err)
	}
}

// TestRejectedCallKeepsCause checks the real error chain of a streamable HTTP call when the
// server closes the connection after it reads the request. The SDK wraps the cause in a
// "rejected by transport" error. The cause must decide the fault, not the wrapper.
func TestRejectedCallKeepsCause(t *testing.T) {
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return newTestServer() }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"tools/call"`)) {
			// The server got the request. The connection closes before the response.
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s := config.DefaultMCPServer()
	s.URL = srv.URL
	c := dial(t, s, nil)
	_, err := c.Call(ctx, "echo", json.RawMessage(`{"text":"hi"}`))
	var we *jsonrpc.Error
	if err == nil || !errors.As(err, &we) || we.Code != -32005 || !errors.Is(err, io.EOF) {
		t.Fatalf("%v (%T)", err, err)
	}
	if f := callFault("test", "echo", ClassWrite, err); f != faultBroken {
		t.Fatal("write:", f)
	}
	if f := callFault("test", "echo", ClassRead, err); f != faultBroken {
		t.Fatal("read:", f)
	}
}

// A launcher such as npx starts the server as its child. The child gets the score only when
// the client writes it before the child starts, thus before the handshake.
func TestServerOfALauncherGetsTheStopScore(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the score is in /proc")
	}
	s := stdioServer(t)
	// The last "true" stops the shell from replacing itself with the server.
	s.Command = []string{"sh", "-c", `sleep 0.3; "$0"; true`, s.Command[0]}
	c := dial(t, s, nil)
	// The tool "spawn" returns the pid of a child of the server, which has the score of the server.
	pid, err := c.Call(ctx, "spawn", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("/proc/" + pid + "/oom_score_adj")
	if err != nil || strings.TrimSpace(string(b)) != "1000" {
		t.Fatalf("the server has the score %q, want 1000 (%v)", b, err)
	}
}
