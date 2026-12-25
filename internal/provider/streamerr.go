package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// streamSignals maps a "code" or "type" name of a stream error event to its HTTP status.
var streamSignals = map[string]int{
	"rate_limit_error":         429,
	"rate_limit_exceeded":      429,
	"billing_error":            402,
	"insufficient_quota":       429,
	"credit_balance_exhausted": 429,
}

// streamStatus returns the HTTP status that the error value raw names, or 0. A number from
// 400 to 599 in "code" or "status" wins over a name in "code" or "type".
func streamStatus(raw json.RawMessage) int {
	var v struct {
		Code   json.RawMessage `json:"code"`
		Status json.RawMessage `json:"status"`
		Type   json.RawMessage `json:"type"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return 0
	}
	// text returns the value of a string field, else the JSON text of the field.
	text := func(m json.RawMessage) string {
		var s string
		if json.Unmarshal(m, &s) != nil {
			return string(m)
		}
		return s
	}
	for _, m := range []json.RawMessage{v.Code, v.Status} {
		if n, err := strconv.Atoi(text(m)); err == nil && n >= 400 && n <= 599 {
			return n
		}
	}
	for _, m := range []json.RawMessage{v.Code, v.Type} {
		if n := streamSignals[text(m)]; n != 0 {
			return n
		}
	}
	return 0
}

// streamStatusError returns the error of an error event in a stream of the provider name.
// raw is the error value of the event, and text is the message when raw is empty or null.
// When raw names a status, the error wraps an *HTTPStatusError, so the class rules apply to
// a limit that comes after HTTP 200. apiKey is removed from the error text and from the body.
func streamStatusError(name string, raw json.RawMessage, text, apiKey string) error {
	absent := len(raw) == 0 || strings.TrimSpace(string(raw)) == "null"
	if !absent {
		text = errorText(raw)
	}
	msg := shortBody(redact(text, apiKey))
	code := 0
	if !absent {
		code = streamStatus(raw)
	}
	if code == 0 {
		return fmt.Errorf("provider %s: stream error: %s", name, msg)
	}
	status := &HTTPStatusError{
		Code:         code,
		Body:         shortBody(redact(string(raw), apiKey)),
		ProviderCode: parseProviderCode(raw),
		Billing:      hasBillingText(string(raw[:min(len(raw), 4*maxErrorBody)])),
	}
	now := time.Now()
	status.ResetAt, status.ResetSource = resetOf(nil, raw, now)
	if status.ResetSource != ResetNone {
		status.Wait = status.ResetAt.Sub(now)
	}
	return fmt.Errorf("provider %s: stream error: %w: %s", name, status, msg)
}

// StreamFailed classes the error of a stream of entry and model, and records the failure in
// Health as Stream does. The result is a *ClassedError. When no entry is free after the
// record, the result also joins the stored errors of the other entries, so LimitOf sees all
// entries. An error with no *HTTPStatusError, and nil, come back with no change.
func (c *Chain) StreamFailed(entry, model string, err error) error {
	if _, ok := errors.AsType[*HTTPStatusError](err); !ok {
		return err
	}
	var vendor Vendor
	for _, e := range c.entries {
		if e.Name == entry {
			vendor = e.Vendor
			break
		}
	}
	cls := Classify(err, vendor)
	ce := &ClassedError{Entry: entry, Class: cls, Err: err, ModelOnly: cls == ClassQuota && modelOnly(err)}
	if cls == ClassStop {
		return ce
	}
	if cls == ClassQuota {
		c.health.restoreQuota(entry, model)
	}
	c.recordFailure(entry, model, cls, ce)
	if c.HasFree() {
		return ce
	}
	errs := []error{ce}
	for _, e := range c.entries {
		if e.Name != entry {
			errs = append(errs, c.health.lastErr(e.Name, e.model()))
		}
	}
	return errors.Join(errs...)
}

// HasFree reports whether at least one entry of the chain is not in a skip with its own
// model.
func (c *Chain) HasFree() bool { return !c.Down() }

// StreamError gives the error err of a stream of prov to Chain.StreamFailed when prov is a
// chain. Else it returns err. res is the result of the stream, and its stamp names the entry
// that served it.
func StreamError(prov Provider, res Result, err error) error {
	chain, ok := prov.(*Chain)
	if !ok || err == nil {
		return err
	}
	entry, model := res.Provider, res.Model
	if entry == "" {
		entry, model = prov.Name(), prov.Model()
	}
	return chain.StreamFailed(entry, model, err)
}
