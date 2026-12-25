package security

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
)

func TestModeConsts(t *testing.T) {
	if ModeReadOnly != "read-only" || ModeGuarded != "guarded" || ModeAuto != "auto" {
		t.Fatal(ModeReadOnly, ModeGuarded, ModeAuto)
	}
	// The old spelling is not a mode value. It is only an input that NormalizeMode maps.
	if NormalizeMode("full") != ModeAuto || NormalizeMode(ModeAuto) != ModeAuto || NormalizeMode(ModeGuarded) != ModeGuarded {
		t.Fatal(NormalizeMode("full"), NormalizeMode(ModeAuto), NormalizeMode(ModeGuarded))
	}
}

func TestNormalizeMode(t *testing.T) {
	for in, want := range map[string]string{
		"full": "auto", "auto": "auto", "guarded": "guarded", "read-only": "read-only",
		"": "", "bogus": "bogus", "FULL": "FULL",
	} {
		if got := NormalizeMode(in); got != want {
			t.Errorf("NormalizeMode(%q) = %q, want %q", in, got, want)
		}
	}
}

// A stored full row reads as auto, and SetMode stores auto for each spelling.
func TestModeAutoStorage(t *testing.T) {
	g := ownerGate(t, "guarded", true, nil)
	raw := func(scope string) string {
		t.Helper()
		var m string
		if err := g.DB.QueryRowContext(ctx, "SELECT mode FROM chat_modes WHERE scope=?", scope).Scan(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if _, err := g.DB.ExecContext(ctx, "INSERT INTO chat_modes(scope, mode, set_at) VALUES ('cli', 'full', 1)"); err != nil {
		t.Fatal(err)
	}
	if mode, isDefault, err := g.modeState(ctx, "cli", true); mode != ModeAuto || isDefault || err != nil {
		t.Fatalf("modeState: %q %v %v", mode, isDefault, err)
	}
	if m := g.ModeOf(ctx, "cli"); m != "auto" {
		t.Fatal(m)
	}
	rows, err := g.ScopeModes(ctx)
	if err != nil || len(rows) != 1 || rows[0].Scope != "cli" || rows[0].Mode != "auto" {
		t.Fatalf("%+v %v", rows, err)
	}
	if raw("cli") != "full" {
		t.Fatal("a read must not change the stored row")
	}
	for _, spelling := range []string{"full", "auto"} {
		if err := g.SetMode(ctx, "dashboard", ModeGuarded); err != nil {
			t.Fatal(err)
		}
		if err := g.SetMode(ctx, "dashboard", spelling); err != nil {
			t.Fatal(spelling, err)
		}
		if m := raw("dashboard"); m != "auto" {
			t.Fatalf("SetMode(%q) stored %q", spelling, m)
		}
		if m, err := g.ModeCheck(ctx, "dashboard"); err != nil || m != ModeAuto {
			t.Fatal(m, err)
		}
	}
	if err := g.SetMode(ctx, "dashboard", "bogus"); err == nil || !strings.Contains(err.Error(), "use read-only, guarded, or auto") {
		t.Fatal(err)
	}
}

// The default mode is auto for each spelling of approvals.chat_mode.
func TestDefaultModeBothSpellings(t *testing.T) {
	for _, chat := range []string{"full", "auto"} {
		if m := ownerGate(t, chat, true, nil).DefaultMode(ctx, "cli"); m != ModeAuto {
			t.Errorf("ChatMode %q: DefaultMode = %q", chat, m)
		}
		if g := NewGate(config.ApprovalsConfig{ChatMode: chat}, nil); g.ChatMode != "auto" {
			t.Errorf("NewGate(%q).ChatMode = %q", chat, g.ChatMode)
		}
	}
	if g := NewGate(config.ApprovalsConfig{ChatMode: "guarded"}, nil); g.ChatMode != "guarded" {
		t.Fatal(g.ChatMode)
	}
	if m := ownerGate(t, "guarded", true, nil).DefaultMode(ctx, "cli"); m != ModeGuarded {
		t.Fatal(m)
	}
}

// A stored row gives the source mode-auto. Each reader of the source knows the old name.
func TestModeAutoSource(t *testing.T) {
	if sourceModeAuto != "mode-auto" || sourceModeFull != "mode-full" || sourceModeDefault != "mode-default" {
		t.Fatal(sourceModeAuto, sourceModeFull, sourceModeDefault)
	}
	for src, want := range map[string]bool{
		"mode-auto": true, "mode-full": true, "mode-default": true, "mode-off": false, "owner": false, "": false,
	} {
		if fullSource(src) != want {
			t.Errorf("fullSource(%q) = %v", src, !want)
		}
	}
	g := newGate(t, "manual", "deny")
	for _, spelling := range []string{"full", "auto"} {
		if _, err := g.DB.ExecContext(ctx,
			"INSERT INTO chat_modes(scope, mode, set_at) VALUES (?, ?, 1) ON CONFLICT(scope) DO UPDATE SET mode=excluded.mode",
			logScope, spelling); err != nil {
			t.Fatal(err)
		}
		if mode, src := g.liveMode(ctx, logReq("ls")); mode != "off" || src != "mode-auto" {
			t.Errorf("stored %q: liveMode = %q, %q", spelling, mode, src)
		}
	}
}

func TestModeStore(t *testing.T) {
	g := newGate(t, "manual", "deny")
	const scope = "telegram:42:7"
	if m := g.ModeOf(ctx, scope); m != "" {
		t.Fatalf("no row: %q", m)
	}
	for _, mode := range []string{ModeReadOnly, ModeAuto} {
		if err := g.SetMode(ctx, scope, mode); err != nil {
			t.Fatal(err)
		}
		if m := g.ModeOf(ctx, scope); m != mode {
			t.Fatalf("got %q, want %q", m, mode)
		}
	}
	var at int64
	if err := g.DB.QueryRowContext(ctx, "SELECT set_at FROM chat_modes WHERE scope=?", scope).Scan(&at); err != nil ||
		at < time.Now().Add(-time.Minute).UnixMilli() {
		t.Fatal(at, err)
	}
	// Another scope keeps no row.
	if m := g.ModeOf(ctx, "telegram:42:0"); m != "" {
		t.Fatal(m)
	}
	// Bad values change nothing.
	for _, bad := range [][2]string{{scope, "bogus"}, {scope, ""}, {"", ModeAuto}} {
		if err := g.SetMode(ctx, bad[0], bad[1]); err == nil {
			t.Fatal("SetMode accepted", bad)
		}
	}
	if m := g.ModeOf(ctx, scope); m != ModeAuto {
		t.Fatal(m)
	}
	// guarded stores a row.
	if err := g.SetMode(ctx, scope, ModeGuarded); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := g.DB.QueryRowContext(ctx, "SELECT mode FROM chat_modes WHERE scope=?", scope).Scan(&stored); err != nil || stored != ModeGuarded {
		t.Fatal(stored, err)
	}
	if m := g.ModeOf(ctx, scope); m != "" {
		t.Fatal(m)
	}
	// An empty scope and a gate with no state.db read nothing.
	if m := g.ModeOf(ctx, ""); m != "" {
		t.Fatal(m)
	}
	if m := (&Gate{}).ModeOf(ctx, "cli"); m != "" {
		t.Fatal(m)
	}
	if err := (&Gate{}).SetMode(ctx, "cli", ModeAuto); err == nil {
		t.Fatal("a gate with no state.db saved a mode")
	}
}

func TestModeOfUnknownValueAndQueryError(t *testing.T) {
	g := newGate(t, "manual", "deny")
	if _, err := g.DB.ExecContext(ctx, "INSERT INTO chat_modes(scope, mode, set_at) VALUES ('cli', 'bogus', 1)"); err != nil {
		t.Fatal(err)
	}
	if m := g.ModeOf(ctx, "cli"); m != "" {
		t.Fatalf("an unknown mode counts as guarded: %q", m)
	}
	if _, err := g.DB.ExecContext(ctx, "DROP TABLE chat_modes"); err != nil {
		t.Fatal(err)
	}
	if m := g.ModeOf(ctx, "cli"); m != "" {
		t.Fatalf("a query error gives guarded: %q", m)
	}
}

// Two processes, for example tether chat and the gateway, each have their own Gate on one
// state.db. A SetMode of one is seen by the ModeOf of the other at the next decision.
func TestModeSeenByOtherGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	open := func() *Gate {
		d, err := db.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		return &Gate{Mode: "manual", DB: d}
	}
	chat, gw := open(), open()
	if err := chat.SetMode(ctx, "cli", ModeAuto); err != nil {
		t.Fatal(err)
	}
	if m := gw.ModeOf(ctx, "cli"); m != ModeAuto {
		t.Fatalf("the other gate read %q", m)
	}
	if err := gw.SetMode(ctx, "cli", ModeGuarded); err != nil {
		t.Fatal(err)
	}
	if m := chat.ModeOf(ctx, "cli"); m != "" {
		t.Fatalf("the other gate read %q", m)
	}
}

// ScopeModes lists the scopes with a stored read-only, guarded, or full row, by scope, and closes its rows.
func TestScopeModes(t *testing.T) {
	g := &Gate{DB: openGateDB(t)}
	before := time.Now().Add(-time.Second)
	for scope, mode := range map[string]string{"telegram:5:0": ModeReadOnly, "dashboard": ModeAuto, "cli": ModeGuarded} {
		if err := g.SetMode(ctx, scope, mode); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.DB.ExecContext(ctx, "INSERT INTO chat_modes(scope, mode, set_at) VALUES ('telegram:9:0', 'weird', 5)"); err != nil {
		t.Fatal(err)
	}
	got, err := g.ScopeModes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Scope != "cli" || got[0].Mode != ModeGuarded ||
		got[1].Scope != "dashboard" || got[1].Mode != ModeAuto ||
		got[2].Scope != "telegram:5:0" || got[2].Mode != ModeReadOnly {
		t.Fatalf("%+v", got)
	}
	for _, r := range got {
		if r.SetAt.Before(before) || r.SetAt.After(time.Now().Add(time.Second)) {
			t.Fatalf("set_at of %s: %v", r.Scope, r.SetAt)
		}
	}
	// The rows are closed: a second query on the one connection does not wait.
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if m, err := g.ModeCheck(qctx, "dashboard"); err != nil || m != ModeAuto {
		t.Fatal(m, err)
	}
	if rows, err := (&Gate{}).ScopeModes(ctx); err != nil || rows != nil {
		t.Fatal(rows, err)
	}
}

func TestHasAutoScope(t *testing.T) {
	g := newGate(t, "manual", "deny")
	has := func() bool {
		t.Helper()
		ok, err := g.HasAutoScope(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if has() {
		t.Fatal("an empty table has no auto scope")
	}
	for scope, mode := range map[string]string{"telegram:1:0": ModeGuarded, "telegram:2:0": ModeReadOnly} {
		if err := g.SetMode(ctx, scope, mode); err != nil {
			t.Fatal(err)
		}
	}
	if has() {
		t.Fatal("guarded and read-only rows are not auto")
	}
	// A row with the old spelling reads as auto.
	if _, err := g.DB.ExecContext(ctx, "INSERT INTO chat_modes(scope, mode, set_at) VALUES ('cli', 'full', 1)"); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("a stored full row reads as auto")
	}
	if _, err := g.DB.ExecContext(ctx, "DELETE FROM chat_modes WHERE scope='cli'"); err != nil {
		t.Fatal(err)
	}
	if err := g.SetMode(ctx, "dashboard", ModeAuto); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("a stored auto row")
	}
	// A nil gate and a gate with no DB give false and no error.
	var none *Gate
	if ok, err := none.HasAutoScope(ctx); ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := (&Gate{}).HasAutoScope(ctx); ok || err != nil {
		t.Fatal(ok, err)
	}
}

// A chat id that is a prefix of another chat id keeps the mode of the other chat.
func TestMoveModeScopes(t *testing.T) {
	g := newGate(t, "manual", "deny")
	for scope, mode := range map[string]string{
		"telegram:-100:0":     ModeReadOnly,
		"telegram:-100:7":     ModeAuto,
		"telegram:-1001234:0": ModeAuto,
		"telegram:-200:7":     ModeReadOnly, // newer row of the new chat, same thread
	} {
		if err := g.SetMode(ctx, scope, mode); err != nil {
			t.Fatal(err)
		}
	}
	n, err := g.MoveModeScopes(ctx, "telegram:-100:", "telegram:-200:")
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	for scope, want := range map[string]string{
		"telegram:-200:0":     ModeReadOnly,
		"telegram:-200:7":     ModeReadOnly,
		"telegram:-1001234:0": ModeAuto,
		"telegram:-100:0":     "",
		"telegram:-100:7":     "",
	} {
		if got := g.ModeOf(ctx, scope); got != want {
			t.Errorf("%s: got %q, want %q", scope, got, want)
		}
	}
}

// ownerGate returns a gate with the given ChatMode and an owner hook that gives owner and
// counts its calls in *calls.
func ownerGate(t *testing.T, chatMode string, owner bool, calls *int) *Gate {
	t.Helper()
	g := newGate(t, "manual", "deny")
	g.ChatMode = chatMode
	g.OwnerPrivateChat = func(context.Context, int64) bool {
		if calls != nil {
			*calls++
		}
		return owner
	}
	return g
}

func TestSingleOwnerScope(t *testing.T) {
	g := ownerGate(t, "full", true, nil)
	for scope, want := range map[string]bool{
		"cli":                true,
		"dashboard":          true,
		"telegram:123:0":     true,
		"telegram:123:7":     true,
		"telegram:-100555:0": false,
		"telegram:-5:0":      false,
		"telegram:0:0":       false,
		"telegram:+5:0":      false,
		"telegram:5:0:x":     false,
		"telegram:abc:0":     false,
		"telegram::0":        false,
		"":                   false,
		"slack:1:0":          false,
	} {
		if got := g.SingleOwner(ctx, scope); got != want {
			t.Errorf("SingleOwner(%q) = %v, want %v", scope, got, want)
		}
	}
	var nilGate *Gate
	if nilGate.SingleOwner(ctx, "cli") {
		t.Fatal("a nil gate must give false")
	}
}

func TestOwnerPrivateChatHook(t *testing.T) {
	calls := 0
	g := ownerGate(t, "full", false, &calls)
	if m := g.DefaultMode(ctx, "telegram:123:0"); m != ModeGuarded {
		t.Fatalf("a refused owner hook must give guarded, got %q", m)
	}
	if calls != 1 {
		t.Fatalf("the hook must run one time, ran %d", calls)
	}
	// A nil hook gives guarded.
	g.OwnerPrivateChat = nil
	if m := g.DefaultMode(ctx, "telegram:123:0"); m != ModeGuarded {
		t.Fatalf("a nil hook must give guarded, got %q", m)
	}
	// cli and dashboard never call the hook.
	calls = 0
	g = ownerGate(t, "full", false, &calls)
	for _, scope := range []string{"cli", "dashboard"} {
		if m := g.DefaultMode(ctx, scope); m != ModeAuto {
			t.Fatalf("%s: got %q", scope, m)
		}
	}
	if calls != 0 {
		t.Fatalf("cli and dashboard called the hook %d times", calls)
	}
	// ChatMode guarded, or empty, gives guarded for each scope.
	for _, cm := range []string{"guarded", ""} {
		g = ownerGate(t, cm, true, nil)
		if m := g.DefaultMode(ctx, "cli"); m != ModeGuarded {
			t.Fatalf("ChatMode %q: got %q", cm, m)
		}
	}
	// An empty scope and a nil gate give guarded.
	if m := ownerGate(t, "full", true, nil).DefaultMode(ctx, ""); m != ModeGuarded {
		t.Fatal(m)
	}
	var nilGate *Gate
	if m := nilGate.DefaultMode(ctx, "cli"); m != ModeGuarded {
		t.Fatal(m)
	}
}

func TestModeStateDefault(t *testing.T) {
	g := ownerGate(t, "full", true, nil)
	check := func(scope, wantMode string, wantDefault bool) {
		t.Helper()
		mode, isDefault, err := g.modeState(ctx, scope, true)
		if err != nil || mode != wantMode || isDefault != wantDefault {
			t.Fatalf("%s: got %q, %v, %v; want %q, %v", scope, mode, isDefault, err, wantMode, wantDefault)
		}
	}
	check("cli", ModeAuto, true)
	check("telegram:-100555:0", "", true) // a group stays guarded
	put := func(scope, mode string) {
		t.Helper()
		if _, err := g.DB.ExecContext(ctx, "INSERT INTO chat_modes(scope, mode, set_at) VALUES (?, ?, 1) ON CONFLICT(scope) DO UPDATE SET mode=excluded.mode", scope, mode); err != nil {
			t.Fatal(err)
		}
	}
	put("cli", "guarded")
	check("cli", "", false)
	put("cli", "full")
	check("cli", ModeAuto, false)
	put("cli", "read-only")
	check("cli", ModeReadOnly, false)
	put("cli", "bogus")
	check("cli", "", false) // an unknown value never gives the default
	// ChatMode guarded, and ChatMode "", give guarded as the default.
	for _, cm := range []string{"guarded", ""} {
		g2 := ownerGate(t, cm, true, nil)
		mode, isDefault, err := g2.modeState(ctx, "cli", true)
		if err != nil || mode != "" || !isDefault {
			t.Fatalf("ChatMode %q: got %q, %v, %v", cm, mode, isDefault, err)
		}
	}
	// The exported functions follow modeState.
	put("cli", "full")
	if m, d := g.ModeInfo(ctx, "cli"); m != ModeAuto || d {
		t.Fatal(m, d)
	}
	if _, err := g.DB.ExecContext(ctx, "DELETE FROM chat_modes"); err != nil {
		t.Fatal(err)
	}
	// ModeCheck reads only the stored row: its callers test only for read-only.
	if m, err := g.ModeCheck(ctx, "cli"); err != nil || m != "" {
		t.Fatal(m, err)
	}
	if m := g.ModeOf(ctx, "cli"); m != ModeAuto {
		t.Fatal(m)
	}
}

func TestModeStateErrorNeverFull(t *testing.T) {
	g := ownerGate(t, "full", true, nil)
	if _, err := g.DB.ExecContext(ctx, "DROP TABLE chat_modes"); err != nil {
		t.Fatal(err)
	}
	if m, d := g.ModeInfo(ctx, "cli"); m != "" || d {
		t.Fatalf("a query error must give guarded and not default: %q, %v", m, d)
	}
	if m := g.ModeOf(ctx, "cli"); m != "" {
		t.Fatalf("ModeOf must give guarded on an error: %q", m)
	}
	if m, err := g.ModeCheck(ctx, "cli"); err == nil || m != "" {
		t.Fatalf("ModeCheck must return the error: %q, %v", m, err)
	}
}

func TestModeStateEmptyScope(t *testing.T) {
	g := ownerGate(t, "full", true, nil)
	// A dropped table makes any query fail, so a nil error proves that no query ran.
	if _, err := g.DB.ExecContext(ctx, "DROP TABLE chat_modes"); err != nil {
		t.Fatal(err)
	}
	mode, isDefault, err := g.modeState(ctx, "", true)
	if mode != "" || isDefault || err != nil {
		t.Fatalf("got %q, %v, %v", mode, isDefault, err)
	}
	if mode, isDefault, err = (&Gate{ChatMode: "full"}).modeState(ctx, "cli", true); mode != "" || isDefault || err != nil {
		t.Fatalf("a nil DB gives guarded with no default: %q, %v, %v", mode, isDefault, err)
	}
}

func TestSetModeGuardedStoresRow(t *testing.T) {
	g := ownerGate(t, "full", true, nil)
	if m, d := g.ModeInfo(ctx, "cli"); m != ModeAuto || !d {
		t.Fatalf("the default of cli is full: %q, %v", m, d)
	}
	if err := g.SetMode(ctx, "cli", ModeGuarded); err != nil {
		t.Fatal(err)
	}
	// The row beats the default, and it stays after a change of ChatMode.
	if m, d := g.ModeInfo(ctx, "cli"); m != "" || d {
		t.Fatalf("a guarded row must win over the default: %q, %v", m, d)
	}
	if m := g.ModeOf(ctx, "cli"); m != "" {
		t.Fatalf("the row must keep guarded: %q", m)
	}
	rows, err := g.ScopeModes(ctx)
	if err != nil || len(rows) != 1 || rows[0].Scope != "cli" || rows[0].Mode != ModeGuarded {
		t.Fatal(rows, err)
	}
	n, err := g.MoveModeScopes(ctx, "cli", "dashboard")
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if m, d := g.ModeInfo(ctx, "dashboard"); m != "" || d {
		t.Fatalf("the moved row must keep guarded: %q, %v", m, d)
	}
}

// TestModeCheckSkipsOwnerHook: Dispatch calls ModeCheck at each tool call. A scope with no row
// gives "" with no call of the owner hook, because a default is never read-only.
func TestModeCheckSkipsOwnerHook(t *testing.T) {
	calls := 0
	g := ownerGate(t, "full", true, &calls)
	if m, err := g.ModeCheck(ctx, "telegram:123:0"); err != nil || m != "" || calls != 0 {
		t.Fatal(m, err, calls)
	}
	if m, isDefault := g.ModeInfo(ctx, "telegram:123:0"); m != ModeAuto || !isDefault || calls != 1 {
		t.Fatal(m, isDefault, calls)
	}
	if err := g.SetMode(ctx, "telegram:123:0", ModeReadOnly); err != nil {
		t.Fatal(err)
	}
	if m, err := g.ModeCheck(ctx, "telegram:123:0"); err != nil || m != ModeReadOnly {
		t.Fatal(m, err)
	}
}
