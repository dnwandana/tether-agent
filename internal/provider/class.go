package provider

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// Class is the action that the chain takes after a failed try of one entry.
type Class int

const (
	// ClassStop ends the call. No other try or entry can help.
	ClassStop Class = iota
	// ClassTimeout is a timeout of the response headers. The entry gets at most 2 tries.
	ClassTimeout
	// ClassQuota is a limit that resets by itself. The chain skips the entry until the limit
	// resets.
	ClassQuota
	// ClassNextEntry makes the chain go to the next entry. A try on the same entry does not
	// help.
	ClassNextEntry
	// ClassRetry makes the chain try the same entry again.
	ClassRetry
	// ClassNoCredit is an account with no credit. Only a payment or a change of the account
	// fixes it. The chain goes to the next entry.
	ClassNoCredit
	// ClassBusy is a long Retry-After with no limit. The chain goes to the next entry.
	ClassBusy
)

// quotaRetryAfter is the longest wait that does not show a limit or a busy provider.
const quotaRetryAfter = 60 * time.Second

// The Z.AI business codes come from https://docs.z.ai/api-reference/api-code.
var (
	zaiQuotaCodes = map[string]bool{
		"1308": true, "1310": true, "1316": true, "1317": true, "1318": true,
		"1319": true, "1320": true, "1321": true,
	}
	zaiNoCreditCodes = map[string]bool{"1113": true, "1309": true, "1314": true}
	zaiNextCodes     = map[string]bool{"1311": true, "1313": true, "1315": true}
	zaiRetryCodes    = map[string]bool{
		"1302": true, "1305": true, "1234": true, "1200": true, "1230": true,
	}
)

// alibabaWindowTexts are the Alibaba texts for a used-up quota of a time window.
var alibabaWindowTexts = []string{
	"hour allocated quota exceeded", "week allocated quota exceeded", "month allocated quota exceeded",
}

// limitRule applies the rules for a limit and for an account with no credit. The first rule
// that matches wins, and each text match ignores case. model is true when the limit is for
// one model only. ok is false when no rule matches. Classify and modelOnly both use it.
func limitRule(se *HTTPStatusError, vendor Vendor) (c Class, model, ok bool) {
	low := strings.ToLower(se.Body)
	has := func(texts ...string) bool {
		return slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(low, t) })
	}
	is400, is402, is403, is429 := se.Code == 400, se.Code == 402, se.Code == 403, se.Code == 429
	// Only OpenCode sends these error types, so the rules need no vendor.
	if is429 {
		budget := has("budgetlimiterror")
		switch {
		case has("gousagelimiterror"), budget && strings.Contains(strings.ReplaceAll(low, " ", ""), `"coverage":"all"`):
			return ClassQuota, false, true
		case has("freeusagelimiterror", "freelimitgoactiveerror"):
			return ClassQuota, true, true
		case budget:
			return ClassNextEntry, false, true
		}
	}
	if vendor == VendorZAI && (is429 || (se.Code >= 500 && se.Code <= 599)) {
		switch {
		case zaiQuotaCodes[se.ProviderCode]:
			return ClassQuota, false, true
		case zaiNoCreditCodes[se.ProviderCode]:
			return ClassNoCredit, false, true
		}
	}
	if vendor == VendorAlibaba {
		switch {
		case has("free allocated quota exceeded", "billoverdue", "commoditynotpurchased", "budgetlimitexceeded"):
			return ClassNoCredit, false, true
		case has(alibabaWindowTexts...):
			return ClassQuota, false, true
		case is429 && has("insufficient_quota"):
			// Alibaba also sends this code for a short throttle.
			return ClassRetry, false, true
		}
	}
	switch {
	case is429 && has("organization_spend_limit_exceeded", "project_spend_limit_exceeded",
		"api_key_spend_limit_exceeded", "organization_usage_limit_exceeded"):
		return ClassQuota, false, true
	case (is400 || is429) && has("enforced_spend_limit_reached", "specified api usage limits", "workspace api usage limits"):
		return ClassQuota, false, true
	case is403 && has(`"limit_source"`):
		// Body is cut, but the reset time comes from a longer part of the answer.
		if se.ResetSource == ResetBody {
			return ClassQuota, false, true
		}
		for _, m := range resetFieldRE.FindAllStringSubmatch(low, -1) {
			if m[1] != "null" {
				return ClassQuota, false, true
			}
		}
		return ClassNoCredit, false, true
	case is402 && has("openrouter_in_flight_budget"):
		return ClassRetry, false, true
	case is402 && has("openrouter_key_limit"):
		return ClassQuota, false, true
	case is429 && has("tpd rate limit", "tpd limit reached", "session usage limit", "weekly usage limit"):
		return ClassQuota, false, true
	case (is400 || is403 || is429) && (se.Billing || hasBillingText(se.Body)):
		return ClassNoCredit, false, true
	case (is400 || is429) && has("spend limit"):
		return ClassQuota, false, true
	case is402:
		return ClassNoCredit, false, true
	case is429 && (se.Wait > quotaRetryAfter || se.RetryAfter > quotaRetryAfter):
		// X-RateLimit-Reset is the limit of one model.
		return ClassQuota, se.ResetSource == ResetRateHeader, true
	case !is429 && se.RetryAfter > quotaRetryAfter:
		return ClassBusy, false, true
	}
	return ClassStop, false, false
}

