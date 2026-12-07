package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/textutil"
)

// respondJSON writes v as JSON with the status.
func respondJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr writes the JSON body {"error": msg} with the status.
func writeErr(w http.ResponseWriter, status int, msg string) {
	respondJSON(w, status, map[string]string{"error": msg})
}

// decodeOptions sets the rules of decodeBody.
type decodeOptions struct {
	// AllowEmpty accepts a request with no body.
	AllowEmpty bool
	// BadText is the error text for a body that is not valid. It defaults to textBadBody.
	BadText string
}

// decodeBody reads at most max bytes of the body into v. On a failure it writes status 400
// and returns false.
func decodeBody(w http.ResponseWriter, r *http.Request, max int64, v any, o decodeOptions) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, max)).Decode(v)
	if err == nil || (o.AllowEmpty && errors.Is(err, io.EOF)) {
		return true
	}
	text := o.BadText
	if text == "" {
		text = textBadBody
	}
	writeErr(w, http.StatusBadRequest, text)
	return false
}

// queryInt parses the query value name as a non-negative number. An empty value gives def.
func queryInt(r *http.Request, name string, def int64) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("the value of %q is not a valid number", name)
	}
	return n, nil
}

// sentinels maps an error that has a fixed answer to its status and text. The cause never
// reaches the page.
var sentinels = []struct {
	err    error
	status int
	text   string
}{
	{sessions.ErrNotFound, http.StatusNotFound, "Not found."},
	{ErrTaskBusy, http.StatusConflict, ErrTaskBusy.Error()},
}

// fail writes the error body for err. A sentinel gives its fixed answer and no log line. Any
// other error gives 500 with the text masked by redact, and one Warn line. A nil log writes
// no line.
func fail(w http.ResponseWriter, log *slog.Logger, redact func(string) string, err error) {
	for _, s := range sentinels {
		if errors.Is(err, s.err) {
			writeErr(w, s.status, s.text)
			return
		}
	}
	if log != nil {
		log.Warn("dashboard: a route failed", "err", err)
	}
	writeErr(w, http.StatusInternalServerError, maskErr(redact, err))
}

// redactText returns s masked by redact. A nil redact keeps s.
func redactText(redact func(string) string, s string) string {
	if redact == nil {
		return s
	}
	return redact(s)
}

// maskErr returns the text of err for the page: masked by redact, then cut to 300 characters.
// A nil redact keeps the text.
func maskErr(redact func(string) string, err error) string {
	return textutil.CutRunes(redactText(redact, err.Error()), 300)
}
