package telegram

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// pairClock is a settable clock for the pairing tests.
type pairClock struct{ t time.Time }

func (c *pairClock) now() time.Time          { return c.t }
func (c *pairClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func pairStore(t *testing.T) (*Pairing, *pairClock) {
	t.Helper()
	clk := &pairClock{t: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)}
	return &Pairing{DB: openTestDB(t), Now: clk.now}, clk
}

func mustRequest(t *testing.T, p *Pairing, userID string) string {
	t.Helper()
	code, _, err := p.Request(ctx, "telegram", userID, "user"+userID)
	if err != nil || code == "" {
		t.Fatalf("request for %s: code %q, err %v", userID, code, err)
	}
	return code
}

func TestCodeShapeAndReply(t *testing.T) {
	p, _ := pairStore(t)
	code, reply, err := p.Request(ctx, "telegram", "6", "ana")
	if err != nil || len(code) != PairCodeLen || strings.ContainsAny(code, "0O1I") {
		t.Fatal(code, err)
	}
	for _, r := range code {
		if !strings.ContainsRune(PairAlphabet, r) {
			t.Fatalf("code %q has %q, which is not in the alphabet", code, r)
		}
	}
	if reply != PairReply("telegram", code, 0) {
		t.Fatal(reply)
	}
}

