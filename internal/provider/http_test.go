package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// bodyServer starts a fake server that answers each request with code and
// body.
func bodyServer(t *testing.T, code int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestClassifyHTTPCodes pins the class of each status that postJSON returns.
func TestClassifyHTTPCodes(t *testing.T) {
	cases := []struct {
		code int
		body string
		want Class
	}{
		{503, "", ClassRetry}, {429, "", ClassRetry}, {401, "bad key", ClassNextEntry}, {402, "no credit", ClassNoCredit},
		{403, "plan denied", ClassNextEntry}, {408, "timeout", ClassRetry},
		{400, `{"error":"Your credit balance is too low"}`, ClassNoCredit},
		{400, `{"code":"Arrearage"}`, ClassNoCredit},
		{400, "you hit your SPEND LIMIT", ClassQuota},
		{400, "insufficient balance", ClassNoCredit}, {400, "insufficient_quota", ClassNoCredit},
		{400, "bad request", ClassStop}, {404, "", ClassStop}, {413, "", ClassStop}, {422, "", ClassStop},
	}
	for _, c := range cases {
		srv := bodyServer(t, c.code, c.body)
		_, err := NewOpenAI("p", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
		if got := Classify(err, VendorNone); got != c.want {
			t.Errorf("%d %q: class %v, want %v, err %v", c.code, c.body, got, c.want, err)
		}
	}
}

func TestHTTPStatusErrorBodyIsRedacted(t *testing.T) {
	const key = "sk-secret-key"
	srv := bodyServer(t, 400, "bad key "+key+"\nline two")
	_, err := NewOpenAI("p", srv.URL, key, "m", srv.Client()).Stream(ctx, Request{})
	var se *HTTPStatusError
	if !errors.As(err, &se) {
		t.Fatal(err)
	}
	if strings.Contains(se.Body, key) || se.Body != "bad key [REDACTED] line two" {
		t.Fatalf("%q", se.Body)
	}
	if se.Error() != "HTTP 400" {
		t.Fatal(se.Error())
	}
}

// A transport failure wraps ErrConnection and ErrBeforeFirstByte. A bad status and an
// unusable entry do not wrap ErrConnection.
func TestConnectionErrorIsErrConnection(t *testing.T) {
	srv := bodyServer(t, 503, "down")
	_, err := NewOpenAI("p", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
	if errors.Is(err, ErrBeforeFirstByte) || errors.Is(err, ErrConnection) {
		t.Fatal(err)
	}
	url := srv.URL
	srv.Close()
	_, err = NewOpenAI("p", url, "k", "m", http.DefaultClient).Stream(ctx, Request{})
	if !errors.Is(err, ErrBeforeFirstByte) || !errors.Is(err, ErrConnection) {
		t.Fatal(err)
	}
	u := &unusable{name: "x", reason: "no key"}
	if _, err := u.Stream(ctx, Request{}); errors.Is(err, ErrConnection) {
		t.Fatal(err)
	}
}

// retryNow is the fixed clock of the parser tests.
var retryNow = time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

// hdr returns a header with the pairs k1, v1, k2, v2, and so on.
func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestParseRetryAfter(t *testing.T) {
	cases := []struct {
		name string
		h    http.Header
		want time.Duration
	}{
		{"ms", hdr("retry-after-ms", "1500"), 1500 * time.Millisecond},
		{"ms before seconds", hdr("retry-after-ms", "1500", "Retry-After", "9"), 1500 * time.Millisecond},
		{"bad ms, then seconds", hdr("retry-after-ms", "abc", "Retry-After", "7"), 7 * time.Second},
		{"seconds", hdr("Retry-After", "5"), 5 * time.Second},
		{"long seconds", hdr("Retry-After", "120"), 120 * time.Second},
		{"date", hdr("Retry-After", retryNow.Add(30*time.Second).Format(http.TimeFormat)), 30 * time.Second},
		{"past date", hdr("Retry-After", retryNow.Add(-time.Minute).Format(http.TimeFormat)), 0},
		{"bad", hdr("Retry-After", "soon"), 0},
		{"nan", hdr("Retry-After", "NaN"), 0},
		{"zero", hdr("Retry-After", "0"), 0},
		{"negative", hdr("Retry-After", "-5"), 0},
		{"absent", hdr(), 0},
	}
	for _, c := range cases {
		if got := parseRetryAfter(c.h, retryNow); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// A huge value must not overflow into a negative wait.
func TestParseRetryAfterHugeValue(t *testing.T) {
	for _, h := range []http.Header{
		hdr("retry-after-ms", "9223372036854775807"),
		hdr("retry-after-ms", "99999999999999999999999"),
		hdr("Retry-After", "9223372036854775807"),
		hdr("Retry-After", "99999999999999999999999"),
		hdr("Retry-After", "1e300"),
		hdr("Retry-After", time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC).Format(http.TimeFormat)),
	} {
		if got := parseRetryAfter(h, retryNow); got != maxRetryAfter || got <= 0 {
			t.Errorf("%v: got %v, want %v", h, got, maxRetryAfter)
		}
	}
}

func TestParseProviderCode(t *testing.T) {
	cases := []struct{ body, want string }{
		{`{"error":{"code":"1302","message":"Rate limit reached"}}`, "1302"},
		{`{"error":{"code":1308,"message":"Usage limit reached"}}`, "1308"},
		{`{ "error" : { "code" : "1305" , "message" : "busy" } }`, "1305"},
		{`upstream error: {"code" :  1305 , "msg": "busy"`, "1305"},
		{`{"error":{"code":"1310","message":"Weekly/Monthly Limit Exhausted. Your limit will reset at 2026-12-01 00:`, "1310"},
		{`{"code":"1113","msg":"Insufficient balance"}`, "1113"},
		{`{"error":{"code":"rate_limit_exceeded"}}`, ""},
		{`{"error":{"code":null}}`, ""},
		{`{"code": 12345}`, ""},
		{`{"error":{"message":"bad"}}`, ""},
		{`plain text`, ""},
	}
	for _, c := range cases {
		if got := parseProviderCode([]byte(c.body)); got != c.want {
			t.Errorf("%q: got %q, want %q", c.body, got, c.want)
		}
	}
}

func TestParseResetAt(t *testing.T) {
	cases := []struct {
		msg  string
		want time.Time
	}{
		{"Usage limit reached for 5 hour. Your limit will reset at 2026-11-25 18:40:00",
			time.Date(2026, 11, 25, 10, 40, 0, 0, time.UTC)},
		{`{"error":{"code":"1308","message":"Your limit will reset at 2026-11-25 18:40:00"}}`,
			time.Date(2026, 11, 25, 10, 40, 0, 0, time.UTC)},
		{"Resets at 2026-11-25T12:00:00Z.", time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)},
		{"Resets at 2026-11-25T20:00:00+08:00", time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)},
		{"Resets at 2026-11-25 10:40:00 UTC", time.Date(2026, 11, 25, 10, 40, 0, 0, time.UTC)},
		{"Resets at 2026-11-25 10:40:00 GMT.", time.Date(2026, 11, 25, 10, 40, 0, 0, time.UTC)},
		{"Resets at 2026-11-25 18:40:00 +08:00", time.Date(2026, 11, 25, 10, 40, 0, 0, time.UTC)},
		{"Resets at 2026-11-25 10:40:00+0000", time.Date(2026, 11, 25, 10, 40, 0, 0, time.UTC)},
		{"Resets at 2026-11-25 18:40:00. Try again later", time.Date(2026, 11, 25, 10, 40, 0, 0, time.UTC)},
		{"Resets at 2026-11-25 18:40:00 (Beijing time)", time.Date(2026, 11, 25, 10, 40, 0, 0, time.UTC)},
		{"Resets at 2026-11-25 18:40:00 CST", time.Time{}}, // a zone name that is not known
		{fmt.Sprintf("Your limit will reset at %d", retryNow.Add(time.Hour).Unix()), retryNow.Add(time.Hour)},
		{fmt.Sprintf("Resets at %d.", retryNow.Add(2*time.Hour).UnixMilli()), retryNow.Add(2 * time.Hour)},
		{"Your limit will reset soon", time.Time{}},
		{"Resets at tomorrow", time.Time{}},
		{"Resets at 2026-11-25 08:00:00", time.Time{}}, // in the past
		{"Resets at 2026-12-10 00:00:00", time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)},
		{"Resets at 2026-12-28 00:00:00 UTC", time.Time{}}, // more than 32 days ahead
		{"Rate limit reached", time.Time{}},
		{`{"type":"error","error":{"type":"BudgetLimitError","message":"A budget policy for this model has been reached"},"metadata":{"coverage":"all","resetsAt":"2026-11-25T12:00:00Z"}}`,
			time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)},
		{`{"metadata": {"resetsAt": "2026-11-25T20:00:00+08:00"}}`, time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)},
		{`{"metadata":{"resetsAt":"2026-11-25T08:00:00Z"}}`, time.Time{}}, // in the past
		{`{"metadata":{"resetsAt":"soon"}}`, time.Time{}},
	}
	for _, c := range cases {
		if got := parseResetAt(c.msg, retryNow); !got.Equal(c.want) {
			t.Errorf("%q: got %v, want %v", c.msg, got, c.want)
		}
	}
}

