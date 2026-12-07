package dashboard

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/backup"
)

// OpsOptions holds what the routes of the operations page need.
type OpsOptions struct {
	DataDir    string // the data dir; the archives are in <DataDir>/backups
	ConfigPath string // the config.yaml of the running gateway
	Version    string // goes into the backup manifest
	DotEnv     func() (map[string]string, error)
	Redact     func(string) string
	// Log gets the errors of the routes. Nil logs nothing.
	Log         *slog.Logger
	Tasks       *Tasks
	UpdateCheck func(ctx context.Context) (UpdateInfo, error)
	UpdateRun   func(ctx context.Context) error
	Now         func() time.Time // nil means time.Now
}

// updateCacheTTL is how long GET /api/update keeps the result of a GitHub check. The
// unauthenticated GitHub limit is 60 requests an hour.
const updateCacheTTL = 10 * time.Minute

// OpsAPI serves the operations page.
type OpsAPI struct {
	o  OpsOptions
	mu sync.Mutex
	// checking lets one update check run at a time, so two page loads make one call.
	checking sync.Mutex
	update   UpdateInfo
	updateAt time.Time
}

// ConfigView is the masked config.yaml.
type ConfigView struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// BackupFile is one archive in the backups folder.
type BackupFile struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// BackupView lists the archives, newest first.
type BackupView struct {
	Dir   string       `json:"dir"`
	Files []BackupFile `json:"files"`
}

func init() { registerAPI(ConfigView{}, BackupView{}, BackupFile{}) }

// NewOpsAPI returns the routes of the operations page.
func NewOpsAPI(o OpsOptions) *OpsAPI {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &OpsAPI{o: o}
}

// checkUpdate returns the update check. When fresh is false, a result that is younger than
// updateCacheTTL is the answer. An error is not stored. The lock is not held during the call.
func (a *OpsAPI) checkUpdate(ctx context.Context, fresh bool) (UpdateInfo, error) {
	cached := func() (UpdateInfo, bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !a.updateAt.IsZero() && a.o.Now().Sub(a.updateAt) < updateCacheTTL {
			return a.update, true
		}
		return UpdateInfo{}, false
	}
	if !fresh {
		if info, ok := cached(); ok {
			return info, nil
		}
	}
	a.checking.Lock()
	defer a.checking.Unlock()
	// A check that ran while this call waited filled the cache.
	if !fresh {
		if info, ok := cached(); ok {
			return info, nil
		}
	}
	info, err := a.o.UpdateCheck(ctx)
	if err != nil {
		return UpdateInfo{}, err
	}
	info.CheckedAt = a.o.Now()
	a.mu.Lock()
	a.update, a.updateAt = info, info.CheckedAt
	a.mu.Unlock()
	return info, nil
}

// Register adds the routes to mux.
func (a *OpsAPI) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/config", a.config)
	mux.HandleFunc("GET /api/backup", a.backups)
	mux.HandleFunc("POST /api/backup", a.backupStart)
	mux.HandleFunc("GET /api/backup/{file}", a.download)
	mux.HandleFunc("GET /api/update", a.updateInfo)
	mux.HandleFunc("POST /api/update", a.updateStart)
}

func (a *OpsAPI) backupDir() string { return filepath.Join(a.o.DataDir, "backups") }

func (a *OpsAPI) config(w http.ResponseWriter, r *http.Request) {
	raw, err := os.ReadFile(a.o.ConfigPath)
	if errors.Is(err, os.ErrNotExist) {
		writeErr(w, http.StatusNotFound, "No config.yaml in the data dir.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Cannot read config.yaml.")
		return
	}
	masked, err := backup.MaskConfig(raw)
	if err != nil {
		fail(w, a.o.Log, a.o.Redact, err)
		return
	}
	text := string(masked)
	if a.o.Redact != nil {
		text = a.o.Redact(text)
	}
	respondJSON(w, http.StatusOK, ConfigView{Path: a.o.ConfigPath, Text: text})
}