func TestPairReplyText(t *testing.T) {
	want := "🔐 **Pairing needed**\nI do not know you yet. Your pairing code is `K7QM2XPA`.\n\n" +
		"Ask the owner to run this command:\n`tether pairing approve telegram K7QM2XPA`\n" +
		"_The code expires in 1 hour._"
	if got := PairReply("telegram", "K7QM2XPA", 0); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if PairBusyReply != "⏳ **Too many pairing requests**\nTry again later." {
		t.Fatal(PairBusyReply)
	}
	// The italic line keeps its markup on Telegram.
	if got := ToMarkdownV2(PairReply("telegram", "K7QM2XPA", 0)); !strings.HasSuffix(got, "\n_The code expires in 1 hour\\._") {
		t.Fatal(got)
	}
	for d, want := range map[time.Duration]string{time.Hour: "1 hour", 2 * time.Hour: "2 hours",
		30 * time.Minute: "30 minutes", time.Minute: "1 minute"} {
		if got := durationText(d); got != want {
			t.Errorf("durationText(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestCodeStoredAsHash(t *testing.T) {
	p, _ := pairStore(t)
	code := mustRequest(t, p, "6")
	var stored string
	if err := p.DB.QueryRow("SELECT code FROM pairing WHERE user_id='6'").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == "" || strings.Contains(stored, code) {
		t.Fatalf("the table holds the plain code: %q", stored)
	}
}

func TestCodeUsesAlphabetWithoutBias(t *testing.T) {
	// Byte i maps to letter i. No byte is rejected, because the alphabet
	// has 32 letters and 256 is a multiple of 32.
	src := make([]byte, 0, 64)
	for i := range 32 {
		src = append(src, byte(i))
	}
	got, err := newPairCode(bytes.NewReader(src[:PairCodeLen]))
	if err != nil {
		t.Fatal(err)
	}
	if got != PairAlphabet[:PairCodeLen] {
		t.Fatalf("got %q", got)
	}
}

func TestApproveThenAllowed(t *testing.T) {
	p, _ := pairStore(t)
	code := mustRequest(t, p, "6")
	if p.IsApproved(ctx, "telegram", "6") {
		t.Fatal("approved before approve")
	}
	// The owner can type the code in lower case with spaces around it.
	uid, err := p.Approve(ctx, "telegram", " "+strings.ToLower(code)+" ")
	if err != nil || uid != "6" {
		t.Fatal(uid, err)
	}
	if !p.IsApproved(ctx, "telegram", "6") {
		t.Fatal("not approved")
	}
	if p.IsApproved(ctx, "other", "6") {
		t.Fatal("approval leaked to another platform")
	}
	// A code works once.
	if _, err := p.Approve(ctx, "telegram", code); !errors.Is(err, ErrPairCodeNotFound) {
		t.Fatal(err)
	}
}

func TestExpiresAfter1h(t *testing.T) {
	p, clk := pairStore(t)
	code := mustRequest(t, p, "6")
	clk.advance(61 * time.Minute)
	_, err := p.Approve(ctx, "telegram", code)
	if !errors.Is(err, ErrPairCodeExpired) || !strings.Contains(err.Error(), "expired") {
		t.Fatal(err)
	}
	if p.IsApproved(ctx, "telegram", "6") {
		t.Fatal("expired code approved the user")
	}
}

func TestOneRequestPer10Min(t *testing.T) {
	p, clk := pairStore(t)
	first := mustRequest(t, p, "6")
	// Hermes stays silent for a second request in 10 min, so the user does
	// not get a reply for each message.
	clk.advance(9 * time.Minute)
	code, reply, err := p.Request(ctx, "telegram", "6", "ana")
	if !errors.Is(err, ErrPairRateLimited) || code != "" || reply != "" {
		t.Fatal(code, reply, err)
	}
	var n int
	if err := p.DB.QueryRow("SELECT count(*) FROM pairing").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// The first code still works.
	if uid, err := p.Approve(ctx, "telegram", first); err != nil || uid != "6" {
		t.Fatal(uid, err)
	}
}

func TestNewCodeAfter10MinReplacesOld(t *testing.T) {
	p, clk := pairStore(t)
	first := mustRequest(t, p, "6")
	clk.advance(11 * time.Minute)
	second := mustRequest(t, p, "6")
	if _, err := p.Approve(ctx, "telegram", first); !errors.Is(err, ErrPairCodeNotFound) {
		t.Fatal(err)
	}
	if uid, err := p.Approve(ctx, "telegram", second); err != nil || uid != "6" {
		t.Fatal(uid, err)
	}
}

func TestMax3Pending(t *testing.T) {
	p, _ := pairStore(t)
	for _, u := range []string{"1", "2", "3"} {
		mustRequest(t, p, u)
	}
	code, reply, err := p.Request(ctx, "telegram", "4", "dan")
	if !errors.Is(err, ErrTooManyPending) || err.Error() != "too many pending pairing requests" || code != "" {
		t.Fatal(code, err)
	}
	if reply != PairBusyReply {
		t.Fatal(reply)
	}
	// Hermes records a rate limit, so the next message gets no reply.
	if _, reply, err := p.Request(ctx, "telegram", "4", "dan"); !errors.Is(err, ErrPairRateLimited) || reply != "" {
		t.Fatal(reply, err)
	}
	// Another platform has its own limit.
	if code, _, err := p.Request(ctx, "other", "4", "dan"); err != nil || code == "" {
		t.Fatal(code, err)
	}
}

func TestExpiredCodesDoNotCountAsPending(t *testing.T) {
	p, clk := pairStore(t)
	for _, u := range []string{"1", "2", "3"} {
		mustRequest(t, p, u)
	}
	clk.advance(61 * time.Minute)
	mustRequest(t, p, "4")
}

func TestLockoutAfterFailures(t *testing.T) {
	p, clk := pairStore(t)
	code := mustRequest(t, p, "6")
	for i := range PairMaxFailures {
		if _, err := p.Approve(ctx, "telegram", "AAAAAAAA"); !errors.Is(err, ErrPairCodeNotFound) {
			t.Fatalf("failure %d: %v", i+1, err)
		}
	}
	if _, err := p.Approve(ctx, "telegram", code); !errors.Is(err, ErrPairLockedOut) {
		t.Fatal(err)
	}
	if p.IsApproved(ctx, "telegram", "6") {
		t.Fatal("approved during the lockout")
	}
	// A request during the lockout gets the busy reply (Hermes).
	if _, reply, err := p.Request(ctx, "telegram", "7", "bo"); !errors.Is(err, ErrPairLockedOut) || reply != PairBusyReply {
		t.Fatal(reply, err)
	}
	// The lockout is for one platform only.
	other := mustRequestOn(t, p, "other", "8")
	if _, err := p.Approve(ctx, "other", other); err != nil {
		t.Fatal(err)
	}
	// The lockout ends after 1 h. The first code expired in that time.
	clk.advance(61 * time.Minute)
	if _, err := p.Approve(ctx, "telegram", code); !errors.Is(err, ErrPairCodeExpired) {
		t.Fatal(err)
	}
	fresh := mustRequest(t, p, "9")
	if uid, err := p.Approve(ctx, "telegram", fresh); err != nil || uid != "9" {
		t.Fatal(uid, err)
	}
}

func TestLockoutResetsFailureCount(t *testing.T) {
	p, clk := pairStore(t)
	for range PairMaxFailures {
		_, _ = p.Approve(ctx, "telegram", "AAAAAAAA")
	}
	clk.advance(61 * time.Minute)
	// Four new failures do not start a new lockout.
	for range PairMaxFailures - 1 {
		_, _ = p.Approve(ctx, "telegram", "AAAAAAAA")
	}
	code := mustRequest(t, p, "6")
	if _, err := p.Approve(ctx, "telegram", code); err != nil {
		t.Fatal(err)
	}
}

func mustRequestOn(t *testing.T, p *Pairing, platform, userID string) string {
	t.Helper()
	code, _, err := p.Request(ctx, platform, userID, "")
	if err != nil || code == "" {
		t.Fatalf("request on %s: code %q, err %v", platform, code, err)
	}
	return code
}

func TestListAndRevoke(t *testing.T) {
	p, clk := pairStore(t)
	code := mustRequest(t, p, "6")
	mustRequest(t, p, "7")
	if _, err := p.Approve(ctx, "telegram", code); err != nil {
		t.Fatal(err)
	}
	clk.advance(5 * time.Minute)
	rows, err := p.List(ctx, "telegram")
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	byUser := map[string]PairRow{}
	for _, r := range rows {
		byUser[r.UserID] = r
	}
	if byUser["6"].Status != PairApproved || byUser["6"].UserName != "user6" || byUser["6"].ApprovedAt.IsZero() {
		t.Fatalf("%+v", byUser["6"])
	}
	if byUser["7"].Status != PairPending || byUser["7"].ExpiresAt.Sub(byUser["7"].CreatedAt) != time.Hour {
		t.Fatalf("%+v", byUser["7"])
	}
	if err := p.Revoke(ctx, "telegram", "6"); err != nil {
		t.Fatal(err)
	}
	if p.IsApproved(ctx, "telegram", "6") {
		t.Fatal("still approved after revoke")
	}
	if err := p.Revoke(ctx, "telegram", "6"); !errors.Is(err, ErrPairUserNotFound) {
		t.Fatal(err)
	}
	// List does not show revoked rows or expired codes.
	clk.advance(time.Hour)
	if rows, err := p.List(ctx, ""); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestRequestAfterRevoke(t *testing.T) {
	p, clk := pairStore(t)
	code := mustRequest(t, p, "6")
	if _, err := p.Approve(ctx, "telegram", code); err != nil {
		t.Fatal(err)
	}
	if err := p.Revoke(ctx, "telegram", "6"); err != nil {
		t.Fatal(err)
	}
	clk.advance(11 * time.Minute)
	again := mustRequest(t, p, "6")
	if uid, err := p.Approve(ctx, "telegram", again); err != nil || uid != "6" {
		t.Fatal(uid, err)
	}
}

func TestPairingCodeTTL(t *testing.T) {
	p, clk := pairStore(t)
	p.CodeTTL = 30 * time.Minute
	code, reply, err := p.Request(ctx, "telegram", "6", "ana")
	if err != nil {
		t.Fatal(err)
	}
	if reply != PairReply("telegram", code, 30*time.Minute) || !strings.HasSuffix(reply, "_The code expires in 30 minutes._") {
		t.Fatal(reply)
	}
	clk.advance(31 * time.Minute)
	if _, err := p.Approve(ctx, "telegram", code); !errors.Is(err, ErrPairCodeExpired) {
		t.Fatal(err)
	}
}

func TestPairReplyShowsTTL(t *testing.T) {
	for ttl, want := range map[time.Duration]string{
		0: "1 hour", -time.Minute: "1 hour", time.Hour: "1 hour", 2 * time.Hour: "2 hours",
		90 * time.Minute: "90 minutes", 30 * time.Minute: "30 minutes", time.Minute: "1 minute",
		90 * time.Second: "90 seconds", 45 * time.Second: "45 seconds", time.Second: "1 second",
	} {
		if got := PairReply("telegram", "K7QM2XPA", ttl); !strings.HasSuffix(got, "\n_The code expires in "+want+"._") {
			t.Errorf("ttl %v: %q", ttl, got)
		}
	}
}

func TestTriesLeft(t *testing.T) {
	p, clk := pairStore(t)
	if n, err := p.TriesLeft(ctx, "telegram"); err != nil || n != PairMaxFailures {
		t.Fatal(n, err)
	}
	_, _ = p.Approve(ctx, "telegram", "AAAAAAAA")
	_, _ = p.Approve(ctx, "telegram", "AAAAAAAA")
	if n, err := p.TriesLeft(ctx, "telegram"); err != nil || n != PairMaxFailures-2 {
		t.Fatal(n, err)
	}
	for range PairMaxFailures - 2 {
		_, _ = p.Approve(ctx, "telegram", "AAAAAAAA")
	}
	if n, err := p.TriesLeft(ctx, "telegram"); err != nil || n != 0 {
		t.Fatalf("locked: %d %v", n, err)
	}
	clk.advance(61 * time.Minute)
	if n, err := p.TriesLeft(ctx, "telegram"); err != nil || n != PairMaxFailures {
		t.Fatalf("after the lockout: %d %v", n, err)
	}
}

// ListRevoked lists the revoked users of one platform, newest request first. A new request
// takes the user out of the list.
func TestListRevoked(t *testing.T) {
	p, clk := pairStore(t)
	code := mustRequest(t, p, "6")
	if _, err := p.Approve(ctx, "telegram", code); err != nil {
		t.Fatal(err)
	}
	clk.advance(time.Minute)
	mustRequest(t, p, "7")
	mustRequestOn(t, p, "other", "8")
	for _, u := range []string{"6", "7"} {
		if err := p.Revoke(ctx, "telegram", u); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Revoke(ctx, "other", "8"); err != nil {
		t.Fatal(err)
	}
	rows, err := p.ListRevoked(ctx, "telegram")
	if err != nil || len(rows) != 2 || rows[0].UserID != "7" || rows[1].UserID != "6" ||
		rows[0].Status != PairRevoked || rows[0].UserName != "user7" || rows[0].Platform != "telegram" {
		t.Fatalf("%+v %v", rows, err)
	}
	if rows, err := p.ListRevoked(ctx, ""); err != nil || len(rows) != 3 {
		t.Fatalf("an empty platform lists all platforms: %+v %v", rows, err)
	}
	// A revoked user can send /start again. The new request is pending, not revoked.
	clk.advance(11 * time.Minute)
	mustRequest(t, p, "6")
	if rows, err := p.ListRevoked(ctx, "telegram"); err != nil || len(rows) != 1 || rows[0].UserID != "7" {
		t.Fatalf("%+v %v", rows, err)
	}
	if rows, err := (&Pairing{DB: openTestDB(t)}).ListRevoked(ctx, "telegram"); err != nil || len(rows) != 0 {
		t.Fatalf("%+v %v", rows, err)
	}
}

// LockedUntil gives the end of the lockout, and the zero time when the platform is not locked.
func TestLockedUntil(t *testing.T) {
	p, clk := pairStore(t)
	start := clk.now()
	mustRequest(t, p, "6")
	if until, err := p.LockedUntil(ctx, "telegram"); err != nil || !until.IsZero() {
		t.Fatal(until, err)
	}
	for range PairMaxFailures {
		if _, err := p.Approve(ctx, "telegram", "AAAAAAAA"); !errors.Is(err, ErrPairCodeNotFound) {
			t.Fatal(err)
		}
	}
	if until, err := p.LockedUntil(ctx, "telegram"); err != nil || !until.Equal(start.Add(PairLockout)) {
		t.Fatalf("got %v %v, want %v", until, err, start.Add(PairLockout))
	}
	if until, err := p.LockedUntil(ctx, "other"); err != nil || !until.IsZero() {
		t.Fatal("the lockout is for one platform only:", until, err)
	}
	clk.advance(PairLockout + time.Minute)
	if until, err := p.LockedUntil(ctx, "telegram"); err != nil || !until.IsZero() {
		t.Fatal("an old lockout gives the zero time:", until, err)
	}
}

// Approved tells a database error from a user with no approval.
func TestApprovedReturnsTheQueryError(t *testing.T) {
	p, _ := pairStore(t)
	code := mustRequest(t, p, "6")
	if ok, err := p.Approved(ctx, "telegram", "6"); ok || err != nil {
		t.Fatal("a pending user is not approved, with no error:", ok, err)
	}
	if _, err := p.Approve(ctx, "telegram", code); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.Approved(ctx, "telegram", "6"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := p.Approved(ctx, "other", "6"); ok || err != nil {
		t.Fatal("the approval is for one platform:", ok, err)
	}
	if _, err := p.DB.Exec(`DROP TABLE pairing`); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.Approved(ctx, "telegram", "6"); ok || err == nil {
		t.Fatal("a database error must reach the caller:", ok, err)
	}
	if p.IsApproved(ctx, "telegram", "6") {
		t.Fatal("IsApproved gives false for a database error")
	}
}
