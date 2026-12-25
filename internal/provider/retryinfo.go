package provider

import (
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// HeaderTimeout is the time that the provider client waits for the response
// headers.
const HeaderTimeout = 300 * time.Second

// ErrHeaderTimeout shows that the server sent no response headers in time.
// postJSON wraps it with ErrBeforeFirstByte and ErrConnection.
var ErrHeaderTimeout = errors.New("provider sent no response headers in time")

// ResetSource tells where the reset time of a failed call comes from.
type ResetSource int

const (
	// ResetNone shows that the reset time is not known.
	ResetNone ResetSource = iota
	// ResetBody is a reset time from the response body.
	ResetBody
	// ResetRetryAfter is a reset time from retry-after-ms or Retry-After.
	ResetRetryAfter
	// ResetRateHeader is a reset time from X-RateLimit-Reset.
	ResetRateHeader
)

// maxRetryAfter is the largest wait that parseRetryAfter returns. resetOf treats a wait of
// this size as not known, because it can be a cut value.
const maxRetryAfter = 32 * 24 * time.Hour

// maxResetAhead is the largest distance to a reset time that resetOf and parseResetAt accept.
const maxResetAhead = 32 * 24 * time.Hour

// codeRE finds a four-digit business code in a body that is not valid JSON.
var codeRE = regexp.MustCompile(`"code"\s*:\s*"?(\d{4})(?:[^\d]|$)`)

// resetRE finds the text that comes after "reset at" or "resets at".
var resetRE = regexp.MustCompile(`(?i)resets? at\s+`)

// resetFieldRE finds a "resetsAt", "resets_at", or "reset_at" field of an error body, with
// or without quotes around the value. It is a pattern, because the body can be cut.
var resetFieldRE = regexp.MustCompile(`(?i)"(?:resetsAt|resets_at|reset_at)"\s*:\s*"?([^",}\]\s]+)`)

// regainRE finds the UTC date and time of a "regain access on" text.
var regainRE = regexp.MustCompile(`(?i)regain access on (\d{4}-\d{2}-\d{2}) at (\d{2}:\d{2}) UTC`)

// utc8 is the zone of a reset time that has no zone.
var utc8 = time.FixedZone("UTC+8", 8*60*60)

// zoneRE reads the zone after a time: UTC, GMT, or Z with an optional offset, or an offset
// with no name.
var zoneRE = regexp.MustCompile(`^(?:(?:UTC|GMT|Z)(?:([+-])(\d{1,2})(?::?(\d{2}))?)?|([+-])(\d{2}):?(\d{2}))(?:[^\w:]|$)`)

// zoneNameRE finds a zone name that zoneRE does not read, for example CST.
var zoneNameRE = regexp.MustCompile(`^[A-Z]{3,5}(?:[^\w]|$)`)

// zoneAfter returns the zone that s names at its start, after optional spaces. It returns
// UTC+8 when s names no zone. ok is false for a zone name that it cannot read.
func zoneAfter(s string) (loc *time.Location, ok bool) {
	s = strings.TrimLeft(s, " ")
	m := zoneRE.FindStringSubmatch(s)
	if m == nil {
		if zoneNameRE.MatchString(s) {
			return nil, false
		}
		return utc8, true
	}
	sign, hh, mm := m[1], m[2], m[3]
	if m[4] != "" {
		sign, hh, mm = m[4], m[5], m[6]
	}
	if sign == "" {
		return time.UTC, true
	}
	h, _ := strconv.Atoi(hh)
	mi, _ := strconv.Atoi(mm)
	if h > 14 || mi > 59 {
		return nil, false
	}
	off := (h*60 + mi) * 60
	if sign == "-" {
		off = -off
	}
	return time.FixedZone("", off), true
}

// isHeaderTimeout returns true when err is the timeout of the response
// headers of the HTTP transport.
func isHeaderTimeout(err error) bool {
	ne, ok := errors.AsType[net.Error](err)
	return ok && ne.Timeout() && strings.Contains(err.Error(), "timeout awaiting response headers")
}

// toDuration converts the number s of unit to a duration. It returns 0 for a bad, zero, or
// negative number. It clamps the number before the conversion, so a huge value cannot overflow.
func toDuration(s string, unit time.Duration) time.Duration {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0
	}
	if math.IsNaN(v) || v <= 0 {
		return 0
	}
	if v >= float64(maxRetryAfter/unit) {
		return maxRetryAfter
	}
	return time.Duration(v * float64(unit))
}

