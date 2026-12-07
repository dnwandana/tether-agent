package dashboard

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// AccessView is the pairing state of the Access page.
type AccessView struct {
	PairingOn bool         `json:"pairing_on"` // false when Telegram is off
	Pending   []PairingRow `json:"pending"`
	Approved  []PairingRow `json:"approved"`
	Revoked   []PairingRow `json:"revoked"`
	// LockedUntil is the end of the lockout; null when not locked.
	LockedUntil *time.Time `json:"locked_until"`
	// TriesLeft is the failed approvals left before the lockout; 0 while locked; null when not known.
	TriesLeft *int `json:"tries_left"`
}

// AccessAPI serves the Access page and the Getting started page.
type AccessAPI struct {
	pairing PairingFuncs
	setup   func(ctx context.Context) []SetupStep
	redact  func(string) string
	log     *slog.Logger
}

// NewAccessAPI returns the routes of the Access page and the Getting started page.
func NewAccessAPI(p PairingFuncs, setup func(ctx context.Context) []SetupStep, redact func(string) string, log *slog.Logger) *AccessAPI {
	return &AccessAPI{pairing: p, setup: setup, redact: redact, log: log}
}

// fail logs err and sends it to the page with the status, masked.
func (a *AccessAPI) fail(w http.ResponseWriter, r *http.Request, status int, err error) {
	if a.log != nil {
		a.log.Warn("dashboard: "+r.URL.Path+" failed", "err", err.Error())
	}
	writeErr(w, status, maskErr(a.redact, err))
}

// Register adds the pairing and setup routes to mux.
func (a *AccessAPI) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/pairing", a.list)
	mux.HandleFunc("POST /api/pairing/approve", a.approve)
	mux.HandleFunc("POST /api/pairing/revoke", a.revoke)
	mux.HandleFunc("GET /api/setup", a.setupSteps)
}

// accessBodyMax is the size limit of the body of an approve or a revoke request.
const accessBodyMax = 1 << 10

const accessOffText = "Pairing needs Telegram. Set telegram.enabled: true and restart the gateway."

// view reads the pairing rows and splits them by status.
func (a *AccessAPI) view(ctx context.Context) (AccessView, error) {
	v := AccessView{Pending: []PairingRow{}, Approved: []PairingRow{}, Revoked: []PairingRow{}}
	if a.pairing.List == nil {
		return v, nil
	}
	v.PairingOn = true
	if a.pairing.TriesLeft != nil {
		n, err := a.pairing.TriesLeft(ctx)
		if err != nil {
			return v, err
		}
		v.TriesLeft = &n
	}
	if a.pairing.LockedUntil != nil {
		t, err := a.pairing.LockedUntil(ctx)
		if err != nil {
			return v, err
		}
		if !t.IsZero() {
			v.LockedUntil = &t
		}
	}
	if a.pairing.ListRevoked != nil {
		rows, err := a.pairing.ListRevoked(ctx)
		if err != nil {
			return v, err
		}
		v.Revoked = append(v.Revoked, rows...)
	}
	rows, err := a.pairing.List(ctx)
	if err != nil {
		return v, err
	}
	for _, r := range rows {
		switch r.Status {
		case "pending":
			v.Pending = append(v.Pending, r)
		case "approved":
			v.Approved = append(v.Approved, r)
		}
	}
	return v, nil
}

func (a *AccessAPI) sendView(w http.ResponseWriter, r *http.Request) {
	v, err := a.view(r.Context())
	if err != nil {
		fail(w, a.log, a.redact, err)
		return
	}
	respondJSON(w, http.StatusOK, v)
}

func (a *AccessAPI) list(w http.ResponseWriter, r *http.Request) { a.sendView(w, r) }

func (a *AccessAPI) approve(w http.ResponseWriter, r *http.Request) {
	if a.pairing.Approve == nil {
		writeErr(w, http.StatusConflict, accessOffText)
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if !decodeBody(w, r, accessBodyMax, &body, decodeOptions{BadText: "The request body is not valid JSON."}) {
		return
	}
	code := strings.TrimSpace(body.Code)
	if code == "" {
		writeErr(w, http.StatusBadRequest, "Type the pairing code.")
		return
	}
	if err := a.pairing.Approve(r.Context(), code); err != nil {
		a.fail(w, r, http.StatusBadRequest, err)
		return
	}
	a.sendView(w, r)
}

func (a *AccessAPI) revoke(w http.ResponseWriter, r *http.Request) {
	if a.pairing.Revoke == nil {
		writeErr(w, http.StatusConflict, accessOffText)
		return
	}
	var body struct {
		Platform string `json:"platform"`
		UserID   string `json:"user_id"`
	}
	if !decodeBody(w, r, accessBodyMax, &body, decodeOptions{BadText: "The request body is not valid JSON."}) {
		return
	}
	platform, userID := strings.TrimSpace(body.Platform), strings.TrimSpace(body.UserID)
	if platform == "" || userID == "" {
		writeErr(w, http.StatusBadRequest, "Give the platform and the user id.")
		return
	}
	if err := a.pairing.Revoke(r.Context(), platform, userID); err != nil {
		a.fail(w, r, http.StatusBadRequest, err)
		return
	}
	a.sendView(w, r)
}

func (a *AccessAPI) setupSteps(w http.ResponseWriter, r *http.Request) {
	steps := []SetupStep{}
	if a.setup != nil {
		if got := a.setup(r.Context()); got != nil {
			steps = got
		}
	}
	respondJSON(w, http.StatusOK, steps)
}

// SetupStep is registered in deps.go, so only AccessView is registered here.
func init() { registerAPI(AccessView{}) }