// modelOnly returns true when the limit of err is for one model only. It gets no vendor, so
// an error with a Z.AI quota code or an Alibaba quota window is never for one model.
func modelOnly(err error) bool {
	se, ok := errors.AsType[*HTTPStatusError](err)
	if !ok {
		return false
	}
	low := strings.ToLower(se.Body)
	window := slices.ContainsFunc(alibabaWindowTexts, func(t string) bool { return strings.Contains(low, t) })
	if window || zaiQuotaCodes[se.ProviderCode] {
		return false
	}
	_, model, _ := limitRule(se, VendorNone)
	return model
}

// Vendor names a vendor whose error texts have their own meaning.
type Vendor string

const (
	// VendorNone is an entry with no vendor rules.
	VendorNone Vendor = ""
	// VendorZAI is a Z.AI entry.
	VendorZAI Vendor = "zai"
	// VendorAlibaba is an Alibaba Cloud Model Studio entry.
	VendorAlibaba Vendor = "alibaba"
)

// Classify returns the class of the error of one try of one entry. vendor is the vendor of
// the entry. The Z.AI codes and the Alibaba texts count only with their vendor. The rules of
// limitRule come before the rules for the status alone.
func Classify(err error, vendor Vendor) Class {
	if err == nil {
		return ClassStop
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ClassStop
	}
	if errors.Is(err, ErrHeaderTimeout) {
		return ClassTimeout
	}
	se, hasStatus := errors.AsType[*HTTPStatusError](err)
	code := ""
	if hasStatus {
		if c, _, ok := limitRule(se, vendor); ok {
			return c
		}
		if se.Code == 401 || se.Code == 403 {
			return ClassNextEntry
		}
		if vendor == VendorZAI && (se.Code == 429 || (se.Code >= 500 && se.Code <= 599)) {
			code = se.ProviderCode
		}
	}
	if zaiNextCodes[code] {
		return ClassNextEntry
	}
	if errors.Is(err, ErrConnection) || zaiRetryCodes[code] {
		return ClassRetry
	}
	if hasStatus {
		switch {
		case se.Code == 408 || se.Code == 429 || (se.Code >= 500 && se.Code <= 599):
			return ClassRetry
		case se.Code >= 600:
			return ClassNextEntry
		}
		return ClassStop
	}
	if errors.Is(err, ErrBeforeFirstByte) {
		return ClassNextEntry
	}
	return ClassStop
}

// ClassedError is the error of all tries of one entry, with its class.
type ClassedError struct {
	Entry string
	Class Class
	Err   error
	// ResetAt is the reset time of a ClassQuota error. It is the zero time when the time is
	// not known.
	ResetAt time.Time
	// ModelOnly is true for a ClassQuota error whose limit is for one model only. The other
	// models of the entry still work.
	ModelOnly bool
}

// Error returns the text of the wrapped error.
func (e *ClassedError) Error() string { return e.Err.Error() }

// Unwrap returns the wrapped error.
func (e *ClassedError) Unwrap() error { return e.Err }

// classedErrors returns each *ClassedError of err, in order. It walks through wraps and
// joins, and it does not look inside a *ClassedError.
func classedErrors(err error) []*ClassedError {
	var found []*ClassedError
	var walk func(error)
	walk = func(e error) {
		switch x := e.(type) {
		case nil:
		case *ClassedError:
			found = append(found, x)
		case interface{ Unwrap() []error }:
			for _, m := range x.Unwrap() {
				walk(m)
			}
		case interface{ Unwrap() error }:
			walk(x.Unwrap())
		}
	}
	walk(err)
	return found
}

// Limit is an error that a wait can fix.
type Limit struct {
	Entry string // the entry of the limit
	// ResetAt is the time when the limit resets. The zero time means that the time is not
	// known.
	ResetAt time.Time
	// Busy is true for an HTTP 429 that is not a used-up quota.
	Busy bool
	// FreeModel is true when the limit is for a free model and the owner must change to an
	// OpenCode Go model.
	FreeModel bool
}

