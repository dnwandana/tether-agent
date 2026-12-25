package provider

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// HTTPStatusError is the HTTP status of a failed provider call.
type HTTPStatusError struct {
	Code int
	// Body is the start of the response body on one line, with the API key
	// removed.
	Body string
	// RetryAfter is the wait from retry-after-ms or Retry-After. It is 0
	// when the header is absent, bad, zero, or in the past.
	RetryAfter time.Duration
	// ProviderCode is the business code from the body, for example 1308.
	// Classify uses it only on a Z.AI entry.
	ProviderCode string
	// ResetAt is the reset time from the body or from a header. It is the
	// zero time when the time is not known.
	ResetAt time.Time
	// ResetSource tells where ResetAt comes from.
	ResetSource ResetSource
	// Wait is ResetAt minus the time of the answer. It is 0 when the reset
	// time is not known.
	Wait time.Duration
	// NoRetry is true when the header X-Should-Retry is false.
	NoRetry bool
	// Billing is true when the first 2048 bytes of the body show an account with no credit.
	Billing bool
}

// Error returns the status as "HTTP <code>".
func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.Code)
}

// effortWords are the words of an HTTP 400 body that show that the
// provider rejects the effort field of the request.
var effortWords = []string{"effort", "reasoning", "thinking"}

// RejectsEffort returns true when err is an HTTP 400 whose body contains,
// without regard to case, "effort", "reasoning", or "thinking". The
// caller then can send the call again with no effort field.
func RejectsEffort(err error) bool {
	var se *HTTPStatusError
	if !errors.As(err, &se) || se.Code != 400 {
		return false
	}
	body := strings.ToLower(se.Body)
	for _, w := range effortWords {
		if strings.Contains(body, w) {
			return true
		}
	}
	return false
}

// isStatus returns true when err wraps an HTTPStatusError whose code is one of codes.
func isStatus(err error, codes ...int) bool {
	var se *HTTPStatusError
	return errors.As(err, &se) && slices.Contains(codes, se.Code)
}

// ShortCause returns a short cause for err: "HTTP <code>", "no
// connection", or "error". The cause goes into a chat reply, so it never
// carries the response body or the URL.
func ShortCause(err error) string {
	var se *HTTPStatusError
	if errors.As(err, &se) {
		return se.Error()
	}
	if errors.Is(err, ErrBeforeFirstByte) {
		return "no connection"
	}
	return "error"
}
