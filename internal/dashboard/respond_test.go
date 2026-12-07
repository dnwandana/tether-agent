package dashboard

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/sessions"
)

func TestRespondJSON(t *testing.T) {
	w := httptest.NewRecorder()
	respondJSON(w, http.StatusCreated, map[string]int{"a": 1})
	if w.Code != 201 || w.Header().Get("Content-Type") != "application/json" || w.Body.String() != "{\"a\":1}\n" {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
}

func TestWriteErrMatchesAuthError(t *testing.T) {
	a, b := httptest.NewRecorder(), httptest.NewRecorder()
	writeErr(a, http.StatusBadRequest, "bad")
	authError(b, http.StatusBadRequest, "bad")
	if a.Code != b.Code || a.Body.String() != b.Body.String() || a.Body.String() != "{\"error\":\"bad\"}\n" {
		t.Fatal(a.Body.String(), b.Body.String())
	}
}

func TestDecodeBody(t *testing.T) {
	const badJSON = "The request body is not valid JSON."
	rows := []struct {
		name string
		body string
		max  int64
		opt  decodeOptions
		ok   bool
		text string
	}{
		{"empty", "", 1024, decodeOptions{}, false, badJSON},
		{"empty allowed", "", 1024, decodeOptions{AllowEmpty: true}, true, ""},
		{"broken allowed", "{", 1024, decodeOptions{AllowEmpty: true}, false, badJSON},
		{"broken own text", "{", 1024, decodeOptions{BadText: "Confirm the update."}, false, "Confirm the update."},
		{"valid", `{"x":1}`, 1024, decodeOptions{}, true, ""},
		{"too long", `{"x":"` + strings.Repeat("a", 1019) + `"}`, 1024, decodeOptions{}, false, badJSON},
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/", strings.NewReader(c.body))
			var v struct{ X int }
			if got := decodeBody(w, r, c.max, &v, c.opt); got != c.ok {
				t.Fatalf("ok = %v, want %v", got, c.ok)
			}
			if c.ok {
				if c.body == `{"x":1}` && v.X != 1 {
					t.Fatalf("x = %d", v.X)
				}
				return
			}
			want := fmt.Sprintf("{\"error\":%q}\n", c.text)
			if w.Code != 400 || w.Body.String() != want {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}

func TestQueryInt(t *testing.T) {
	const bad = `the value of "limit" is not a valid number`
	rows := []struct {
		url  string
		want int64
		err  string
	}{
		{"/?", 7, ""},
		{"/?limit=12", 12, ""},
		{"/?limit=-1", 0, bad},
		{"/?limit=x", 0, bad},
	}
	for _, c := range rows {
		got, err := queryInt(httptest.NewRequest("GET", c.url, nil), "limit", 7)
		if c.err == "" && (err != nil || got != c.want) {
			t.Fatalf("%s: %d, %v", c.url, got, err)
		}
		if c.err != "" && (err == nil || err.Error() != c.err) {
			t.Fatalf("%s: %v", c.url, err)
		}
	}
}

func TestFail(t *testing.T) {
	red := func(s string) string { return strings.ReplaceAll(s, "sk-test-123", "[secret]") }
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))

	w := httptest.NewRecorder()
	fail(w, log, red, fmt.Errorf("read: %w", sessions.ErrNotFound))
	if w.Code != 404 || w.Body.String() != "{\"error\":\"Not found.\"}\n" || buf.Len() != 0 {
		t.Fatal(w.Code, w.Body.String(), buf.String())
	}

	w = httptest.NewRecorder()
	fail(w, log, red, ErrTaskBusy)
	if w.Code != 409 || w.Body.String() != "{\"error\":\"A task of this kind runs now. Wait for its result.\"}\n" || buf.Len() != 0 {
		t.Fatal(w.Code, w.Body.String(), buf.String())
	}

	cause := errors.New("db: token sk-test-123 " + strings.Repeat("x", 400))
	w = httptest.NewRecorder()
	fail(w, log, red, cause)
	body := w.Body.String()
	if w.Code != 500 || !strings.Contains(body, "[secret]") || strings.Contains(body, "sk-test-123") {
		t.Fatal(w.Code, body)
	}
	if n := utf8.RuneCountInString(strings.TrimSuffix(strings.TrimPrefix(body, "{\"error\":\""), "\"}\n")); n != 300 {
		t.Fatalf("text has %d runes, want 300", n)
	}
	if strings.Count(buf.String(), "\n") != 1 {
		t.Fatalf("log lines: %q", buf.String())
	}

	w = httptest.NewRecorder()
	fail(w, nil, nil, cause)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "sk-test-123") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestRedactText(t *testing.T) {
	if redactText(nil, "a") != "a" || redactText(strings.ToUpper, "a") != "A" {
		t.Fatal("nil means no change")
	}
}
