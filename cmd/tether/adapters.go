package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/dashboard"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/setup"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/update"
)

// pairingRows converts the pairing rows for the dashboard. Since is ApprovedAt for an
// approved user, else CreatedAt.
func pairingRows(in []telegram.PairRow) []dashboard.PairingRow {
	out := make([]dashboard.PairingRow, 0, len(in))
	for _, r := range in {
		since := r.CreatedAt
		if r.Status == telegram.PairApproved {
			since = r.ApprovedAt
		}
		out = append(out, dashboard.PairingRow{Platform: r.Platform, UserID: r.UserID, Name: r.UserName,
			Status: r.Status, Since: since, Expires: r.ExpiresAt})
	}
	return out
}

// updateInfo converts an update check. writable is the result of update.CheckWritable.
func updateInfo(res update.Result, path string, writable error) dashboard.UpdateInfo {
	return dashboard.UpdateInfo{Current: res.Current, Latest: res.Available, Newer: res.State == update.StateNewer,
		NotesURL: "https://github.com/dnwandana/tether-agent/releases/tag/v" + res.Available,
		Writable: writable == nil, Path: path}
}

// notWritableError is the error of an update when this user cannot write the binary.
func notWritableError(path string) error {
	//lint:ignore ST1005 The page shows this text to the user as it is.
	return fmt.Errorf("The binary at %s is not writable by this user. Run `tether update` as a user who can write it.", path)
}

// setupSteps returns the Getting started steps from the running config and the last
// doctor result. It runs no check.
func setupSteps(cfg *config.Config, last []setup.Check) []dashboard.SetupStep {
	step := func(name string, ok bool, detail, cmd string) dashboard.SetupStep {
		if ok {
			return dashboard.SetupStep{Name: name, State: dashboard.SetupDone}
		}
		return dashboard.SetupStep{Name: name, State: dashboard.SetupOpen, Detail: detail, Command: cmd}
	}
	find := func(name string) (setup.Check, bool) {
		for _, c := range last {
			if c.Name == name {
				return c, true
			}
		}
		return setup.Check{}, false
	}
	noDoctor := func(name string) dashboard.SetupStep {
		return dashboard.SetupStep{Name: name, State: dashboard.SetupUnknown, Detail: "Run the doctor on the System page.", Command: "tether doctor"}
	}
	steps := []dashboard.SetupStep{
		step("Primary provider", cfg.Providers["primary"].Model != "", "No primary provider.", "tether setup"),
		step("Fallback entries", len(cfg.FallbackList()) > 0, "No fallback entry. A failed primary stops the turns.", "tether setup"),
		step("Telegram", cfg.Telegram.Enabled, "Telegram is off.", "tether setup"),
	}
	if last == nil {
		steps = append(steps, noDoctor("Host programs"), noDoctor("Service unit"))
	} else {
		hostOK, hostDetail := true, ""
		for _, n := range []string{"chrome", "ffmpeg"} {
			if c, ok := find(n); ok && c.Status != setup.StatusOK {
				hostOK, hostDetail = false, n+": "+c.Detail
				break
			}
		}
		steps = append(steps, step("Host programs", hostOK, hostDetail, "tether doctor"))
		unitOK, unitDetail := true, ""
		if c, ok := find("systemd unit"); ok && c.Status != setup.StatusOK {
			unitOK, unitDetail = false, c.Detail
		}
		steps = append(steps, step("Service unit", unitOK, unitDetail, "tether doctor"))
	}
	steps = append(steps,
		step("Dashboard", cfg.Dashboard.Enabled, "The dashboard is off.", "tether setup"),
		step("HTTPS", cfg.Dashboard.TLS() || strings.HasPrefix(cfg.Dashboard.PublicURL, "https://"),
			"Set dashboard.tls_cert and dashboard.tls_key, for example to the files of tailscale cert.",
			"tailscale cert <name>.<tailnet>.ts.net"))
	return steps
}

// gatewayDoctor builds the in-process doctor of the gateway. The dashboard and /doctor share
// it, so the limit of one run a minute covers both.
func gatewayDoctor(a *app.App, dir string) *setup.Doctor {
	return &setup.Doctor{DataDir: dir, HC: &http.Client{}, TelegramBase: telegramBaseURL, Version: version,
		ReleaseAPI: doctorReleaseAPI, InProcess: true, Cfg: a.Cfg}
}