// postJSON fills the retry fields of the status error from the header and the raw body.
func TestStatusErrorRetryFields(t *testing.T) {
	reset := time.Now().Add(2 * time.Hour).Unix()
	body := fmt.Sprintf(`{"error":{"code":"1308","message":"Usage limit reached. Your limit will reset at %d"}}`, reset)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(429)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	_, err := NewOpenAI("p", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
	se, ok := errors.AsType[*HTTPStatusError](err)
	if !ok || errors.Is(err, ErrBeforeFirstByte) {
		t.Fatal(err)
	}
	if se.Code != 429 || se.RetryAfter != 30*time.Second || se.ProviderCode != "1308" || se.ResetAt.Unix() != reset {
		t.Fatalf("%+v", se)
	}
	// A body with no code and no reset time leaves the fields empty.
	srv2 := bodyServer(t, 503, "down")
	_, err = NewOpenAI("p", srv2.URL, "k", "m", srv2.Client()).Stream(ctx, Request{})
	se, ok = errors.AsType[*HTTPStatusError](err)
	if !ok || se.RetryAfter != 0 || se.ProviderCode != "" || !se.ResetAt.IsZero() {
		t.Fatalf("%+v %v", se, err)
	}
}

func TestResetOf(t *testing.T) {
	unix := func(d time.Duration) string { return fmt.Sprint(retryNow.Add(d).Unix()) }
	ms := func(d time.Duration) string { return fmt.Sprint(retryNow.Add(d).UnixMilli()) }
	const h1 = time.Hour
	cases := []struct {
		name string
		h    http.Header
		body string
		want time.Duration // the distance from retryNow, 0 for the zero time
		src  ResetSource
	}{
		{"resetsAt, RFC 3339", nil, `{"metadata":{"resetsAt":"2026-11-25T11:00:00Z"}}`, h1, ResetBody},
		{"resets_at, Unix seconds", nil, `{"error":{"resets_at":` + unix(h1) + `}}`, h1, ResetBody},
		{"reset_at, Unix ms in a string", nil, `{"reset_at": "` + ms(h1) + `"}`, h1, ResetBody},
		{"a cut body", nil, `{"error":{"resets_at":"2026-11-25T11:00:00Z","message":"You have rea`, h1, ResetBody},
		{"the first field is in the past", nil, `{"reset_at":"2026-11-25T09:00:00Z","resets_at":"2026-11-25T11:00:00Z"}`, h1, ResetBody},
		{"null, then a text", nil, `{"resets_at":null,"message":"Your limit will reset at 2026-11-25 11:00:00 UTC"}`, h1, ResetBody},
		{"regain access", nil, `You have reached your specified API usage limits. You will regain access on 2026-12-01 at 00:00 UTC.`, 134 * h1, ResetBody},
		{"the body wins", hdr("Retry-After", "120", "X-RateLimit-Reset", unix(3*h1)), `{"resets_at":` + unix(h1) + `}`, h1, ResetBody},
		{"a body in the past, then the header", hdr("Retry-After", "120"), `{"resets_at":` + unix(-h1) + `}`, 2 * time.Minute, ResetRetryAfter},
		{"Retry-After", hdr("Retry-After", "7200", "X-RateLimit-Reset", unix(h1)), "", 2 * h1, ResetRetryAfter},
		{"retry-after-ms", hdr("retry-after-ms", "90000"), "", 90 * time.Second, ResetRetryAfter},
		{"Retry-After over 24 h", hdr("Retry-After", "432000"), "", 120 * h1, ResetRetryAfter},
		{"X-RateLimit-Reset, seconds", hdr("X-RateLimit-Reset", unix(h1)), "", h1, ResetRateHeader},
		{"X-RateLimit-Reset, ms", hdr("X-RateLimit-Reset", ms(h1)), "", h1, ResetRateHeader},
		{"31 days", nil, `{"resets_at":` + unix(31*24*h1) + `}`, 31 * 24 * h1, ResetBody},
		{"33 days, body", nil, `{"resets_at":` + unix(33*24*h1) + `}`, 0, ResetNone},
		{"33 days, Retry-After", hdr("Retry-After", "2851200"), "", 0, ResetNone},
		{"33 days, X-RateLimit-Reset", hdr("X-RateLimit-Reset", unix(33*24*h1)), "", 0, ResetNone},
		{"the token headers are not read", hdr("x-ratelimit-reset-requests", "1s", "x-ratelimit-reset-tokens", "6m0s",
			"anthropic-ratelimit-requests-reset", "2026-11-25T11:00:00Z"), "", 0, ResetNone},
		{"nothing", nil, "", 0, ResetNone},
	}
	for _, c := range cases {
		at, src := resetOf(c.h, []byte(c.body), retryNow)
		want := time.Time{}
		if c.want != 0 {
			want = retryNow.Add(c.want)
		}
		if !at.Equal(want) || src != c.src {
			t.Errorf("%s: got %v %v, want %v %v", c.name, at, src, want, c.src)
		}
	}
}

// A hostile value gives no known reset, no overflow, and no panic.
func TestResetOfHostileValues(t *testing.T) {
	for _, v := range []string{"-1", "-9223372036854775808", "0", "99999999999999999999", "9223372036854775807", "NaN", "Infinity", "1e300", ""} {
		for name, in := range map[string]struct {
			h    http.Header
			body string
		}{
			"number":            {nil, `{"resets_at":` + v + `}`},
			"string":            {nil, `{"resetsAt":"` + v + `"}`},
			"text":              {nil, "Your limit will reset at " + v},
			"Retry-After":       {hdr("Retry-After", v), ""},
			"retry-after-ms":    {hdr("retry-after-ms", v), ""},
			"X-RateLimit-Reset": {hdr("X-RateLimit-Reset", v), ""},
		} {
			if at, src := resetOf(in.h, []byte(in.body), retryNow); !at.IsZero() || src != ResetNone {
				t.Errorf("%s %q: got %v %v", name, v, at, src)
			}
		}
	}
}

// postJSON stores the reset, its source, the wait, and X-Should-Retry. X-RateLimit-Reset
// counts only on a 429.
func TestStatusErrorResetFields(t *testing.T) {
	reset := fmt.Sprint(time.Now().Add(2 * time.Hour).Unix())
	for _, c := range []struct {
		name    string
		code    int
		h       http.Header
		src     ResetSource
		wait    time.Duration
		noRetry bool
	}{
		{"Retry-After", 429, hdr("Retry-After", "7200"), ResetRetryAfter, 2 * time.Hour, false},
		{"X-RateLimit-Reset on a 429", 429, hdr("X-RateLimit-Reset", reset), ResetRateHeader, 2 * time.Hour, false},
		{"X-RateLimit-Reset on a 403", 403, hdr("X-RateLimit-Reset", reset), ResetNone, 0, false},
		{"X-Should-Retry", 429, hdr("X-Should-Retry", "False"), ResetNone, 0, true},
		{"X-Should-Retry: true", 429, hdr("X-Should-Retry", "true"), ResetNone, 0, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			for k := range c.h {
				w.Header().Set(k, c.h.Get(k))
			}
			w.WriteHeader(c.code)
		}))
		t.Cleanup(srv.Close)
		_, err := NewOpenAI("p", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
		se, ok := errors.AsType[*HTTPStatusError](err)
		if !ok {
			t.Fatal(c.name, err)
		}
		if diff := c.wait - se.Wait; se.ResetSource != c.src || se.NoRetry != c.noRetry || diff < 0 || diff > 5*time.Second ||
			se.ResetAt.IsZero() != (c.src == ResetNone) {
			t.Errorf("%s: %+v", c.name, se)
		}
	}
}

