package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// maxErrorBody is the number of bytes of an HTTP error body that goes into
// the error text.
const maxErrorBody = 512

// maxJSONBody is the byte limit of a JSON response body.
const maxJSONBody = 16 << 20

// finalSendWait is the time that an adapter waits to deliver the last
// event after the context is cancelled. It stops a goroutine leak when the
// caller does not read the channel any more.
const finalSendWait = 2 * time.Second

// billingTexts are the texts of an error body that show an account with no
// credit. Providers send them with HTTP 400, 403, or 429. The match is
// without regard to case.
var billingTexts = []string{
	"credit_balance_exhausted", "credit balance", "insufficient balance", "balance is insufficient",
	"insufficient_quota", "exceeded_current_quota_error", "billing_not_active",
	"used all available credits", "arrearage", "allocationquota.freetieronly",
}

// defaultUserAgent is the user agent of a provider call when cmd/tether sets no version.
const defaultUserAgent = "tether-agent"

// agentValue holds the value of SetUserAgent. An atomic pointer keeps a test that sets the
// value while other tests stream free of data races.
var agentValue atomic.Pointer[string]

// SetUserAgent sets the User-Agent of each provider call and each model-list call. An empty
// value restores tether-agent.
func SetUserAgent(v string) {
	if v == "" {
		agentValue.Store(nil)
		return
	}
	agentValue.Store(&v)
}

// userAgent returns the User-Agent of each provider call.
func userAgent() string {
	if p := agentValue.Load(); p != nil {
		return *p
	}
	return defaultUserAgent
}

// postJSON sends body as JSON to url and returns the response when the
// status is 2xx. It sends the User-Agent of the package. A connection error
// wraps ErrBeforeFirstByte and ErrConnection. A transport error that is a
// timeout of the response headers also wraps ErrHeaderTimeout. The raw
// transport error is not wrapped, because its URL can hold a key.
//
// A bad status wraps only an HTTPStatusError, and Classify decides the
// action. The HTTPStatusError holds the short body, the wait of Retry-After,
// the business code of the body, the reset time with its source and its wait,
// the X-Should-Retry flag, and the billing flag. apiKey is removed from the error text and from the body.
func postJSON(ctx context.Context, hc *http.Client, name, url string, header http.Header, body any, apiKey string) (*http.Response, error) {
	if hc == nil {
		hc = http.DefaultClient
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("provider %s: cannot encode the request: %w", name, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return nil, fmt.Errorf("provider %s: bad request URL %q: %w", name, url, err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", userAgent())

	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("provider %s: %w", name, ctx.Err())
		}
		if isHeaderTimeout(err) {
			return nil, fmt.Errorf("provider %s: %w: %w: %w: %s", name, ErrBeforeFirstByte, ErrConnection, ErrHeaderTimeout, redact(err.Error(), apiKey))
		}
		return nil, fmt.Errorf("provider %s: %w: %w: %s", name, ErrBeforeFirstByte, ErrConnection, redact(err.Error(), apiKey))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4*maxErrorBody))
	msg := shortBody(redact(string(b), apiKey))
	now := time.Now()
	status := &HTTPStatusError{
		Code:         resp.StatusCode,
		Body:         msg,
		RetryAfter:   parseRetryAfter(resp.Header, now),
		ProviderCode: parseProviderCode(b),
		NoRetry:      strings.EqualFold(resp.Header.Get("X-Should-Retry"), "false"),
		Billing:      hasBillingText(string(b)),
	}
	// X-RateLimit-Reset tells of a limit only on a 429.
	if at, src := resetOf(resp.Header, b, now); src != ResetRateHeader || resp.StatusCode == http.StatusTooManyRequests {
		status.ResetAt, status.ResetSource = at, src
		if src != ResetNone {
			status.Wait = at.Sub(now)
		}
	}
	return nil, fmt.Errorf("provider %s: %w: %s", name, status, msg)
}