func (a *OpsAPI) backups(w http.ResponseWriter, r *http.Request) {
	v := BackupView{Dir: a.backupDir(), Files: []BackupFile{}}
	entries, _ := os.ReadDir(v.Dir)
	for _, e := range entries {
		n := e.Name()
		if !strings.HasPrefix(n, "tether-backup-") || !strings.HasSuffix(n, ".tar.gz") {
			continue
		}
		fi, err := os.Lstat(filepath.Join(v.Dir, n))
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		v.Files = append(v.Files, BackupFile{Name: n, Size: fi.Size(), Modified: fi.ModTime()})
	}
	slices.SortFunc(v.Files, func(x, y BackupFile) int {
		if c := y.Modified.Compare(x.Modified); c != 0 {
			return c
		}
		return strings.Compare(y.Name, x.Name)
	})
	if len(v.Files) > 20 {
		v.Files = v.Files[:20]
	}
	respondJSON(w, http.StatusOK, v)
}

func (a *OpsAPI) backupStart(w http.ResponseWriter, r *http.Request) {
	id, err := a.o.Tasks.StartWith(TaskOpts{Kind: "backup"}, func(ctx context.Context, h TaskHandle) (string, error) {
		env := map[string]string{}
		if a.o.DotEnv != nil {
			e, err := a.o.DotEnv()
			if err != nil {
				return "", a.redactErr(err)
			}
			if e != nil {
				env = e
			}
		}
		res, err := backup.Create(ctx, backup.Options{DataDir: a.o.DataDir, DotEnv: env,
			Environ: os.Environ(), Version: a.o.Version, Now: time.Now})
		if err != nil {
			return "", a.redactErr(err)
		}
		replaced := make([]string, 0, len(res.Replaced))
		for _, r := range res.Replaced {
			replaced = append(replaced, r.KeyPath)
		}
		h.Backup(BackupReport{
			Size: res.Size, Sessions: res.Stats.Sessions, Messages: res.Stats.Messages, CronJobs: res.Stats.CronJobs,
			Replaced: replaced, Warnings: nonNil(res.Warnings), Skipped: nonNil(res.Skipped),
		})
		return "Saved " + filepath.Base(res.Path) + " (" + strconv.FormatInt(res.Size, 10) + " bytes).", nil
	})
	a.started(w, id, err)
}

// redactErr returns err with the secrets masked in its text. A nil Redact returns err.
func (a *OpsAPI) redactErr(err error) error {
	if a.o.Redact == nil {
		return err
	}
	return errors.New(redactText(a.o.Redact, err.Error()))
}

// started answers a task start. A busy task gives 409, any other error gives the masked 500, and
// no error gives 202 with the task id.
func (a *OpsAPI) started(w http.ResponseWriter, id string, err error) {
	if err != nil {
		fail(w, a.o.Log, a.o.Redact, err)
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]string{"task_id": id})
}

func (a *OpsAPI) download(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if name == "" || filepath.Base(name) != name || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".tar.gz") {
		writeErr(w, http.StatusNotFound, "No such backup.")
		return
	}
	path := filepath.Join(a.backupDir(), name)
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		writeErr(w, http.StatusNotFound, "No such backup.")
		return
	}
	f, err := os.Open(path)
	if err != nil {
		writeErr(w, http.StatusNotFound, "No such backup.")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

func (a *OpsAPI) updateInfo(w http.ResponseWriter, r *http.Request) {
	if a.o.UpdateCheck == nil {
		writeErr(w, http.StatusBadGateway, "The update check is not available.")
		return
	}
	info, err := a.checkUpdate(r.Context(), false)
	if err != nil {
		writeErr(w, http.StatusBadGateway, maskErr(a.o.Redact, err))
		return
	}
	respondJSON(w, http.StatusOK, info)
}

func (a *OpsAPI) updateStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if !decodeBody(w, r, 1024, &body, decodeOptions{BadText: "Confirm the update."}) {
		return
	}
	if !body.Confirm {
		writeErr(w, http.StatusBadRequest, "Confirm the update.")
		return
	}
	if a.o.UpdateCheck == nil || a.o.UpdateRun == nil {
		writeErr(w, http.StatusBadGateway, "The update is not available.")
		return
	}
	info, err := a.checkUpdate(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, maskErr(a.o.Redact, err))
		return
	}
	if !info.Writable {
		writeErr(w, http.StatusForbidden, "The binary at "+info.Path+
			" is not writable by this user. Run `tether update` as a user who can write it.")
		return
	}
	id, err := a.o.Tasks.StartWith(TaskOpts{Kind: "update"}, func(ctx context.Context, h TaskHandle) (string, error) {
		if err := a.o.UpdateRun(ctx); err != nil {
			return "", a.redactErr(err)
		}
		return "Update installed. The gateway restarts.", nil
	})
	a.started(w, id, err)
}