// chatDoctor returns the doctor function of /doctor. A call within a minute of the last run
// gets the last result with cached true.
func chatDoctor(doc *setup.Doctor) func(ctx context.Context) ([]gateway.DoctorCheck, time.Time, bool) {
	return func(ctx context.Context) ([]gateway.DoctorCheck, time.Time, bool) {
		checks, at, err := doc.RunLimited(ctx, time.Now())
		return checks, at, err != nil
	}
}

// dashboardFuncs builds the functions of the dashboard that live in package main. doc is the
// shared in-process doctor of the gateway.
func dashboardFuncs(a *app.App, dir string, doc *setup.Doctor) app.DashboardFuncs {
	var mu sync.Mutex
	var last []setup.Check
	// With Telegram off, nobody can send /start, so the Access page shows pairing as off.
	var pairing dashboard.PairingFuncs
	if a.Telegram != nil {
		store := a.Telegram.Pair
		if store == nil {
			store = &telegram.Pairing{DB: a.DB, CodeTTL: time.Duration(a.Cfg.Telegram.PairingCodeTTLS) * time.Second}
		}
		pairing = dashboard.PairingFuncs{
			List: func(ctx context.Context) ([]dashboard.PairingRow, error) {
				rows, err := store.List(ctx, defaultPairPlatform)
				if err != nil {
					return nil, err
				}
				return pairingRows(rows), nil
			},
			Approve: func(ctx context.Context, code string) error {
				_, err := store.Approve(ctx, defaultPairPlatform, code)
				return err
			},
			Revoke: func(ctx context.Context, platform, userID string) error {
				return store.Revoke(ctx, platform, userID)
			},
			TriesLeft: func(ctx context.Context) (int, error) {
				return store.TriesLeft(ctx, defaultPairPlatform)
			},
			ListRevoked: func(ctx context.Context) ([]dashboard.PairingRow, error) {
				rows, err := store.ListRevoked(ctx, defaultPairPlatform)
				if err != nil {
					return nil, err
				}
				return pairingRows(rows), nil
			},
			LockedUntil: func(ctx context.Context) (time.Time, error) {
				return store.LockedUntil(ctx, defaultPairPlatform)
			},
		}
	}
	updater := newUpdater(io.Discard, time.Duration(a.Cfg.Update.DownloadTimeoutS)*time.Second,
		time.Duration(a.Cfg.Update.APITimeoutS)*time.Second)
	return app.DashboardFuncs{
		Doctor: func(ctx context.Context) ([]dashboard.DoctorCheck, time.Time, error) {
			checks, at, err := doc.RunLimited(ctx, time.Now())
			if err == nil {
				mu.Lock()
				last = checks
				mu.Unlock()
			}
			return checks, at, err
		},
		UpdateCheck: func(ctx context.Context) (dashboard.UpdateInfo, error) {
			skipped, _ := update.ReadSkipped(dir)
			res, err := updater.Run(ctx, update.Options{Check: true, Skip: skipped})
			if err != nil {
				return dashboard.UpdateInfo{}, err
			}
			path, err := update.ExecutablePath()
			if err != nil {
				return dashboard.UpdateInfo{}, err
			}
			return updateInfo(res, path, update.CheckWritable(path)), nil
		},
		UpdateRun: func(ctx context.Context) error {
			path, err := update.ExecutablePath()
			if err != nil {
				return err
			}
			if update.CheckWritable(path) != nil {
				return notWritableError(path)
			}
			skipped, _ := update.ReadSkipped(dir)
			res, err := updater.Run(ctx, update.Options{Skip: skipped})
			if err == nil && res.State == update.StateUpdated {
				if perr := writeProbation(dir, res); perr != nil {
					a.Log.Warn("update: cannot start the probation of the new release", "err", perr.Error())
				}
			}
			return err
		},
		Pairing: pairing,
		SetupState: func(ctx context.Context) []dashboard.SetupStep {
			mu.Lock()
			cp := slices.Clone(last)
			mu.Unlock()
			return setupSteps(a.Cfg, cp)
		},
	}
}
