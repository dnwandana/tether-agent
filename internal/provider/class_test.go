package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// apiErr is an error of postJSON for a status that starts the fallback.
func apiErr(code int, body, providerCode string, retryAfter time.Duration) error {
	se := &HTTPStatusError{Code: code, Body: body, ProviderCode: providerCode, RetryAfter: retryAfter, Billing: hasBillingText(body)}
	return fmt.Errorf("provider p: %w: %s", se, body)
}

func TestClassify(t *testing.T) {
	headerTimeout := fmt.Errorf("provider p: %w: %w: %w: timeout awaiting response headers", ErrBeforeFirstByte, ErrConnection, ErrHeaderTimeout)
	cases := []struct {
		name   string
		err    error
		vendor Vendor
		want   Class
	}{
		{"cancel", fmt.Errorf("provider p: %w", context.Canceled), VendorZAI, ClassStop},
		{"deadline", fmt.Errorf("provider p: %w", context.DeadlineExceeded), VendorZAI, ClassStop},
		{"stop before timeout", errors.Join(context.Canceled, headerTimeout), VendorZAI, ClassStop},
		{"header timeout", headerTimeout, VendorZAI, ClassTimeout},
		{"zai 1308", apiErr(429, "limit", "1308", 0), VendorZAI, ClassQuota},
		{"zai 1310", apiErr(429, "limit", "1310", 0), VendorZAI, ClassQuota},
		{"zai 1316", apiErr(429, "limit", "1316", 0), VendorZAI, ClassQuota},
		{"zai 1321", apiErr(429, "limit", "1321", 0), VendorZAI, ClassQuota},
		{"zai 1308 on 503", apiErr(503, "limit", "1308", 0), VendorZAI, ClassQuota},
		{"quota before billing", apiErr(429, "insufficient balance", "1308", 0), VendorZAI, ClassQuota},
		{"retry-after 61 s", apiErr(429, "", "", 61*time.Second), VendorNone, ClassQuota},
		{"retry-after 60 s", apiErr(429, "", "", 60*time.Second), VendorNone, ClassRetry},
		{"401", apiErr(401, "bad key", "", 0), VendorNone, ClassNextEntry},
		{"402", apiErr(402, "", "", 0), VendorNone, ClassNoCredit},
		{"403", apiErr(403, "", "", 0), VendorNone, ClassNextEntry},
		{"400 billing", apiErr(400, `{"error":"Your credit balance is too low"}`, "", 0), VendorNone, ClassNoCredit},
		{"429 billing", apiErr(429, "INSUFFICIENT_QUOTA", "", 0), VendorNone, ClassNoCredit},
		{"zai 1113", apiErr(429, "", "1113", 0), VendorZAI, ClassNoCredit},
		{"zai 1309", apiErr(429, "", "1309", 0), VendorZAI, ClassNoCredit},
		{"zai 1311", apiErr(429, "", "1311", 0), VendorZAI, ClassNextEntry},
		{"zai 1313", apiErr(429, "", "1313", 0), VendorZAI, ClassNextEntry},
		{"zai 1315", apiErr(429, "", "1315", 0), VendorZAI, ClassNextEntry},
		{"non-zai 1113", apiErr(429, "", "1113", 0), VendorNone, ClassRetry},
		{"connection", fmt.Errorf("provider p: %w: %w: dial tcp: connection refused", ErrBeforeFirstByte, ErrConnection), VendorNone, ClassRetry},
		{"408", apiErr(408, "", "", 0), VendorNone, ClassRetry},
		{"429", apiErr(429, "", "", 0), VendorNone, ClassRetry},
		{"500", apiErr(500, "", "", 0), VendorNone, ClassRetry},
		{"599", apiErr(599, "", "", 0), VendorNone, ClassRetry},
		{"zai 1302", apiErr(429, "", "1302", 0), VendorZAI, ClassRetry},
		{"zai 1305", apiErr(429, "", "1305", 0), VendorZAI, ClassRetry},
		{"zai 1312", apiErr(429, "", "1312", 0), VendorZAI, ClassRetry},
		{"zai code on 400", fmt.Errorf("provider p: %w: x", &HTTPStatusError{Code: 400, ProviderCode: "1308"}), VendorZAI, ClassStop},
		{"unusable", fmt.Errorf("provider x: %w: needs an API key", ErrBeforeFirstByte), VendorNone, ClassNextEntry},
		{"400", fmt.Errorf("provider p: %w: bad request", &HTTPStatusError{Code: 400, Body: "bad request"}), VendorNone, ClassStop},
		{"404", fmt.Errorf("provider p: %w: not found", &HTTPStatusError{Code: 404}), VendorNone, ClassStop},
		{"other", errors.New("boom"), VendorNone, ClassStop},
	}
	for _, c := range cases {
		if got := Classify(c.err, c.vendor); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

// A Z.AI code in the body of a non-Z.AI entry (an OpenRouter relay) must not start a quota skip.
func TestClassifyZAICodeOnRelay(t *testing.T) {
	err := apiErr(429, `{"error":{"code":"1308","message":"Usage limit reached"}}`, "1308", 0)
	if got := Classify(err, VendorNone); got != ClassRetry {
		t.Fatalf("got %d, want ClassRetry", got)
	}
	if got := Classify(err, VendorZAI); got != ClassQuota {
		t.Fatalf("got %d, want ClassQuota", got)
	}
}

func TestClassedError(t *testing.T) {
	inner := apiErr(503, "down", "", 0)
	ce := &ClassedError{Entry: "primary", Class: ClassRetry, Err: inner}
	if ce.Error() != inner.Error() || !errors.Is(ce, inner) {
		t.Fatal(ce)
	}
	if se, ok := errors.AsType[*HTTPStatusError](ce); !ok || se.Code != 503 {
		t.Fatal(ce)
	}
}

func TestErrorClass(t *testing.T) {
	classed := func(entry string, c Class) error {
		return &ClassedError{Entry: entry, Class: c, Err: apiErr(503, "x", "", 0)}
	}
	wrap := func(err error) error { return fmt.Errorf("agent: the model call to primary failed: %w", err) }
	quota, retry, timeout, next := classed("primary", ClassQuota), classed("fallback", ClassRetry),
		classed("fallback", ClassTimeout), classed("fallback", ClassNextEntry)
	cases := []struct {
		name string
		err  error
		want Class
	}{
		{"classed", quota, ClassQuota},
		{"wrapped classed", wrap(quota), ClassQuota},
		{"quota and retry", wrap(errors.Join(quota, retry)), ClassRetry},
		{"retry and quota", wrap(errors.Join(retry, quota)), ClassRetry},
		{"quota and timeout", wrap(errors.Join(quota, timeout)), ClassRetry},
		{"quota and next", wrap(errors.Join(quota, next)), ClassQuota},
		{"next and quota", wrap(errors.Join(next, quota)), ClassNextEntry},
		// A plain error of postJSON has more than one %w, but it is not a join of entries.
		{"plain 503", wrap(apiErr(503, "down", "", 0)), ClassRetry},
		{"plain 401", wrap(apiErr(401, "bad key", "", 0)), ClassNextEntry},
		{"plain retry-after 120 s", wrap(apiErr(429, "", "", 120*time.Second)), ClassQuota},
		// A plain error is never a Z.AI error.
		{"plain zai code", wrap(apiErr(429, "", "1308", 0)), ClassRetry},
		{"plain other", errors.New("boom"), ClassStop},
	}
	for _, c := range cases {
		if got := ErrorClass(c.err); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestRetryable(t *testing.T) {
	for c, want := range map[Class]bool{ClassRetry: true, ClassTimeout: true, ClassQuota: false, ClassNextEntry: false, ClassStop: false} {
		if got := Retryable(&ClassedError{Entry: "p", Class: c, Err: errors.New("x")}); got != want {
			t.Errorf("class %d: got %v, want %v", c, got, want)
		}
	}
	if !Retryable(fmt.Errorf("provider p: %w: %w: refused", ErrBeforeFirstByte, ErrConnection)) {
		t.Error("a connection error is not retryable")
	}
}

func TestVendorOf(t *testing.T) {
	cases := []struct {
		p          config.Provider
		want       Vendor
		codingPlan bool
	}{
		{config.Provider{Preset: "zai"}, VendorZAI, false},
		{config.Provider{Preset: "zai-coding"}, VendorZAI, true},
		{config.Provider{BaseURL: "https://api.z.ai/api/paas/v4"}, VendorZAI, false},
		{config.Provider{BaseURL: "https://API.Z.AI/api/paas/v4"}, VendorZAI, false},
		{config.Provider{BaseURL: "https://api.z.ai/api/coding/paas/v4/"}, VendorZAI, true},
		{config.Provider{BaseURL: "https://open.bigmodel.cn/api/coding/paas/v4"}, VendorZAI, true},
		{config.Provider{BaseURL: "https://open.bigmodel.cn/api/paas/v4"}, VendorZAI, false},
		{config.Provider{Preset: "alibaba"}, VendorAlibaba, false},
		{config.Provider{BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1"}, VendorAlibaba, false},
		{config.Provider{BaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"}, VendorAlibaba, false},
		{config.Provider{BaseURL: "https://coding.dashscope.aliyuncs.com/v1"}, VendorAlibaba, false},
		{config.Provider{BaseURL: "https://ws1.ap-southeast-1.maas.aliyuncs.com/v1"}, VendorAlibaba, false},
		{config.Provider{BaseURL: "https://oss.aliyuncs.com/v1"}, VendorNone, false},
		{config.Provider{BaseURL: "https://dashscope.aliyuncs.com.example.com/v1"}, VendorNone, false},
		{config.Provider{Preset: "openrouter", BaseURL: "https://openrouter.ai/api/v1"}, VendorNone, false},
		{config.Provider{BaseURL: "https://api.z.ai.example.com/api/coding/paas/v4"}, VendorNone, false},
		{config.Provider{}, VendorNone, false},
	}
	for _, c := range cases {
		if v, cp := VendorOf(c.p); v != c.want || cp != c.codingPlan {
			t.Errorf("%+v: got %q %v, want %q %v", c.p, v, cp, c.want, c.codingPlan)
		}
	}
}

func TestWithNotify(t *testing.T) {
	if notifyFrom(context.Background()) != nil {
		t.Fatal("a notify function with no WithNotify")
	}
	var got []Notice
	nctx := WithNotify(context.Background(), func(n Notice) { got = append(got, n) })
	fn := notifyFrom(nctx)
	if fn == nil {
		t.Fatal("no notify function")
	}
	fn(Notice{Kind: NoticeQuota, Entry: "primary"})
	if len(got) != 1 || got[0].Kind != NoticeQuota || got[0].Entry != "primary" {
		t.Fatal(got)
	}
	if notifyFrom(WithNotify(nctx, nil)) != nil {
		t.Fatal("a nil function does not clear")
	}
}

// The OpenCode bodies have their own classes. The match ignores case.
func TestClassifyOpenCode(t *testing.T) {
	const (
		goLimit  = `{"type":"error","error":{"type":"GoUsageLimitError","message":"Go usage limit exceeded"},"metadata":{"limitName":"5 hour"}}`
		budget   = `{"type":"error","error":{"type":"BudgetLimitError","message":"A budget policy for this model has been reached"},"metadata":{"coverage":"%s","resetsAt":"2026-12-05T15:00:00Z"}}`
		credit   = `{"type":"error","error":{"type":"CreditLimitExceeded","message":"No credits left"}}`
		upstream = `{"type":"error","error":{"type":"server_error","message":"Upstream request failed: Rate limit exceeded."}}`
	)
	cases := []struct {
		name string
		err  error
		want Class
	}{
		{"go limit, no retry-after", apiErr(429, goLimit, "", 0), ClassQuota},
		{"go limit, retry-after 30 s", apiErr(429, goLimit, "", 30*time.Second), ClassQuota},
		{"go limit, lower case", apiErr(429, strings.ToLower(goLimit), "", 0), ClassQuota},
		{"budget, coverage all", apiErr(429, fmt.Sprintf(budget, "all"), "", 0), ClassQuota},
		{"budget, upper case", apiErr(429, strings.ToUpper(fmt.Sprintf(budget, "all")), "", 0), ClassQuota},
		{"budget, coverage all with spaces", apiErr(429, `{"error":{"type":"BudgetLimitError"},"metadata": {"coverage": "all"}}`, "", 0), ClassQuota},
		{"budget, coverage models", apiErr(429, fmt.Sprintf(budget, "models"), "", 0), ClassNextEntry},
		{"credit limit", apiErr(402, credit, "", 0), ClassNoCredit},
		{"credit limit, upper case", apiErr(402, strings.ToUpper(credit), "", 0), ClassNoCredit},
		{"upstream throttle", apiErr(429, upstream, "", 45*time.Second), ClassRetry},
		{"go token on 400", fmt.Errorf("provider p: %w", &HTTPStatusError{Code: 400, Body: goLimit}), ClassStop},
		{"402 with another body", apiErr(402, `{"error":"payment required"}`, "", 0), ClassNoCredit},
	}
	for _, c := range cases {
		if got := Classify(c.err, VendorNone); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestClassifyStatusTable(t *testing.T) {
	for _, c := range []struct {
		se   HTTPStatusError
		want Class
	}{
		{HTTPStatusError{Code: 400}, ClassStop},
		{HTTPStatusError{Code: 400, Billing: true}, ClassNoCredit},
		{HTTPStatusError{Code: 401}, ClassNextEntry},
		{HTTPStatusError{Code: 402}, ClassNoCredit},
		{HTTPStatusError{Code: 403}, ClassNextEntry},
		{HTTPStatusError{Code: 404}, ClassStop},
		{HTTPStatusError{Code: 408}, ClassRetry},
		{HTTPStatusError{Code: 429}, ClassRetry},
		{HTTPStatusError{Code: 429, Billing: true}, ClassNoCredit},
		{HTTPStatusError{Code: 429, Body: "spend limit reached"}, ClassQuota},
		{HTTPStatusError{Code: 500}, ClassRetry},
		{HTTPStatusError{Code: 599}, ClassRetry},
		{HTTPStatusError{Code: 600}, ClassNextEntry},
	} {
		se := c.se
		if got := Classify(fmt.Errorf("provider p: %w", &se), VendorNone); got != c.want {
			t.Errorf("%d billing=%v body=%q: got %v, want %v", se.Code, se.Billing, se.Body, got, c.want)
		}
	}
}

// A 400 with a no-credit text after byte 512 has no credit, with no ErrBeforeFirstByte.
func TestBillingAfterShortBody(t *testing.T) {
	srv := bodyServer(t, 400, strings.Repeat("x", 600)+" insufficient_quota")
	_, err := NewOpenAI("p", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
	se, ok := errors.AsType[*HTTPStatusError](err)
	if !ok || !se.Billing || errors.Is(err, ErrBeforeFirstByte) {
		t.Fatal(err)
	}
	if c := Classify(err, VendorNone); c != ClassNoCredit {
		t.Fatal(c)
	}
}

// TestRetryableClasses pins the classes that the cron retry uses on errors of postJSON.
func TestRetryableClasses(t *testing.T) {
	for _, c := range []struct {
		code int
		body string
		want bool
	}{
		{503, "", true}, {429, "", true}, {408, "", true},
		{400, "insufficient_quota", false}, {401, "", false}, {404, "", false},
	} {
		srv := bodyServer(t, c.code, c.body)
		_, err := NewOpenAI("p", srv.URL, "k", "m", srv.Client()).Stream(ctx, Request{})
		if got := Retryable(err); got != c.want {
			t.Errorf("%d %q: got %v, want %v, err %v", c.code, c.body, got, c.want, err)
		}
	}
	srv := bodyServer(t, 200, "")
	url := srv.URL
	srv.Close()
	_, err := NewOpenAI("p", url, "k", "m", srv.Client()).Stream(ctx, Request{})
	if !Retryable(err) {
		t.Errorf("a refused connection is not retryable: %v", err)
	}
}

// TestClassifyRules has one row or more for each class rule, in the order of the rules.
func TestClassifyRules(t *testing.T) {
	se := func(code int, body string) HTTPStatusError {
		return HTTPStatusError{Code: code, Body: body, ProviderCode: parseProviderCode([]byte(body)), Billing: hasBillingText(body)}
	}
	with := func(e HTTPStatusError, src ResetSource, wait time.Duration) HTTPStatusError {
		e.ResetSource, e.Wait = src, wait
		if src == ResetRetryAfter {
			e.RetryAfter = wait
		}
		return e
	}
	const long, short = 2 * time.Hour, 45 * time.Second
	cases := []struct {
		name   string
		se     HTTPStatusError
		vendor Vendor
		want   Class
		model  bool // modelOnly
	}{
		{"go limit", se(429, `{"error":{"type":"GoUsageLimitError"},"metadata":{"limitName":"5 hour"}}`), "", ClassQuota, false},
		{"go limit with X-RateLimit-Reset", with(se(429, `{"error":{"type":"GoUsageLimitError"}}`), ResetRateHeader, long), "", ClassQuota, false},
		{"budget, coverage all", se(429, `{"error":{"type":"BudgetLimitError"},"metadata":{"coverage":"all"}}`), "", ClassQuota, false},
		{"free limit", se(429, `{"error":{"type":"FreeUsageLimitError","message":"Free usage limit reached."}}`), "", ClassQuota, true},
		{"free limit, go active", with(se(429, `{"error":{"type":"FreeLimitGoActiveError"}}`), ResetRetryAfter, time.Hour), "", ClassQuota, true},
		{"budget, coverage models", se(429, `{"error":{"type":"BudgetLimitError"},"metadata":{"coverage":"models"}}`), "", ClassNextEntry, false},
		{"zai 1308", se(429, `{"error":{"code":"1308","message":"Usage limit reached"}}`), VendorZAI, ClassQuota, false},
		{"zai 1113", se(429, `{"error":{"code":"1113","message":"Your account is in arrears"}}`), VendorZAI, ClassNoCredit, false},
		{"zai 1309", se(429, `{"error":{"code":"1309","message":"Your plan has expired"}}`), VendorZAI, ClassNoCredit, false},
		{"zai 1314", se(429, `{"error":{"code":"1314","message":"No permission"}}`), VendorZAI, ClassNoCredit, false},
		{"alibaba free quota", se(403, `{"code":"Throttling.AllocationQuota","message":"Free allocated quota exceeded."}`), VendorAlibaba, ClassNoCredit, false},
		{"alibaba bill overdue", se(429, `{"error":{"code":"PostpaidBillOverdue"}}`), VendorAlibaba, ClassNoCredit, false},
		{"alibaba not purchased", se(403, `{"error":{"code":"CommodityNotPurchased"}}`), VendorAlibaba, ClassNoCredit, false},
		{"alibaba budget", se(429, `{"error":{"code":"BudgetLimitExceeded"}}`), VendorAlibaba, ClassNoCredit, false},
		{"alibaba hour", se(429, `{"error":{"code":"insufficient_quota","message":"hour allocated quota exceeded"}}`), VendorAlibaba, ClassQuota, false},
		{"alibaba week", se(429, `{"error":{"message":"week allocated quota exceeded"}}`), VendorAlibaba, ClassQuota, false},
		{"alibaba month", se(429, `{"error":{"message":"month allocated quota exceeded"}}`), VendorAlibaba, ClassQuota, false},
		{"alibaba throttle", with(se(429, `{"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}`), ResetRetryAfter, long), VendorAlibaba, ClassRetry, false},
		{"openai organization spend", se(429, `{"error":{"type":"insufficient_quota","code":"organization_spend_limit_exceeded"}}`), "", ClassQuota, false},
		{"openai project spend", se(429, `{"error":{"type":"insufficient_quota","code":"project_spend_limit_exceeded"}}`), "", ClassQuota, false},
		{"openai key spend", se(429, `{"error":{"type":"insufficient_quota","code":"api_key_spend_limit_exceeded"}}`), "", ClassQuota, false},
		{"openai organization usage", se(429, `{"error":{"type":"insufficient_quota","code":"organization_usage_limit_exceeded"}}`), "", ClassQuota, false},
		{"anthropic enforced limit", se(429, `{"error":{"details":{"error_code":"enforced_spend_limit_reached"}}}`), "", ClassQuota, false},
		{"anthropic own limit", se(400, `{"error":{"type":"invalid_request_error","message":"You have reached your specified API usage limits."}}`), "", ClassQuota, false},
		{"anthropic workspace limit", se(400, `{"error":{"message":"You have reached your specified workspace API usage limits."}}`), "", ClassQuota, false},
		{"openrouter guardrail with a reset", se(403, `{"error":{"metadata":{"limit_source":"openrouter_guardrail_budget","resets_at":"2026-12-26T00:00:00Z"}}}`), "", ClassQuota, false},
		{"openrouter guardrail, no reset", se(403, `{"error":{"metadata":{"limit_source":"openrouter_key_limit","resets_at":null}}}`), "", ClassNoCredit, false},
		{"openrouter in flight", with(se(402, `{"error":{"message":"would exceed your available credits","metadata":{"limit_source":"openrouter_in_flight_budget"}}}`), ResetRetryAfter, long), "", ClassRetry, false},
		{"openrouter key limit", se(402, `{"error":{"metadata":{"limit_source":"openrouter_key_limit"}}}`), "", ClassQuota, false},
		{"moonshot day limit", se(429, `{"error":{"type":"rate_limit_reached_error","message":"Organization-level TPD limit reached"}}`), "", ClassQuota, false},
		{"moonshot day limit 2", se(429, `{"error":{"message":"request reached organization TPD rate limit"}}`), "", ClassQuota, false},
		{"ollama session", se(429, `{"error":"you (NAME) have reached your session usage limit"}`), "", ClassQuota, false},
		{"ollama week", se(429, `{"error":"you (NAME) have reached your weekly usage limit"}`), "", ClassQuota, false},
		{"openai no credit", se(429, `{"error":{"code":"credit_balance_exhausted"}}`), "", ClassNoCredit, false},
		{"anthropic no credit", se(400, `{"error":{"message":"Your credit balance is too low"}}`), "", ClassNoCredit, false},
		{"insufficient balance", se(403, `Insufficient Balance`), "", ClassNoCredit, false},
		{"moonshot no credit", se(429, `{"error":{"type":"exceeded_current_quota_error","message":"Account balance is insufficient"}}`), "", ClassNoCredit, false},
		{"balance is insufficient", se(429, `Account balance is insufficient`), "", ClassNoCredit, false},
		{"openai insufficient quota", se(429, `{"error":{"code":"insufficient_quota"}}`), "", ClassNoCredit, false},
		{"openai billing", se(429, `{"error":{"code":"billing_not_active"}}`), "", ClassNoCredit, false},
		{"xai no credit", se(403, `{"error":"used all available credits or reached its monthly spending limit"}`), "", ClassNoCredit, false},
		{"alibaba arrearage", se(400, `{"code":"Arrearage"}`), VendorAlibaba, ClassNoCredit, false},
		{"alibaba free tier", se(403, `{"code":"AllocationQuota.FreeTierOnly"}`), VendorAlibaba, ClassNoCredit, false},
		{"no credit wins over a long wait", with(se(429, `insufficient_quota`), ResetRetryAfter, long), "", ClassNoCredit, false},
		{"spend limit", se(400, `you hit your SPEND LIMIT`), "", ClassQuota, false},
		{"another 402", se(402, `{"error":{"type":"CreditLimitExceeded"}}`), "", ClassNoCredit, false},
		{"429 with a long Retry-After", with(se(429, ``), ResetRetryAfter, long), "", ClassQuota, false},
		{"429 with a long reset in the body", with(se(429, ``), ResetBody, long), "", ClassQuota, false},
		{"429 with X-RateLimit-Reset only", with(se(429, ``), ResetRateHeader, long), "", ClassQuota, true},
		{"429 with a short Retry-After", with(se(429, ``), ResetRetryAfter, short), "", ClassRetry, false},
		{"503 with a long Retry-After", with(se(503, ``), ResetRetryAfter, long), "", ClassBusy, false},
		{"401 with a long Retry-After", with(se(401, ``), ResetRetryAfter, long), "", ClassBusy, false},
		{"503 with a short Retry-After", with(se(503, ``), ResetRetryAfter, short), "", ClassRetry, false},
		{"zai 1311", se(429, `{"error":{"code":"1311"}}`), VendorZAI, ClassNextEntry, false},
		{"zai 1305", se(429, `{"error":{"code":"1305"}}`), VendorZAI, ClassRetry, false},
		{"403", se(403, `plan denied`), "", ClassNextEntry, false},
	}
	for _, c := range cases {
		err := fmt.Errorf("provider p: %w", &c.se)
		if got := Classify(err, c.vendor); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
		if got := modelOnly(err); got != c.model {
			t.Errorf("%s: modelOnly is %v, want %v", c.name, got, c.model)
		}
		// Each text match ignores case.
		upper := c.se
		upper.Body = strings.ToUpper(c.se.Body)
		if got := Classify(fmt.Errorf("provider p: %w", &upper), c.vendor); got != c.want {
			t.Errorf("%s, upper case: got %d, want %d", c.name, got, c.want)
		}
	}
}

// The Alibaba rules do not apply to another vendor.
func TestClassifyAlibabaTextOnRelay(t *testing.T) {
	err := apiErr(429, `{"error":{"code":"insufficient_quota","message":"hour allocated quota exceeded"}}`, "", 0)
	if got := Classify(err, VendorNone); got != ClassNoCredit {
		t.Fatalf("got %d, want ClassNoCredit", got)
	}
	if modelOnly(errors.New("boom")) || modelOnly(nil) {
		t.Fatal("an error with no status is not for one model")
	}
}

func TestLimitOf(t *testing.T) {
	early, late := time.Unix(10000, 0), time.Unix(20000, 0)
	ce := func(entry string, c Class, code int, reset time.Time) *ClassedError {
		return &ClassedError{Entry: entry, Class: c, ResetAt: reset, Err: apiErr(code, "", "", 0)}
	}
	none := time.Time{}
	noRetry := &ClassedError{Entry: "a", Class: ClassRetry, Err: fmt.Errorf("provider a: %w", &HTTPStatusError{Code: 429, NoRetry: true})}
	goActive := &ClassedError{Entry: "zen", Class: ClassQuota, ResetAt: early, ModelOnly: true,
		Err: apiErr(429, `{"error":{"type":"FreeLimitGoActiveError"}}`, "", time.Hour)}
	free := &ClassedError{Entry: "zen", Class: ClassQuota, ResetAt: early, ModelOnly: true,
		Err: apiErr(429, `{"error":{"type":"FreeUsageLimitError"}}`, "", time.Hour)}
	cases := []struct {
		name string
		errs []error
		want Limit
		ok   bool
	}{
		{"one quota", []error{ce("a", ClassQuota, 429, early)}, Limit{Entry: "a", ResetAt: early}, true},
		{"unknown reset", []error{ce("a", ClassQuota, 429, none)}, Limit{Entry: "a"}, true},
		{"the earliest reset", []error{ce("a", ClassQuota, 429, late), ce("b", ClassQuota, 429, early)}, Limit{Entry: "b", ResetAt: early}, true},
		{"known wins over unknown", []error{ce("a", ClassQuota, 429, none), ce("b", ClassQuota, 429, late)}, Limit{Entry: "b", ResetAt: late}, true},
		{"busy", []error{ce("a", ClassRetry, 429, none)}, Limit{Entry: "a", Busy: true}, true},
		{"quota wins over busy", []error{ce("a", ClassRetry, 429, none), ce("b", ClassQuota, 429, none)}, Limit{Entry: "b"}, true},
		{"quota with a reset and busy", []error{ce("a", ClassQuota, 429, early), ce("b", ClassRetry, 429, none)}, Limit{Entry: "a", ResetAt: early}, true},
		{"quota and a 503", []error{ce("a", ClassQuota, 429, early), ce("b", ClassRetry, 503, none)}, Limit{Entry: "a"}, true},
		{"a 503 and quota", []error{ce("b", ClassRetry, 503, none), ce("a", ClassQuota, 429, early)}, Limit{Entry: "a"}, true},
		{"quota and Busy class", []error{ce("a", ClassQuota, 429, early), ce("b", ClassBusy, 503, none)}, Limit{Entry: "a"}, true},
		{"quota and timeout", []error{ce("a", ClassQuota, 429, early), ce("b", ClassTimeout, 0, none)}, Limit{Entry: "a"}, true},
		{"quota and a 401", []error{ce("a", ClassQuota, 429, early), ce("b", ClassNextEntry, 401, none)}, Limit{Entry: "a", ResetAt: early}, true},
		{"quota and no credit", []error{ce("b", ClassNoCredit, 402, none), ce("a", ClassQuota, 429, early)}, Limit{Entry: "a", ResetAt: early}, true},
		{"free model, go active", []error{goActive}, Limit{Entry: "zen", ResetAt: early, FreeModel: true}, true},
		{"free model", []error{free}, Limit{Entry: "zen", ResetAt: early}, true},
		{"X-Should-Retry: false", []error{noRetry}, Limit{}, false},
		{"a 503", []error{ce("a", ClassRetry, 503, none)}, Limit{}, false},
		{"Busy class", []error{ce("a", ClassBusy, 503, none)}, Limit{}, false},
		{"no credit", []error{ce("a", ClassNoCredit, 402, none)}, Limit{}, false},
		{"no classed error", []error{apiErr(429, "", "", time.Hour)}, Limit{}, false},
		{"nil", nil, Limit{}, false},
	}
	for _, c := range cases {
		var err error
		if c.errs != nil {
			err = fmt.Errorf("agent: the model call to primary failed: %w", errors.Join(c.errs...))
		}
		if got, ok := LimitOf(err); got != c.want || ok != c.ok {
			t.Errorf("%s: got %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestNoCreditOf(t *testing.T) {
	ce := func(entry string, c Class, code int) error {
		return &ClassedError{Entry: entry, Class: c, Err: apiErr(code, "", "", 0)}
	}
	for _, c := range []struct {
		name  string
		err   error
		entry string
		ok    bool
	}{
		{"no credit", fmt.Errorf("agent: %w", errors.Join(ce("a", ClassNoCredit, 402))), "a", true},
		{"no credit and a 503", errors.Join(ce("b", ClassRetry, 503), ce("a", ClassNoCredit, 402)), "a", true},
		{"no credit and a quota", errors.Join(ce("a", ClassNoCredit, 402), ce("b", ClassQuota, 429)), "", false},
		{"no credit and a busy limit", errors.Join(ce("a", ClassNoCredit, 402), ce("b", ClassRetry, 429)), "", false},
		{"a 401", ce("a", ClassNextEntry, 401), "", false},
		{"nil", nil, "", false},
	} {
		if entry, ok := NoCreditOf(c.err); entry != c.entry || ok != c.ok {
			t.Errorf("%s: got %q %v", c.name, entry, ok)
		}
	}
}

// The error of a chain names each entry: the entries that it tried, and the entries that it
// left out because of a skip.
func TestChainErrorIsComplete(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := quotaHealth(clk.now)
	early, late := time.Unix(1000+3600, 0), time.Unix(1000+7200, 0)
	a := &quotaFake{name: "a", err: quotaStatus("a", "1308", late, 0)}
	b := &quotaFake{name: "b", err: quotaStatus("b", "1308", early, 0)}
	c := &quotaFake{name: "c", err: statusErr("c", 401, "", 0)}
	ch := NewChain([]ChainEntry{{Name: "a", P: a, Vendor: VendorZAI}, {Name: "b", P: b, Vendor: VendorZAI}, {Name: "c", P: c}}, h, discardLog)
	want := Limit{Entry: "b", ResetAt: early}
	for i, calls := range []int32{1, 1} { // the second call tries c only
		_, err := ch.Stream(ctx, Request{})
		if l, ok := LimitOf(err); !ok || l != want {
			t.Fatalf("call %d: %+v %v: %v", i+1, l, ok, err)
		}
		eq(t, a.calls.Load(), calls)
		eq(t, b.calls.Load(), calls)
		eq(t, c.calls.Load(), int32(i+1))
		clk.add(time.Second)
	}
	// All entries are in a quota skip: the chain makes no call and returns all their errors.
	two := NewChain(ch.entries[:2], h, discardLog)
	_, err := two.Stream(ctx, Request{})
	if l, ok := LimitOf(err); !ok || l != want || ErrorClass(err) != ClassQuota {
		t.Fatalf("%+v %v: %v", l, ok, err)
	}
	eq(t, a.calls.Load(), int32(1))
	eq(t, b.calls.Load(), int32(1))
	// A Stop-class error returns alone.
	c.set(limitErr("c", HTTPStatusError{Code: 400, Body: "bad request"}))
	clk.add(61 * time.Second)
	_, err = ch.Stream(ctx, Request{})
	if _, ok := LimitOf(err); ok || ErrorClass(err) != ClassStop {
		t.Fatal(err)
	}
}

// The body of the error is cut, so the reset source also counts. A null field does not hide a
// later reset time.
func TestClassifyLimitSourceReset(t *testing.T) {
	for name, c := range map[string]struct {
		se   HTTPStatusError
		want Class
	}{
		"cut body":        {HTTPStatusError{Code: 403, Body: `{"limit_source":"x"`, ResetSource: ResetBody}, ClassQuota},
		"null, then time": {HTTPStatusError{Code: 403, Body: `{"limit_source":"x","reset_at":null,"resets_at":"2026-12-30T00:00:00Z"}`}, ClassQuota},
		"null":            {HTTPStatusError{Code: 403, Body: `{"limit_source":"x","resets_at":null}`}, ClassNoCredit},
	} {
		if got := Classify(&c.se, VendorNone); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}
