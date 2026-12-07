package dashboard

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// usageFixture holds the parts of one usage test.
type usageFixture struct {
	mux  *http.ServeMux
	d    *db.DB
	sess *sessions.Store
	cron *cron.Store
	t0   time.Time
}

// usageInsert writes one assistant message with a NULL cost when cost is nil.
func usageInsert(t *testing.T, d *db.DB, session, model, prov string, in, cache, out int, cost any, at time.Time) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO messages (session_id, role, content, input_tokens, output_tokens,
		cache_read_tokens, latency_ms, latency_first_ms, cost_usd, model, provider, timestamp)
		VALUES (?, 'assistant', 'x', ?, ?, ?, 2000, 500, ?, ?, ?, ?)`,
		session, in, out, cache, cost, model, prov, at.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
}

func newUsageFixture(t *testing.T) *usageFixture {
	t.Helper()
	d := dbtest.Open(t)
	t0 := time.Unix(1_800_000_000, 0)
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{
		"primary":    {Preset: "zai", Format: "openai", BaseURL: "https://api.example/v1?key=sk-secret-url", APIKey: "sk-secret-zai", Model: "glm-4.7", ContextWindow: 200000, Effort: "high"},
		"openrouter": {Format: "openai", Model: "z-ai/glm-4.7", Vision: true},
		"local":      {Format: "openai", Model: "qwen3", Unusable: "provider local: no API key", UnusableCause: config.UnusableNoKey},
		"backup":     {Preset: "anthropic", Format: "anthropic", Model: "claude-x"},
	}
	cfg.Agent.Fallback = []string{"openrouter", "local"}
	cfg.Agent.DelegationProvider = "openrouter"
	cfg.Goals.JudgeProvider = "backup"
	cfg.Outbound.GuardProvider = "local"
	f := &usageFixture{d: d, sess: sessions.New(d), cron: &cron.Store{DB: d, IsPrivate: cron.NeverPrivate}, t0: t0}
	api := NewUsageAPI(UsageDeps{
		DB: d, Sessions: f.sess, Cron: f.cron, Cfg: &cfg,
		Health: func(now time.Time) []provider.HealthRow {
			return []provider.HealthRow{
				{Entry: "backup", Model: "claude-x", Cause: "no connection", FailedAt: t0.Add(-5 * time.Minute)},
				{Entry: "openrouter", Model: "z-ai/glm-4.7", Cause: "HTTP 503", FailedAt: t0, SkipUntil: t0.Add(time.Minute)},
			}
		},
		Fallback: func() provider.FallbackStatus {
			return provider.FallbackStatus{FirstName: "primary", PrimaryModel: "glm-4.7", FallbackName: "primary", FallbackModel: "glm-4.7"}
		},
		Now:    time.Now,
		Redact: func(s string) string { return strings.ReplaceAll(s, "sk-secret-url", "[REDACTED]") },
	})
	f.mux = http.NewServeMux()
	api.Register(f.mux)
	return f
}

// usageGet sends a GET to the mux and decodes a 200 body into v.
func usageGet(t *testing.T, f *usageFixture, path string, v any) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	if w.Code == 200 && v != nil {
		if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
			t.Fatalf("%v: %s", err, w.Body.String())
		}
	}
	return w
}

func TestUsageAPIRanges(t *testing.T) {
	ctx := context.Background()
	f := newUsageFixture(t)
	s, err := f.sess.Create(ctx, sessions.Session{Key: SessionKey, Source: ChannelName, ChatID: OwnerChatID})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.sess.SetActive(ctx, SessionKey, s.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	usageInsert(t, f.d, s.ID, "glm-4.7", "primary", 1000, 200, 100, 0.5, now)
	usageInsert(t, f.d, s.ID, "glm-4.7", "primary", 1000, 200, 100, 0.5, now)
	usageInsert(t, f.d, "other", "mystery", "local", 10, 0, 10, nil, now)

	var all UsageAll
	if w := usageGet(t, f, "/api/usage", &all); w.Code != 200 || all.Usage.Range != "today" || len(all.Usage.Rows) != 2 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	v := all.Usage
	r := v.Rows[0]
	if r.Model != "glm-4.7" || r.Provider != "primary" || r.Calls != 2 || r.In != 2400 || r.Cached != 400 || r.Out != 200 ||
		r.HitPct != 16 || !r.HitKnown || r.USD != 1.0 || !r.Priced || r.TokPerSec < 66 || r.TokPerSec > 67 {
		t.Fatalf("%+v", r)
	}
	if v.Rows[1].Model != "mystery" || v.Rows[1].Priced || v.TotalUSD != 1.0 || !v.Unpriced {
		t.Fatalf("%+v", v)
	}
	all = UsageAll{}
	if w := usageGet(t, f, "/api/usage?range=session", &all); w.Code != 200 || all.Usage.SessionID != s.ID || len(all.Usage.Rows) != 1 || all.Usage.Unpriced {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w := usageGet(t, f, "/api/usage?range=week", nil)
	if w.Code != 400 || !strings.Contains(w.Body.String(), `unknown range \"week\"; use today, 7d, 30d, all, or session`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}

	all = UsageAll{}
	dv := &all.Daily
	day := now.Format("2006-01-02")
	if w := usageGet(t, f, "/api/usage?range=7d", &all); w.Code != 200 || len(dv.Days) != 2 ||
		dv.Days[0] != (DayRow{Day: day, Model: "glm-4.7", USD: 1.0, In: 2400, Out: 200}) ||
		dv.Days[1] != (DayRow{Day: day, Model: "mystery", Unpriced: true, In: 10, Out: 10}) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := usageGet(t, f, "/api/usage?range=session", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"days":[]`) ||
		!strings.Contains(w.Body.String(), `"jobs":[]`) || !strings.Contains(w.Body.String(), `"flagged":[]`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// A row with cache writes counts them in In and in Write. The hit rate and the daily In use the
// full prompt.
func TestUsageAPICacheWrites(t *testing.T) {
	f := newUsageFixture(t)
	usageInsert(t, f.d, "other", "claude-x", "backup", 100, 900, 10, 0.5, time.Now())
	if _, err := f.d.Exec(`UPDATE messages SET cache_write_tokens = 1000 WHERE model = 'claude-x'`); err != nil {
		t.Fatal(err)
	}
	var all UsageAll
	w := usageGet(t, f, "/api/usage", &all)
	v := all.Usage
	if w.Code != 200 || len(v.Rows) != 1 || !strings.Contains(w.Body.String(), `"write":1000`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if r := v.Rows[0]; r.In != 2000 || r.Cached != 900 || r.Write != 1000 || r.HitPct != 45 || !r.HitKnown {
		t.Fatalf("%+v", r)
	}
	if dv := all.Daily; len(dv.Days) != 1 || dv.Days[0].In != 2000 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestUsageAPICron(t *testing.T) {
	ctx := context.Background()
	f := newUsageFixture(t)
	j, err := f.cron.Create(ctx, cron.Job{Name: "digest", Schedule: "every 1h", Prompt: "x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := f.sess.Create(ctx, sessions.Session{Key: "cron:" + j.ID, Source: "cron", Kind: "cron"})
	if err != nil {
		t.Fatal(err)
	}
	usageInsert(t, f.d, cs.ID, "glm-4.7", "primary", 100, 0, 10, 0.3, time.Now())
	j2, err := f.cron.Create(ctx, cron.Job{Name: "probe", Schedule: "every 1h", Prompt: "x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	cs2, err := f.sess.Create(ctx, sessions.Session{Key: "cron:" + j2.ID, Source: "cron", Kind: "cron"})
	if err != nil {
		t.Fatal(err)
	}
	usageInsert(t, f.d, cs2.ID, "mystery", "local", 100, 0, 10, nil, time.Now())
	var all UsageAll
	w := usageGet(t, f, "/api/usage?range=7d", &all)
	cv := all.Cron
	if w.Code != 200 || len(cv.Jobs) != 2 || cv.Jobs[0] != (JobCostRow{JobID: j.ID, JobName: "digest", USD: 0.3}) ||
		cv.Jobs[1] != (JobCostRow{JobID: j2.ID, JobName: "probe", USD: 0, Unpriced: true}) ||
		!strings.Contains(w.Body.String(), `"unpriced":true`) || !strings.Contains(w.Body.String(), `"flagged":[]`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestUsageAPIModels(t *testing.T) {
	f := newUsageFixture(t)
	var mv ModelsView
	w := usageGet(t, f, "/api/models", &mv)
	if w.Code != 200 || strings.Contains(w.Body.String(), "sk-secret") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var names, states []string
	for _, e := range mv.Entries {
		names, states = append(names, e.Name), append(states, e.Status)
	}
	if !slices.Equal(names, []string{"primary", "openrouter", "local", "backup"}) ||
		!slices.Equal(states, []string{"ok", "skipped", "unusable", "failed"}) {
		t.Fatalf("%q %q", names, states)
	}
	p := mv.Entries[0]
	if p.Preset != "zai" || p.Format != "openai" || p.Model != "glm-4.7" || p.ContextWindow != 200000 || p.Effort != "high" || p.Vision {
		t.Fatalf("%+v", p)
	}
	if o := mv.Entries[1]; !o.Vision || o.Cause != "HTTP 503" || !o.SkipUntil.Equal(f.t0.Add(time.Minute)) {
		t.Fatalf("%+v", o)
	}
	if l := mv.Entries[2]; l.Cause != config.UnusableNoKey {
		t.Fatalf("%+v", l)
	}
	if b := mv.Entries[3]; b.Cause != "no connection" || !b.FailedAt.Equal(f.t0.Add(-5*time.Minute)) || !b.SkipUntil.IsZero() {
		t.Fatalf("%+v", b)
	}
	if !slices.Equal(mv.Chain, []string{"primary", "openrouter", "local"}) || mv.Fallback.Active || mv.Fallback.FirstName != "primary" {
		t.Fatalf("%+v", mv)
	}
	roles := map[string]string{}
	for _, r := range mv.Roles {
		roles[r.Role] = r.Value
	}
	if len(mv.Roles) != 7 || roles["delegation"] != "openrouter" || roles["goal_judge"] != "backup" || roles["vision"] != "" {
		t.Fatalf("%+v", mv.Roles)
	}
	urls := map[string]string{}
	for _, e := range mv.Entries {
		urls[e.Name] = e.BaseURL
	}
	if urls["primary"] != "https://api.example/v1?key=[REDACTED]" || urls["backup"] != "https://api.anthropic.com" ||
		urls["openrouter"] != "" {
		t.Fatalf("the config URL, else the preset URL, through the redactor: %v", urls)
	}
	usable := map[string]bool{}
	for _, r := range mv.Roles {
		usable[r.Role] = r.EntryUsable
	}
	if !usable["delegation"] || !usable["goal_judge"] || !usable["tts"] || usable["outbound_guard"] {
		t.Fatalf("only the role on the unusable entry local is not usable: %v", usable)
	}
}

func TestUsageAPIModelsRouteFormat(t *testing.T) {
	f := newUsageFixture(t)
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{
		// On the preset URL: the format is the format of the route of the model.
		"primary": {Preset: "opencode-go", Format: "openai", BaseURL: "https://opencode.ai/inference/go", APIKey: "k", Model: "claude-haiku-5-5"},
		// An empty base_url counts as the preset URL. glm- takes the Chat route.
		"zen": {Preset: "opencode-zen", Format: "openai", APIKey: "k", Model: "glm-5.3"},
		// Another base_url turns the routes off: the format of the entry stays.
		"proxy": {Preset: "opencode-go", Format: "openai", BaseURL: "https://proxy.example/v1", APIKey: "k", Model: "claude-haiku-5-5"},
	}
	cfg.Agent.Fallback = []string{"zen", "proxy"}
	mux := http.NewServeMux()
	NewUsageAPI(UsageDeps{DB: f.d, Sessions: f.sess, Cron: f.cron, Cfg: &cfg, Now: time.Now}).Register(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/models", nil))
	var mv ModelsView
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &mv) != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	got := map[string]string{}
	for _, e := range mv.Entries {
		got[e.Name] = e.Preset + " · " + e.Format
	}
	want := map[string]string{"primary": "opencode-go · anthropic", "zen": "opencode-zen · openai", "proxy": "opencode-go · openai"}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// usageFixedAPI returns a mux with the database of f and a fixed now.
func usageFixedAPI(t *testing.T, f *usageFixture, now time.Time, window func(string, config.Provider) int) *http.ServeMux {
	t.Helper()
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{
		"primary":    {Format: "openai", Model: "glm-4.7", ContextWindow: 200000},
		"openrouter": {Format: "openai", Model: "z-ai/glm-4.7"},
	}
	cfg.Agent.Fallback = []string{"openrouter"}
	mux := http.NewServeMux()
	NewUsageAPI(UsageDeps{DB: f.d, Sessions: f.sess, Cron: f.cron, Cfg: &cfg,
		Now: func() time.Time { return now }, ContextWindow: window}).Register(mux)
	return mux
}

func TestUsageAPIDailyRange(t *testing.T) {
	f := newUsageFixture(t)
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.Local)
	mux := usageFixedAPI(t, f, now, nil)
	get := func(path string) DailyView {
		t.Helper()
		var v UsageAll
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		return v.Daily
	}
	// No data yet: "all" has no start.
	if v := get("/api/usage?range=all"); v.From != "" || v.To != "2026-11-24" {
		t.Fatalf("all, no data: %+v", v)
	}
	usageInsert(t, f.d, "s", "glm-4.7", "primary", 10, 0, 10, 0.5, time.Date(2026, 11, 2, 10, 0, 0, 0, time.Local))
	for path, want := range map[string][2]string{
		"/api/usage?range=today": {"2026-11-24", "2026-11-24"},
		"/api/usage?range=7d":    {"2026-11-17", "2026-11-24"},
		"/api/usage?range=30d":   {"2026-10-25", "2026-11-24"},
		"/api/usage?range=all":   {"2026-11-02", "2026-11-24"},
	} {
		if v := get(path); v.From != want[0] || v.To != want[1] {
			t.Errorf("%s: from %q to %q, want %q %q", path, v.From, v.To, want[0], want[1])
		}
	}
	if v := get("/api/usage?range=session"); v.From != "" || v.To != "" {
		t.Fatalf("session: %+v", v)
	}
}

func TestUsageAPIContextWindow(t *testing.T) {
	f := newUsageFixture(t)
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.Local)
	window := func(name string, p config.Provider) int {
		if p.ContextWindow > 0 {
			return p.ContextWindow
		}
		if name == "openrouter" {
			return 131072
		}
		return 128000
	}
	for _, c := range []struct {
		window       func(string, config.Provider) int
		primary, rtr int
	}{
		{window, 200000, 131072},
		{nil, 200000, 0}, // a nil function keeps the config value
	} {
		var mv ModelsView
		w := httptest.NewRecorder()
		usageFixedAPI(t, f, now, c.window).ServeHTTP(w, httptest.NewRequest("GET", "/api/models", nil))
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &mv) != nil || len(mv.Entries) != 2 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if mv.Entries[0].ContextWindow != c.primary || mv.Entries[1].ContextWindow != c.rtr {
			t.Errorf("%+v", mv.Entries)
		}
	}
}

func TestUsageErrorIsMasked(t *testing.T) {
	f := newUsageFixture(t)
	if err := f.d.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	mux := http.NewServeMux()
	NewUsageAPI(UsageDeps{DB: f.d, Sessions: f.sess, Cron: f.cron, Cfg: &cfg, Now: time.Now,
		Redact: func(s string) string { return strings.ReplaceAll(s, "database", "[MASKED]") }}).Register(mux)
	for _, path := range []string{"/api/usage?range=today", "/api/usage?range=7d", "/api/usage?range=all"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "[MASKED]") ||
			strings.Contains(w.Body.String(), "database") {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
}

func TestUsageUnknownRangeText(t *testing.T) {
	f := newUsageFixture(t)
	w := usageGet(t, f, "/api/usage?range=week", nil)
	want := `{"error":"unknown range \"week\"; use today, 7d, 30d, all, or session"}`
	if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestUsageAllRoute(t *testing.T) {
	f := newUsageFixture(t)
	now := time.Now()
	usageInsert(t, f.d, "s", "glm-4.7", "primary", 1000, 200, 100, 0.5, now)
	usageInsert(t, f.d, "other", "mystery", "local", 10, 0, 10, nil, now)
	var v UsageAll
	if w := usageGet(t, f, "/api/usage?range=7d", &v); w.Code != 200 || v.Usage.Range != "7d" ||
		len(v.Daily.Days) != 2 || v.Cron.Range != "7d" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w := usageGet(t, f, "/api/usage?range=session", nil)
	for _, want := range []string{`"days":[]`, `"jobs":[]`, `"flagged":[]`} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s: %d %s", want, w.Code, w.Body.String())
		}
	}
	w = usageGet(t, f, "/api/usage?range=week", nil)
	want := `{"error":"unknown range \"week\"; use today, 7d, 30d, all, or session"}`
	if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{"/api/usage/daily?range=7d", "/api/usage/cron?range=7d"} {
		if w := usageGet(t, f, path, nil); w.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
}