// better reports whether l wins over o. A quota wins over a busy limit, a known reset wins
// over an unknown one, and the earlier reset wins.
func (l Limit) better(o Limit) bool {
	switch {
	case l.Busy != o.Busy:
		return o.Busy
	case l.ResetAt.IsZero():
		return false
	default:
		return o.ResetAt.IsZero() || l.ResetAt.Before(o.ResetAt)
	}
}

// LimitOf returns the limit of err. It reads each *ClassedError of err. ok is true when at
// least one entry has a used-up quota or an HTTP 429 that permits a retry. The first entry
// wins a tie. ResetAt is the zero time when another entry can work again soon, so a short
// outage of that entry does not cause a long wait.
func LimitOf(err error) (l Limit, ok bool) {
	soon := false
	for _, ce := range classedErrors(err) {
		se, hasStatus := errors.AsType[*HTTPStatusError](ce.Err)
		is429 := hasStatus && se.Code == 429
		c := Limit{Entry: ce.Entry}
		switch ce.Class {
		case ClassQuota:
			c.ResetAt = ce.ResetAt
			c.FreeModel = is429 && strings.Contains(strings.ToLower(se.Body), "freelimitgoactiveerror")
		case ClassRetry:
			if !is429 {
				soon = true
				continue
			}
			if se.NoRetry {
				continue
			}
			c.Busy = true
		case ClassBusy, ClassTimeout:
			soon = true
			continue
		default:
			continue
		}
		if !ok || c.better(l) {
			l, ok = c, true
		}
	}
	if soon {
		l.ResetAt = time.Time{}
	}
	return l, ok
}

// NoCreditOf returns the first entry of err that has no credit. ok is false when LimitOf
// finds a limit, because a wait can then fix the error.
func NoCreditOf(err error) (entry string, ok bool) {
	if _, limited := LimitOf(err); limited {
		return "", false
	}
	for _, ce := range classedErrors(err) {
		if ce.Class == ClassNoCredit {
			return ce.Entry, true
		}
	}
	return "", false
}

// ErrorClass returns the class of any error of Chain.Stream. It walks only to a
// ClassedError, so the multi-%w error of postJSON counts as one error.
func ErrorClass(err error) Class {
	if err == nil {
		return ClassStop
	}
	if ce, ok := err.(*ClassedError); ok {
		return ce.Class
	}
	if m, ok := err.(interface{ Unwrap() []error }); ok {
		if _, has := errors.AsType[*ClassedError](err); has {
			members := m.Unwrap()
			for _, e := range members {
				if c := ErrorClass(e); c == ClassRetry || c == ClassTimeout {
					return ClassRetry
				}
			}
			if len(members) > 0 {
				return ErrorClass(members[0])
			}
		}
	} else if u, ok := err.(interface{ Unwrap() error }); ok {
		if inner := u.Unwrap(); inner != nil {
			if _, has := errors.AsType[*ClassedError](inner); has {
				return ErrorClass(inner)
			}
		}
	}
	return Classify(err, VendorNone)
}

// Retryable returns true when the class of err is Retry or Timeout.
func Retryable(err error) bool {
	c := ErrorClass(err)
	return c == ClassRetry || c == ClassTimeout
}

// VendorOf returns the vendor of the entry, and whether it is a Z.AI Coding Plan entry.
func VendorOf(p config.Provider) (v Vendor, codingPlan bool) {
	var host, path string
	if u, err := url.Parse(p.BaseURL); err == nil {
		host, path = strings.ToLower(u.Hostname()), strings.TrimRight(u.Path, "/")
	}
	if p.Preset == "zai" || p.Preset == "zai-coding" || host == "api.z.ai" || host == "open.bigmodel.cn" {
		const coding = "/api/coding/paas/v4"
		return VendorZAI, p.Preset == "zai-coding" || path == coding || strings.HasPrefix(path, coding+"/")
	}
	if p.Preset == "alibaba" || alibabaHost(host) {
		return VendorAlibaba, false
	}
	return VendorNone, false
}

// alibabaHost reports whether host, in lower case, is an Alibaba Cloud Model Studio host.
func alibabaHost(host string) bool {
	sub, ok := strings.CutSuffix(host, ".aliyuncs.com")
	if !ok {
		return false
	}
	return strings.HasSuffix(sub, ".dashscope") || strings.HasSuffix(sub, ".maas") ||
		(strings.HasPrefix(sub, "dashscope") && !strings.Contains(sub, "."))
}