// parseRetryAfter returns the wait of the retry-after-ms or Retry-After
// header. It returns 0 when the header is absent, bad, zero, negative, or in
// the past. The result is at most maxRetryAfter.
func parseRetryAfter(h http.Header, now time.Time) time.Duration {
	if d := toDuration(h.Get("retry-after-ms"), time.Millisecond); d > 0 {
		return d
	}
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if d := toDuration(v, time.Second); d > 0 {
		return d
	}
	t, err := http.ParseTime(v)
	if err != nil {
		return 0
	}
	d := t.Sub(now)
	if d <= 0 {
		return 0
	}
	return min(d, maxRetryAfter)
}

// parseProviderCode returns the business code of an error body, or "". It
// reads error.code from JSON first. Else it searches the text, because the
// body can be cut.
func parseProviderCode(body []byte) string {
	var v struct {
		Error struct {
			Code json.RawMessage `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &v) == nil && len(v.Error.Code) > 0 {
		var s string
		if json.Unmarshal(v.Error.Code, &s) != nil {
			s = strings.TrimSpace(string(v.Error.Code))
		}
		if isDigits(s) {
			return s
		}
	}
	if m := codeRE.FindSubmatch(body); m != nil {
		return string(m[1])
	}
	return ""
}

// isDigits returns true when s is not empty and holds only ASCII digits.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// resetOf returns the reset time of a failed call and its source. The first source with a
// time after now and at most maxResetAhead after now wins: the body (see parseResetAt), then
// retry-after-ms or Retry-After, then X-RateLimit-Reset. With no such time, it returns the
// zero time and ResetNone. h can be nil. The caller drops ResetRateHeader for a status that
// is not 429.
func resetOf(h http.Header, body []byte, now time.Time) (at time.Time, src ResetSource) {
	if t := parseResetAt(string(body), now); !t.IsZero() {
		return t, ResetBody
	}
	if d := parseRetryAfter(h, now); d > 0 && d < maxRetryAfter {
		return now.Add(d), ResetRetryAfter
	}
	if t := unixTime(strings.TrimSpace(h.Get("X-RateLimit-Reset"))); inResetRange(t, now) {
		return t, ResetRateHeader
	}
	return time.Time{}, ResetNone
}

// inResetRange returns true when t is after now and at most maxResetAhead after now.
func inResetRange(t, now time.Time) bool {
	return t.After(now) && t.Sub(now) <= maxResetAhead
}

// unixTime returns the time of s in Unix seconds, or in Unix milliseconds when s has 13
// digits or more. It returns the zero time when s is not only digits or does not fit.
func unixTime(s string) time.Time {
	if !isDigits(s) {
		return time.Time{}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}
	}
	if len(s) >= 13 {
		return time.UnixMilli(n)
	}
	return time.Unix(n, 0)
}

// stampTime returns the time of s, which is an RFC 3339 time or a Unix time, else the zero
// time.
func stampTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return unixTime(s)
}

// parseResetAt returns the reset time that the body msg names, or the zero time. It reads,
// in order, each "resetsAt", "resets_at", or "reset_at" JSON field, the time after "reset
// at", and the time of "regain access on". It skips a time that is not after now or is more
// than maxResetAhead after now.
func parseResetAt(msg string, now time.Time) time.Time {
	for _, m := range resetFieldRE.FindAllStringSubmatch(msg, -1) {
		if t := stampTime(m[1]); inResetRange(t, now) {
			return t
		}
	}
	if t := resetTextTime(msg); inResetRange(t, now) {
		return t
	}
	if m := regainRE.FindStringSubmatch(msg); m != nil {
		if t, err := time.Parse("2006-01-02 15:04", m[1]+" "+m[2]); err == nil && inResetRange(t, now) {
			return t
		}
	}
	return time.Time{}
}

// resetTextTime returns the time that msg names after "reset at", or the zero time. A
// "2006-01-02 15:04:05" time uses the zone that follows it, else UTC+8. A zone name that it
// cannot read gives the zero time.
func resetTextTime(msg string) time.Time {
	loc := resetRE.FindStringIndex(msg)
	if loc == nil {
		return time.Time{}
	}
	rest := msg[loc[1]:]
	end := strings.IndexAny(rest, " \",;)")
	if end < 0 {
		end = len(rest)
	}
	token := strings.TrimRight(rest[:end], ".")
	if t, err := time.Parse(time.RFC3339, token); err == nil {
		return t
	}
	if len(rest) >= 19 {
		if zone, ok := zoneAfter(rest[19:]); ok {
			if t, err := time.ParseInLocation("2006-01-02 15:04:05", rest[:19], zone); err == nil {
				return t
			}
		}
	}
	return unixTime(token)
}