// A server that never sends headers gives ErrHeaderTimeout. A refused connection and the end
// of the context do not.
func TestHeaderTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	const key = "sk-secret-key"
	hc := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 50 * time.Millisecond}}
	_, err := NewOpenAI("p", srv.URL, key, "m", hc).Stream(ctx, Request{})
	if !errors.Is(err, ErrHeaderTimeout) || !errors.Is(err, ErrBeforeFirstByte) || !errors.Is(err, ErrConnection) {
		t.Fatal(err)
	}
	if !strings.Contains(err.Error(), "timeout awaiting response headers") || strings.Contains(err.Error(), key) {
		t.Fatal(err)
	}
	// The raw transport error is not wrapped, because its URL can hold a key.
	if _, ok := errors.AsType[net.Error](err); ok {
		t.Fatal("the transport error is wrapped:", err)
	}
	// A refused connection.
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	if _, err := NewOpenAI("p", url, "k", "m", hc).Stream(ctx, Request{}); errors.Is(err, ErrHeaderTimeout) || !errors.Is(err, ErrConnection) {
		t.Fatal(err)
	}
	// The end of the context.
	slow := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 10 * time.Second}}
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := NewOpenAI("p", srv.URL, "k", "m", slow).Stream(cctx, Request{}); errors.Is(err, ErrHeaderTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

// TestUserAgent checks that a chat call (postJSON) and a list call (getJSON) send the user
// agent of the package: tether-agent by default, and the value of SetUserAgent after a set.
func TestUserAgent(t *testing.T) {
	t.Cleanup(func() { SetUserAgent("") })
	var mu sync.Mutex
	got := map[string]string{} // the request path to the User-Agent header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got[r.URL.Path] = r.Header.Get("User-Agent")
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = io.WriteString(w, `{"data":[{"id":"gpt-5"}]}`)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	check := func(want string) {
		t.Helper()
		_, _ = NewOpenAI("p", srv.URL+"/v1", "k", "m", srv.Client()).Stream(ctx, Request{})
		_, _ = ListModels(ctx, "p", config.Provider{Format: "openai", BaseURL: srv.URL + "/v1", APIKey: "k"}, srv.Client())
		mu.Lock()
		defer mu.Unlock()
		for _, path := range []string{"/v1/chat/completions", "/v1/models"} {
			if got[path] != want {
				t.Errorf("%s: User-Agent %q, want %q", path, got[path], want)
			}
		}
	}
	check("tether-agent")
	SetUserAgent("tether-agent/1.2.3")
	check("tether-agent/1.2.3")
	SetUserAgent("")
	check("tether-agent")
}