// getJSON sends a GET to url and decodes the 2xx JSON body into out. A
// connection error wraps ErrBeforeFirstByte. A status that is not 2xx gives
// an error that wraps an HTTPStatusError with the short body. apiKey is
// removed from the error text and from the body. It sends the User-Agent of the package.
func getJSON(ctx context.Context, hc *http.Client, name, url string, header http.Header, apiKey string, out any) error {
	if hc == nil {
		hc = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("provider %s: bad request URL %q: %w", name, redact(url, apiKey), err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())

	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("provider %s: %w", name, ctx.Err())
		}
		return fmt.Errorf("provider %s: %w: %s", name, ErrBeforeFirstByte, redact(err.Error(), apiKey))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4*maxErrorBody))
		msg := shortBody(redact(string(b), apiKey))
		status := &HTTPStatusError{Code: resp.StatusCode, Body: msg}
		return fmt.Errorf("provider %s: %w: %s", name, status, msg)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBody)).Decode(out); err != nil {
		return fmt.Errorf("provider %s: cannot decode the response: %w", name, err)
	}
	return nil
}

// hasBillingText returns true when body holds a text of billingTexts, without regard to
// case.
func hasBillingText(body string) bool {
	lower := strings.ToLower(body)
	for _, t := range billingTexts {
		if strings.Contains(lower, t) {
			return true
		}
	}
	return false
}

// redact removes the API key from s.
func redact(s, apiKey string) string {
	if len(apiKey) >= 4 {
		s = strings.ReplaceAll(s, apiKey, "[REDACTED]")
	}
	return s
}

// shortBody cuts s to maxErrorBody bytes on a rune border and removes
// line breaks, so that the error stays on one line.
func shortBody(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxErrorBody {
		return s
	}
	cut := maxErrorBody
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

// emitter sends the events of one stream. It stops a send when the
// context is cancelled, so the goroutine never blocks for ever. It stamps
// each event with provider and model, so the caller knows which provider
// served the stream.
type emitter struct {
	ctx             context.Context
	ch              chan Event
	provider, model string
}

// send delivers ev. It returns false when the context is cancelled.
func (e *emitter) send(ev Event) bool {
	ev.Provider, ev.Model = e.provider, e.model
	select {
	case e.ch <- ev:
		return true
	case <-e.ctx.Done():
		return false
	}
}

// fail delivers the last event, an EventError. When the context is
// cancelled, the error is the context error. fail waits at most
// finalSendWait for a reader.
func (e *emitter) fail(err error) {
	if cerr := e.ctx.Err(); cerr != nil {
		err = cerr
	}
	t := time.NewTimer(finalSendWait)
	defer t.Stop()
	select {
	case e.ch <- Event{Type: EventError, Err: err, Provider: e.provider, Model: e.model}:
	case <-t.C:
	}
}

// errEndOfStream is the error for a stream that ends before its finish event.
func errEndOfStream(name string) error {
	return fmt.Errorf("provider %s: the stream ended before the finish event: %w", name, io.ErrUnexpectedEOF)
}

// imageData returns the bytes and the MIME type of img. It reads img.Path
// when img.Data is empty.
func imageData(img Image) ([]byte, string, error) {
	data := img.Data
	if len(data) == 0 && img.Path != "" {
		b, err := os.ReadFile(img.Path)
		if err != nil {
			return nil, "", fmt.Errorf("cannot read the image: %w", err)
		}
		data = b
	}
	if len(data) == 0 {
		return nil, "", errors.New("the image has no data")
	}
	mime := img.MIME
	if mime == "" {
		mime = http.DetectContentType(data)
	}
	return data, mime, nil
}

// b64 returns the standard base64 encoding of b.
func b64(b []byte) string {
	return base64.StdEncoding.EncodeToString(b)
}

// joinURL joins a base URL and a path with one slash.
func joinURL(base, path string) string {
	return strings.TrimRight(base, "/") + path
}
