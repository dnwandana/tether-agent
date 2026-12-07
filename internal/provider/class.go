package provider

import (
	"context"
	"errors"
	"net/url"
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
	// ClassQuota is a used-up quota. The chain skips the entry until the quota resets.
	ClassQuota
	// ClassNextEntry makes the chain go to the next entry.
	ClassNextEntry
	// ClassRetry makes the chain try the same entry again.
	ClassRetry
)

// quotaRetryAfter is the largest Retry-After wait that is not a used-up quota.
const quotaRetryAfter = 60 * time.Second

// The Z.AI business codes come from https://docs.z.ai/api-reference/api-code.
var (
	zaiQuotaCodes = map[string]bool{
		"1308": true, "1310": true, "1316": true, "1317": true, "1318": true,
		"1319": true, "1320": true, "1321": true,
	}
	zaiNextCodes = map[string]bool{
		"1113": true, "1309": true, "1311": true, "1313": true, "1314": true, "1315": true,
	}
	zaiRetryCodes = map[string]bool{
		"1302": true, "1305": true, "1234": true, "1200": true, "1230": true,
	}
)

// openCodeClass returns the class of an OpenCode quota or budget error. Only OpenCode sends
// these body tokens, so the rules need no flag of the entry. ok is false for another error.
func openCodeClass(se *HTTPStatusError) (c Class, ok bool) {
	low := strings.ToLower(se.Body)
	switch se.Code {
	case 429:
		if strings.Contains(low, "gousagelimiterror") {
			return ClassQuota, true
		}
		if strings.Contains(low, "budgetlimiterror") {
			if strings.Contains(strings.ReplaceAll(low, " ", ""), `"coverage":"all"`) {
				return ClassQuota, true
			}
			return ClassNextEntry, true
		}
	case 402:
		if strings.Contains(low, "creditlimitexceeded") {
			return ClassQuota, true
		}
	}
	return ClassStop, false
}

// Classify returns the class of the error of one try of one entry. zai is true when the
// entry is a Z.AI entry. Only then does the business code of the body count. The OpenCode
// quota and budget bodies have their own rules (openCodeClass).
func Classify(err error, zai bool) Class {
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
	if hasStatus {
		if c, ok := openCodeClass(se); ok {
			return c
		}
	}
	code := ""
	if hasStatus && zai && (se.Code == 429 || (se.Code >= 500 && se.Code <= 599)) {
		code = se.ProviderCode
	}
	if zaiQuotaCodes[code] || (hasStatus && se.RetryAfter > quotaRetryAfter) {
		return ClassQuota
	}
	if hasStatus {
		switch se.Code {
		case 401, 402, 403:
			return ClassNextEntry
		case 400:
			if se.Billing {
				return ClassNextEntry
			}
		case 429:
			if hasBillingText(se.Body) {
				return ClassNextEntry
			}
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
}

// Error returns the text of the wrapped error.
func (e *ClassedError) Error() string { return e.Err.Error() }

// Unwrap returns the wrapped error.
func (e *ClassedError) Unwrap() error { return e.Err }

// QuotaOf returns the entry and the reset time when err is the used-up quota of one entry.
// ok is true only when err holds exactly one *ClassedError and its class is ClassQuota. A
// failure that joins the quota of one entry with the error of another entry gives false.
func QuotaOf(err error) (entry string, resetAt time.Time, ok bool) {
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
	if len(found) != 1 || found[0].Class != ClassQuota {
		return "", time.Time{}, false
	}
	return found[0].Entry, found[0].ResetAt, true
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
	return Classify(err, false)
}

// Retryable returns true when the class of err is Retry or Timeout.
func Retryable(err error) bool {
	c := ErrorClass(err)
	return c == ClassRetry || c == ClassTimeout
}

// ZAIFlags returns whether the entry is a Z.AI entry, and whether it is a Z.AI Coding Plan
// entry.
func ZAIFlags(p config.Provider) (zai, codingPlan bool) {
	var host, path string
	if u, err := url.Parse(p.BaseURL); err == nil {
		host, path = strings.ToLower(u.Hostname()), strings.TrimRight(u.Path, "/")
	}
	zai = p.Preset == "zai" || p.Preset == "zai-coding" || host == "api.z.ai" || host == "open.bigmodel.cn"
	if !zai {
		return false, false
	}
	const coding = "/api/coding/paas/v4"
	codingPlan = p.Preset == "zai-coding" || path == coding || strings.HasPrefix(path, coding+"/")
	return zai, codingPlan
}
