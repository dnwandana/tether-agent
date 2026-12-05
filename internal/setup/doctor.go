// Package setup holds the doctor checks, the interactive setup wizard, and the systemd
// unit writer.
package setup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dnwandana/tether-agent/internal/acp"
	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/browser"
	"github.com/dnwandana/tether-agent/internal/checkpoint"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/dashboard"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/hostos"
	"github.com/dnwandana/tether-agent/internal/mcp"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/tools"
	"github.com/dnwandana/tether-agent/internal/update"
	"gopkg.in/yaml.v3"
)

// The values of Check.Status.
const (
	StatusOK   = "ok"
	StatusWarn = "warn"
	StatusFail = "fail"
)

// checkTimeout limits each check that waits for the network or for a process. It is the
// fallback of doctor.check_timeout_s. The setup wizard always uses it.
const checkTimeout = 10 * time.Second

// acpCheckTimeout limits the check of one coding agent. A start of claude, or a first npx
// download, takes longer than checkTimeout. It is the fallback of doctor.acp_check_timeout_s.
const acpCheckTimeout = 30 * time.Second

// minFreeBytes is the free disk space below which the disk check is a warning. It is the
// fallback of doctor.min_free_bytes.
const minFreeBytes = 1 << 30

// pendingRecheck is the wait before the second reading of the pending updates. A message
// can arrive during the check, so one reading over 0 is normal.
const pendingRecheck = 5 * time.Second

// aliveWindow is the age under which a gateway heartbeat shows a running gateway.
const aliveWindow = 2 * time.Minute

// secondsOr returns n seconds as a duration, or def when n is 0 or less.
func secondsOr(n int, def time.Duration) time.Duration {
	if n <= 0 {
		return def
	}
	return time.Duration(n) * time.Second
}

// Check is the result of one doctor check. Next is the action that fixes a warning or a
// failure.
type Check = gateway.DoctorCheck

// Doctor checks the install: the config, .env, the providers, Telegram, state.db, the host
// programs, the pending Telegram updates, the systemd unit, the user of the gateway, the MCP servers, the disk, the data folder
// mode, the blocked memory entries, the file checkpoints, and the newest release. It needs no user input, and it does
// not take the gateway lock, so it can run next to a running gateway.
type Doctor struct {
	DataDir    string
	ConfigPath string
	// HC is the client of the provider calls and the Bot API calls. Nil uses a new client.
	HC *http.Client
	// LookPath finds a host program. Nil uses exec.LookPath.
	LookPath func(string) (string, error)
	// TelegramBase replaces the Bot API root. Empty uses the real Bot API.
	TelegramBase string
	// Getenv reads the environment for the Chrome detection. Nil uses os.Getenv.
	Getenv func(string) string
	// Version is the version of this binary (main.version). It feeds the release check.
	Version string
	// ReleaseAPI replaces the GitHub API base of the release check. Empty uses the real API.
	ReleaseAPI string
	// UnitPaths are the unit files that the unit check reads. Nil uses the user unit path, then
	// the system unit path.
	UnitPaths []string
	// InProcess is true for the doctor of the dashboard in the gateway process. With Cfg set,
	// Run uses Cfg and does not load config.yaml, and it never changes the bound secret names.
	InProcess bool
	// Cfg is the running config of the gateway. Only InProcess uses it.
	Cfg *config.Config

	// limitMu guards running, lastStart, last, and lastAt, for RunLimited.
	limitMu   sync.Mutex
	running   bool
	lastStart time.Time
	last      []Check
	lastAt    time.Time

	// freeBytes returns the free disk space of a folder. Tests replace it.
	freeBytes func(dir string) (uint64, error)
	// modesKept reports whether the file system of dir keeps Unix modes. Tests replace it.
	// Nil uses probeModes.
	modesKept func(dir string) bool
	// probeACP starts one coding agent. Tests replace it. Nil uses acp.Probe.
	probeACP func(ctx context.Context, agentID string, a config.ACPAgent, dotenv map[string]string) (acp.ProbeResult, error)
	// sleep waits between the two readings of the pending updates. Tests replace it. Nil
	// waits with a timer.
	sleep func(ctx context.Context, d time.Duration) error
}

// Run runs every check in a fixed order, so the output is stable. A check that depends on
// the config is left out when the config does not load.
func (d *Doctor) Run(ctx context.Context) []Check {
	var out []Check
	dotenv, envCheck := d.checkDotEnv()
	var cfg *config.Config
	var cfgCheck Check
	if d.InProcess && d.Cfg != nil {
		cfg = d.Cfg
		cfgCheck = Check{Name: "config", Status: StatusOK, Detail: "uses the running config of the gateway; a change to " +
			d.configPath() + " applies after a restart"}
	} else {
		cfg, cfgCheck = d.checkConfig(dotenv, envCheck)
	}
	out = append(out, cfgCheck)
	// The CLI doctor does not call app.New, so it sets the bound names itself. The redactor
	// at the end then treats a bound name as a secret name. The gateway already set the names
	// at its start, so the in-process doctor must not change them.
	if cfg != nil && !d.InProcess {
		security.SetBoundSecretNames(slices.Sorted(maps.Keys(cfg.ExecSecrets)))
	}
	if raw, err := os.ReadFile(d.configPath()); err == nil {
		out = append(out, flatRateChecks(raw)...)
	}
	out = append(out, envCheck)
	// Open state.db once for the dashboard row and the state.db checks. A missing file
	// gives a nil handle and no error.
	var sdb *db.DB
	var openErr error
	if path := filepath.Join(d.DataDir, "state.db"); fileExists(path) {
		sdb, openErr = db.Open(path)
		if openErr != nil {
			sdb = nil
		} else {
			defer sdb.Close()
		}
	}
	if cfg != nil {
		out = append(out, d.checkProviders(ctx, cfg)...)
		tg := d.checkTelegram(ctx, cfg)
		out = append(out, tg)
		// The pending updates need a bot token that works.
		if cfg.Telegram.Enabled && tg.Status != StatusFail {
			out = append(out, d.checkPendingUpdates(ctx, cfg, sdb, time.Now()))
		}
		// A database that does not open counts as no signed-in device (nil sdb).
		out = append(out, d.checkDashboard(ctx, cfg, sdb, time.Now()))
	}
	out = append(out, d.checkStateDB(ctx, sdb, openErr)...)
	out = append(out, d.checkSnapshots(ctx, sdb, time.Now()))
	out = append(out, d.checkCron(ctx, sdb)...)
	if c, ok := d.checkUncleanStop(ctx, sdb, time.Now()); ok {
		out = append(out, c)
	}
	if cfg != nil {
		out = append(out, d.checkSecrets(ctx, cfg, dotenv)...)
	}
	hostCfg := cfg
	if hostCfg == nil {
		def := config.Default()
		hostCfg = &def
	}
	out = append(out, d.checkDataDir(), d.checkMemory(hostCfg.Memory.EntryMaxChars), d.checkCheckpoints(ctx, hostCfg))
	out = append(out, d.HostChecks(hostCfg)...)
	if c, ok := d.checkUnit(hostCfg.Agent.RestartDrainTimeoutS); ok {
		out = append(out, c)
	}
	out = append(out, d.checkRoot()...)
	if cfg != nil {
		out = append(out, d.checkMCP(ctx, cfg, dotenv)...)
	}
	if cfg != nil && cfg.ACP.Enabled {
		out = append(out, d.checkACP(ctx, cfg, dotenv)...)
	}
	out = append(out, d.checkDisk(uint64(max(hostCfg.Doctor.MinFreeBytes, 0))))
	// The release check needs no config, so it also runs when the config does not load.
	out = append(out, d.checkRelease(ctx, secondsOr(hostCfg.Doctor.CheckTimeoutS, checkTimeout)))

	red := app.NewNamedRedactor(dotenv)
	for i := range out {
		out[i].Detail = red.Redact(out[i].Detail)
		out[i].Next = red.Redact(out[i].Next)
	}
	return out
}

// ErrDoctorTooSoon is the error of RunLimited when the last run started less than one minute
// earlier, or when a run is in progress.
//
//lint:ignore ST1005 the text is a full sentence for the owner
var ErrDoctorTooSoon = errors.New("doctor: it ran less than a minute ago. Wait, then run it again.")

// RunLimited runs Run at most once a minute. A call that is too soon runs nothing. It
// returns a copy of the last result, its time, and ErrDoctorTooSoon.
func (d *Doctor) RunLimited(ctx context.Context, now time.Time) ([]Check, time.Time, error) {
	d.limitMu.Lock()
	if d.running || (!d.lastStart.IsZero() && now.Sub(d.lastStart) < time.Minute) {
		last, at := slices.Clone(d.last), d.lastAt
		d.limitMu.Unlock()
		return last, at, ErrDoctorTooSoon
	}
	d.running, d.lastStart = true, now
	d.limitMu.Unlock()

	checks := d.Run(ctx)

	d.limitMu.Lock()
	d.last, d.lastAt, d.running = checks, now, false
	out := slices.Clone(checks)
	d.limitMu.Unlock()
	return out, now, nil
}

// HasFail reports whether any check failed.
func HasFail(checks []Check) bool {
	return slices.ContainsFunc(checks, func(c Check) bool { return c.Status == StatusFail })
}

// Format returns one line per check: the symbol, the name, the detail, and "→ <next>"
// when the check has a next action.
func Format(checks []Check) string {
	var b strings.Builder
	for _, c := range checks {
		sym := "✓"
		switch c.Status {
		case StatusWarn:
			sym = "⚠"
		case StatusFail:
			sym = "✗"
		}
		fmt.Fprintf(&b, "%s %s: %s", sym, c.Name, c.Detail)
		if c.Next != "" {
			fmt.Fprintf(&b, " → %s", c.Next)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (d *Doctor) configPath() string {
	if d.ConfigPath != "" {
		return d.ConfigPath
	}
	return filepath.Join(d.DataDir, "config.yaml")
}

func (d *Doctor) hc() *http.Client {
	if d.HC != nil {
		return d.HC
	}
	return &http.Client{}
}

func (d *Doctor) lookPath(name string) (string, error) {
	if d.LookPath != nil {
		return d.LookPath(name)
	}
	return exec.LookPath(name)
}

func (d *Doctor) getenv(name string) string {
	if d.Getenv != nil {
		return d.Getenv(name)
	}
	return os.Getenv(name)
}

// checkDotEnv loads .env. A missing file is valid. A file that other users can read fails.
func (d *Doctor) checkDotEnv() (map[string]string, Check) {
	path := filepath.Join(d.DataDir, ".env")
	c := Check{Name: ".env", Status: StatusOK}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		c.Detail = "no .env file; the config has no secrets from .env"
		return map[string]string{}, c
	case err != nil:
		c.Status, c.Detail, c.Next = StatusFail, err.Error(), "make "+path+" readable by your user"
		return map[string]string{}, c
	case info.Mode().Perm()&0o077 != 0:
		c.Status = StatusFail
		c.Detail = fmt.Sprintf("mode %04o lets other users read the secrets", info.Mode().Perm())
		c.Next = "chmod 600 " + path
		return map[string]string{}, c
	}
	dotenv, err := security.LoadDotEnv(path)
	if err != nil {
		c.Status, c.Detail, c.Next = StatusFail, err.Error(), "correct the line in "+path
		return map[string]string{}, c
	}
	c.Detail = fmt.Sprintf("mode %04o, %d values", info.Mode().Perm(), len(dotenv))
	return dotenv, c
}

// checkConfig loads the config with the .env values. It returns nil when the config does
// not load.
func (d *Doctor) checkConfig(dotenv map[string]string, envCheck Check) (*config.Config, Check) {
	path := d.configPath()
	c := Check{Name: "config", Status: StatusOK}
	cfg, err := config.Load(path, security.EnvLookup(dotenv))
	if err != nil {
		// The check name is config, so the line drops the config: prefix of the error.
		c.Status, c.Detail = StatusFail, strings.TrimPrefix(err.Error(), "config: ")
		switch {
		case envCheck.Status == StatusFail:
			c.Next = "correct .env first (see the .env check), then run tether doctor again"
		case strings.Contains(err.Error(), "providers.primary is missing"):
			c.Next = "run tether setup"
		default:
			c.Next = "correct " + path + " or .env, then run tether doctor again"
		}
		return nil, c
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		c.Detail = path + " does not exist; the defaults apply"
	} else {
		c.Detail = "loaded " + path
	}
	if err := security.CheckHumanOnly(cfg.Approvals.HumanOnly); err != nil {
		c.Status, c.Detail = StatusFail, err.Error()
		c.Next = "correct approvals.human_only in " + path + ", then run tether doctor again"
	}
	return cfg, c
}

// flatRateChecks returns one warning for each providers.<name> entry that has the removed key
// flat_rate. The config struct has no field for the key, so the check reads the raw YAML.
func flatRateChecks(raw []byte) []Check {
	var doc struct {
		Providers map[string]map[string]any `yaml:"providers"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	var out []Check
	for _, name := range slices.Sorted(maps.Keys(doc.Providers)) {
		if _, ok := doc.Providers[name]["flat_rate"]; !ok {
			continue
		}
		out = append(out, Check{
			Name:   "config",
			Status: StatusWarn,
			Detail: "providers." + name + ".flat_rate is removed. The usage report counts every provider in dollars. Delete the key from config.yaml.",
			Next:   "delete the flat_rate line under providers." + name + " in config.yaml",
		})
	}
	return out
}

// providerOrder returns the provider names: primary, then the fallback list in order, and
// then the other entries in name order.
func providerOrder(cfg *config.Config) []string {
	var names []string
	seen := map[string]bool{}
	add := func(name string) {
		if _, ok := cfg.Providers[name]; ok && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	add("primary")
	for _, name := range cfg.FallbackList() {
		add(name)
	}
	rest := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		rest = append(rest, name)
	}
	slices.Sort(rest)
	for _, name := range rest {
		add(name)
	}
	return names
}

// checkProviders sends a 1-token test call to each provider. An unusable entry fails with
// its load message and gets no test call. The other entries still get their checks.
func (d *Doctor) checkProviders(ctx context.Context, cfg *config.Config) []Check {
	var out []Check
	for _, name := range providerOrder(cfg) {
		pc := cfg.Providers[name]
		c := Check{Name: "provider " + name, Status: StatusOK}
		if pc.Preset != "" {
			c.Name += " (" + pc.Preset + ")"
		}
		if pc.Unusable != "" {
			c.Status, c.Detail = StatusFail, pc.Unusable
			c.Next = fmt.Sprintf("set the API key and the model of providers.%s, or remove the entry from config.yaml", name)
			out = append(out, c)
			continue
		}
		model, ms, err := TestProvider(ctx, name, pc, d.hc(), secondsOr(cfg.Doctor.CheckTimeoutS, checkTimeout), cfg.Provider.AnthropicMaxTokens)
		if err != nil {
			c.Status = StatusFail
			c.Detail = fmt.Sprintf("the test call to provider %s failed: %v", name, err)
			c.Next = fmt.Sprintf("check providers.%s.base_url, api_key, and model in config.yaml", name)
		} else {
			c.Detail = fmt.Sprintf("model %s answered in %d ms", model, ms)
		}
		out = append(out, c)
	}
	return out
}

// TestProvider sends a 1-token test call to the provider entry. It returns the model name
// and the time of the call in milliseconds. The timeout limits the call. A timeout of 0 or
// less gives checkTimeout. The anthropicMaxTokens value goes to provider.NewWith.
func TestProvider(ctx context.Context, name string, pc config.Provider, hc *http.Client, timeout time.Duration, anthropicMaxTokens int) (model string, ms int64, err error) {
	p, err := provider.NewWith(name, pc, hc, anthropicMaxTokens)
	if err != nil {
		return "", 0, err
	}
	if timeout <= 0 {
		timeout = checkTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	ch, err := p.Stream(ctx, provider.Request{
		Messages:  []provider.Message{{Role: provider.RoleUser, Content: "Reply with OK."}},
		MaxTokens: 1,
	})
	if err != nil {
		return "", 0, err
	}
	if _, err := provider.Collect(ch, nil); err != nil {
		return "", 0, err
	}
	return p.Model(), time.Since(start).Milliseconds(), nil
}

// checkTelegram calls getMe when Telegram is on.
func (d *Doctor) checkTelegram(ctx context.Context, cfg *config.Config) Check {
	c := Check{Name: "telegram", Status: StatusOK}
	tg := cfg.Telegram
	if !tg.Enabled {
		c.Detail = "disabled (telegram.enabled is false)"
		return c
	}
	if strings.TrimSpace(tg.BotToken) == "" {
		c.Status, c.Detail = StatusFail, "telegram.enabled is true, but no bot token is set"
		c.Next = "set TELEGRAM_BOT_TOKEN in .env, or run tether setup"
		return c
	}
	ctx, cancel := context.WithTimeout(ctx, secondsOr(cfg.Doctor.CheckTimeoutS, checkTimeout))
	defer cancel()
	cl := &telegram.Client{Token: tg.BotToken, BaseURL: d.TelegramBase, HC: d.hc()}
	me, err := cl.GetMe(ctx)
	if err != nil {
		c.Status, c.Detail = StatusFail, "getMe failed: "+err.Error()
		c.Next = "check the bot token with @BotFather, then set TELEGRAM_BOT_TOKEN in .env"
		return c
	}
	if needsAllGroupMessages(tg) && !me.CanReadAllGroupMessages {
		c.Status = StatusWarn
		c.Detail = "getMe works for @" + me.Username + ", but privacy mode is on. In a group, the bot gets only commands and mentions, but the config needs every group message."
		c.Next = "turn off privacy mode with /setprivacy in @BotFather, then remove the bot from each group and add it again"
		return c
	}
	c.Detail = "getMe works for @" + me.Username
	return c
}

// checkPendingUpdates reads pending_update_count. One reading over 0 is normal, because a
// message can arrive during the check. It warns when a second reading, 5 s later, is also over
// 0 and a gateway heartbeat is under 2 minutes old.
func (d *Doctor) checkPendingUpdates(ctx context.Context, cfg *config.Config, sdb *db.DB, now time.Time) Check {
	c := Check{Name: "telegram updates", Status: StatusOK}
	cl := &telegram.Client{Token: cfg.Telegram.BotToken, BaseURL: d.TelegramBase, HC: d.hc()}
	read := func() (int, error) {
		rctx, cancel := context.WithTimeout(ctx, secondsOr(cfg.Doctor.CheckTimeoutS, checkTimeout))
		defer cancel()
		w, err := cl.GetWebhookInfo(rctx)
		return w.PendingUpdateCount, err
	}
	fail := func(err error) Check {
		c.Status, c.Detail = StatusWarn, "getWebhookInfo failed: "+err.Error()
		c.Next = "check the network and the bot token, then run tether doctor again"
		return c
	}
	first, err := read()
	if err != nil {
		return fail(err)
	}
	c.Detail = "pending_update_count " + strconv.Itoa(first)
	if first == 0 {
		return c
	}
	at, ok := gatewayAliveAt(ctx, sdb)
	if !ok || now.Sub(at) >= aliveWindow {
		c.Detail += "; no gateway runs, so the updates wait for its start"
		return c
	}
	if d.wait(ctx, pendingRecheck) != nil {
		return c
	}
	second, err := read()
	if err != nil {
		return fail(err)
	}
	c.Detail = "pending_update_count " + strconv.Itoa(second)
	if second == 0 {
		return c
	}
	c.Status = StatusWarn
	c.Detail += " in two readings 5 s apart, and the gateway runs"
	c.Next = `check the gateway log for "update ids restarted" and "getUpdates failed", then restart the gateway`
	return c
}

// gatewayAliveAt returns the last heartbeat of a gateway in sdb.
func gatewayAliveAt(ctx context.Context, sdb *db.DB) (time.Time, bool) {
	if sdb == nil {
		return time.Time{}, false
	}
	return (&app.App{DB: sdb}).AliveAt(ctx)
}

// wait waits for w, or until ctx ends.
func (d *Doctor) wait(ctx context.Context, w time.Duration) error {
	if d.sleep != nil {
		return d.sleep(ctx, w)
	}
	t := time.NewTimer(w)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// needsAllGroupMessages reports whether the config needs the plain group messages that
// BotFather privacy mode blocks. A text that matches a mention pattern is plain text, not a
// mention, so privacy mode also blocks it.
func needsAllGroupMessages(tg config.TelegramConfig) bool {
	return !tg.RequireMention || len(tg.FreeResponseChats) > 0 ||
		tg.ObserveUnmentionedGroupMessages || len(tg.MentionPatterns) > 0
}

// checkDashboard reports the dashboard listener: the config, the certificate, and the count
// of devices that are signed in. It never shows a session value or a code. A nil sdb counts 0 devices.
func (d *Doctor) checkDashboard(ctx context.Context, cfg *config.Config, sdb *db.DB, now time.Time) Check {
	c := Check{Name: "dashboard", Status: StatusOK}
	dc := cfg.Dashboard
	if !dc.Enabled {
		c.Detail = "off"
		return c
	}
	if err := dc.Check(); err != nil {
		c.Status, c.Detail = StatusFail, err.Error()
		c.Next = "Fix dashboard.* in config.yaml, then restart the gateway."
		return c
	}
	devices := 0
	if sdb != nil {
		if list, err := dashboard.NewStore(sdb).List(ctx, now); err == nil {
			devices = len(list)
		}
	}
	signed := fmt.Sprintf("%d devices signed in", devices)
	if dc.TLS() {
		cr, err := dashboard.NewCertReloader(dc.TLSCert, dc.TLSKey)
		if err != nil {
			c.Status, c.Detail = StatusFail, err.Error()
			c.Next = "Check dashboard.tls_cert and dashboard.tls_key."
			return c
		}
		na := cr.NotAfter()
		c.Detail = fmt.Sprintf("https on %s, %s", dc.Listen, signed)
		if na.Sub(now) < 14*24*time.Hour {
			c.Status = StatusWarn
			c.Detail = fmt.Sprintf("https on %s, certificate expires %s, %s", dc.Listen, na.Local().Format("2006-01-02"), signed)
			c.Next = "Renew the certificate, for example with tailscale cert."
		}
		return c
	}
	c.Detail = fmt.Sprintf("http on %s, %s", dc.Listen, signed)
	if dc.PublicURL == "" && !listenIsLoopback(dc.Listen) {
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("plain HTTP on %s, %s", dc.Listen, signed)
		c.Next = "Voice notes, Copy, and notifications need HTTPS: set dashboard.tls_cert and dashboard.tls_key."
	}
	return c
}

// listenIsLoopback reports whether the host of a listen address is localhost or a loopback IP.
func listenIsLoopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// fileExists reports whether the path exists. A stat error other than not-exist counts as
// exists, so db.Open reports the real cause.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// checkStateDB reports the state.db that Run opened. The open also applies the missing
// migrations. A nil sdb with a nil openErr means the file does not exist, which is valid:
// the first run makes it. When a stored model answer exists, it also gives the
// "last answer" check.
func (d *Doctor) checkStateDB(ctx context.Context, sdb *db.DB, openErr error) []Check {
	c := Check{Name: "state.db", Status: StatusOK}
	path := filepath.Join(d.DataDir, "state.db")
	if sdb == nil && openErr == nil {
		c.Detail = "does not exist yet; the first chat or gateway run makes it"
		return []Check{c}
	}
	if openErr != nil {
		c.Status, c.Detail = StatusFail, openErr.Error()
		c.Next = "stop the gateway, keep a copy of " + path + ", and run tether doctor again"
		return []Check{c}
	}
	var version int
	if err := sdb.QueryRowContext(ctx, "SELECT coalesce(max(version), 0) FROM schema_version").Scan(&version); err != nil {
		c.Status, c.Detail = StatusFail, "cannot read schema_version: "+err.Error()
		c.Next = "keep a copy of " + path + " and report the problem"
		return []Check{c}
	}
	c.Detail = fmt.Sprintf("opens; the migrations are current (schema version %d)", version)
	out := []Check{c}
	// A failed read does not fail doctor. The check is only information.
	if l, ok, err := obs.ReadLastAnswer(ctx, sdb); err == nil && ok {
		out = append(out, lastAnswerCheck(l, time.Since(l.At)))
	}
	g := &security.Gate{DB: sdb}
	rows, listErr := g.ListAlways(ctx)
	if off, cause := g.GrantsOff(); off {
		out = append(out, Check{Name: "approvals", Status: StatusWarn,
			Detail: "Saved answers are off, because the answer store is damaged: " + cause + ".",
			Next:   "repair the approval_grants table in state.db, then restart the gateway"})
	} else if listErr == nil {
		out = append(out, Check{Name: "approvals", Status: StatusOK,
			Detail: fmt.Sprintf("%d Always answers (send /approvals to see them)", len(rows))})
	}
	if n, err := g.RemovedAlwaysCount(ctx); err == nil && n > 0 {
		detail := fmt.Sprintf("%d old Always answers were removed by the update. The gate asks again once for each command.", n)
		if n == 1 {
			detail = "1 old Always answer was removed by the update. The gate asks again once for each command."
		}
		out = append(out, Check{Name: "approvals notice", Status: StatusWarn, Detail: detail})
	}
	return out
}

// cronErrorMax is the length in characters of the error text in a cron warning.
const cronErrorMax = 80

// cronErrorText returns the last error of a job as one line cut at cronErrorMax characters.
// An empty last_error uses last_output, which holds the pause text of the scheduler.
func cronErrorText(lastError, lastOutput string) string {
	text := lastError
	if strings.TrimSpace(text) == "" {
		text = lastOutput
	}
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > cronErrorMax {
		text = string(r[:cronErrorMax]) + "…"
	}
	return text
}

// snapshotMaxAge is the age of the newest state.db copy after which doctor warns, when a
// gateway ran in the data folder.
const snapshotMaxAge = 14 * 24 * time.Hour

// snapshotNext is the next action of a snapshots warning.
const snapshotNext = `look for "snapshot" in the gateway log, and check the free disk space`

// uncleanShowFor is the time for which doctor shows an unclean stop.
const uncleanShowFor = 7 * 24 * time.Hour

// checkUncleanStop reports the last unclean stop of the gateway while it is less than
// uncleanShowFor old. ok is false when there is nothing to show. sdb can be nil.
func (d *Doctor) checkUncleanStop(ctx context.Context, sdb *db.DB, now time.Time) (c Check, ok bool) {
	if sdb == nil {
		return Check{}, false
	}
	v, found, err := sdb.KVGet(ctx, app.UncleanAtKey)
	if err != nil || !found {
		return Check{}, false
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return Check{}, false
	}
	at := time.UnixMilli(ms)
	if now.Sub(at) >= uncleanShowFor {
		return Check{}, false
	}
	return Check{Name: "last stop", Status: StatusWarn,
		Detail: "the last run did not stop cleanly (" + at.Local().Format("2006-01-02 15:04") + ")",
		Next:   "read the gateway log before that time, for example with journalctl --user -u tether"}, true
}

// checkSnapshots reports the state.db copies in <data>/snapshots: the count, the age of the
// newest copy, and the total size. It reads only the files that end in .db. It warns when
// the newest copy is more than snapshotMaxAge old, or no copy exists, and sdb has a gateway
// heartbeat. sdb can be nil.
func (d *Doctor) checkSnapshots(ctx context.Context, sdb *db.DB, now time.Time) Check {
	dir := db.SnapshotsDir(d.DataDir)
	files, err := db.ListSnapshots(dir)
	if err != nil {
		return Check{Name: "snapshots", Status: StatusWarn,
			Detail: "cannot read " + dir + ": " + err.Error(), Next: "check the mode of " + dir}
	}
	beat := false
	if sdb != nil {
		if _, ok, err := sdb.KVGet(ctx, "gateway.alive_at"); err == nil && ok {
			beat = true
		}
	}
	if len(files) == 0 {
		if beat {
			return Check{Name: "snapshots", Status: StatusWarn, Detail: "no copy of state.db exists", Next: snapshotNext}
		}
		return Check{Name: "snapshots", Status: StatusOK,
			Detail: "no copies yet; the gateway copies state.db each week and before each migration"}
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	noun := "copies"
	if len(files) == 1 {
		noun = "copy"
	}
	c := Check{Name: "snapshots", Status: StatusOK,
		Detail: fmt.Sprintf("%d %s in %s, the newest %s, %.1f MB in total",
			len(files), noun, dir, obs.Ago(now.Sub(files[0].ModTime)), float64(total)/(1<<20))}
	if beat && now.Sub(files[0].ModTime) > snapshotMaxAge {
		c.Status = StatusWarn
		c.Next = snapshotNext
	}
	return c
}

// checkCron reports the cron jobs that need the owner: each job with a pause_reason, and
// each enabled job with a fail streak. A job that the owner paused gets no line. With no such
// job, it gives one ok line with the count of the jobs. A nil sdb gives no line.
func (d *Doctor) checkCron(ctx context.Context, sdb *db.DB) []Check {
	if sdb == nil {
		return nil
	}
	type job struct {
		id, name, pause, lastErr, lastOut string
		enabled, streak                   int
	}
	var jobs []job
	rows, err := sdb.QueryContext(ctx, `SELECT id, name, enabled, fail_streak, pause_reason, last_error, last_output
		FROM cron_jobs ORDER BY CASE WHEN name = '' THEN id ELSE name END, id`)
	if err != nil {
		return []Check{{Name: "cron", Status: StatusWarn, Detail: "cannot read the cron jobs: " + err.Error()}}
	}
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.name, &j.enabled, &j.streak, &j.pause, &j.lastErr, &j.lastOut); err != nil {
			rows.Close()
			return []Check{{Name: "cron", Status: StatusWarn, Detail: "cannot read the cron jobs: " + err.Error()}}
		}
		jobs = append(jobs, j)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return []Check{{Name: "cron", Status: StatusWarn, Detail: "cannot read the cron jobs: " + err.Error()}}
	}
	var out []Check
	for _, j := range jobs {
		label := j.name
		if label == "" {
			label = j.id
		}
		text := cronErrorText(j.lastErr, j.lastOut)
		c := Check{Name: "cron " + label, Status: StatusWarn}
		switch {
		case j.pause == "failures":
			c.Detail = fmt.Sprintf("paused after %d failed runs in a row: %s", j.streak, text)
			c.Next = "fix the cause, then resume the job with /jobs"
		case j.pause == "schedule":
			c.Detail = "paused, because its stored schedule is not valid: " + text
			c.Next = "change the schedule of the job with /jobs"
		case j.pause != "":
			c.Detail = "paused (" + j.pause + "): " + text
			c.Next = "see the job with /jobs"
		case j.enabled == 1 && j.streak > 0:
			c.Detail = fmt.Sprintf("the last %d runs failed: %s", j.streak, text)
			if j.streak == 1 {
				c.Detail = "the last run failed: " + text
			}
			c.Next = "see the runs of the job with /jobs"
		default:
			continue
		}
		out = append(out, c)
	}
	if len(out) > 0 {
		return out
	}
	detail := fmt.Sprintf("%d jobs; none is paused or failing", len(jobs))
	switch len(jobs) {
	case 0:
		detail = "no cron jobs"
	case 1:
		detail = "1 job; it is not paused or failing"
	}
	return []Check{{Name: "cron", Status: StatusOK, Detail: detail}}
}

// checkSecrets reports the exec_secrets names that have no value in .env or that have an
// auth-failure mark. It also warns when outbound.guard is on and no owner chat exists. The
// process environment does not count as a value, because a bound value comes from .env only.
func (d *Doctor) checkSecrets(ctx context.Context, cfg *config.Config, dotenv map[string]string) []Check {
	var out []Check
	names := slices.Sorted(maps.Keys(cfg.ExecSecrets))
	var sdb *db.DB
	if _, err := os.Stat(filepath.Join(d.DataDir, "state.db")); err == nil && (len(names) > 0 || cfg.Outbound.Guard) {
		if o, err := db.Open(filepath.Join(d.DataDir, "state.db")); err == nil {
			sdb = o
			defer sdb.Close()
		}
	}
	if len(names) > 0 {
		var lines []Check
		for _, n := range names {
			if dotenv[n] == "" {
				lines = append(lines, Check{Name: "exec_secrets " + n, Status: StatusWarn,
					Detail: n + " is bound but has no value in .env",
					Next:   "send /secrets set " + n + " in a private chat with the bot, or add the value to .env"})
				continue
			}
			if sdb == nil {
				continue
			}
			v, ok, err := sdb.KVGet(ctx, "secret_check:"+n)
			if err != nil || !ok {
				continue
			}
			ms, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				continue
			}
			lines = append(lines, Check{Name: "exec_secrets " + n, Status: StatusWarn,
				Detail: n + " is marked for a check: a command got an auth failure at " +
					time.UnixMilli(ms).Local().Format("2006-01-02 15:04"),
				Next: "save a new value with /secrets set " + n})
		}
		if len(lines) == 0 {
			detail := fmt.Sprintf("%d bound secrets; each has a value in .env", len(names))
			if len(names) == 1 {
				detail = "1 bound secret; it has a value in .env"
			}
			out = append(out, Check{Name: "exec_secrets", Status: StatusOK, Detail: detail})
		}
		out = append(out, lines...)
	}
	// Only a Telegram target or an MCP send can be held. With neither, the guard needs no owner chat.
	sendPath := cfg.Telegram.Enabled || len(cfg.MCP.Servers) > 0
	if cfg.Outbound.Guard && sendPath && !d.hasOwnerChat(ctx, cfg, sdb) {
		out = append(out, Check{Name: "outbound guard", Status: StatusWarn,
			Detail: "outbound.guard is on, but Tether Agent has no private chat with the owner. A held send then blocks.",
			Next:   "add your numeric Telegram user ID to telegram.allowed_users, or approve your pairing code with tether pairing approve telegram <code>"})
	}
	return out
}

// hasOwnerChat reports whether an owner chat exists. The rule is the rule of
// telegram.Channel.HomeOwnerChat. A home chat counts only when its id is a numeric
// allowed_users entry or an approved paired user, so the home chat adds no owner. "*" and
// allow_all_users do not count. sdb can be nil.
func (d *Doctor) hasOwnerChat(ctx context.Context, cfg *config.Config, sdb *db.DB) bool {
	for _, u := range cfg.Telegram.AllowedUsers {
		if id, err := strconv.ParseInt(strings.TrimSpace(u), 10, 64); err == nil && id > 0 {
			return true
		}
	}
	if sdb == nil {
		return false
	}
	rows, err := (&telegram.Pairing{DB: sdb}).List(ctx, "telegram")
	if err != nil {
		return false
	}
	for _, r := range rows {
		if id, err := strconv.ParseInt(r.UserID, 10, 64); err == nil && id > 0 && r.Status == telegram.PairApproved {
			return true
		}
	}
	return false
}

// lastAnswerCheck shows the provider and the model of the newest stored answer. An answer
// from an entry other than the first entry of the turn is a warning, because the first
// entry failed at that time. The first entry is the pinned entry, else primary.
func lastAnswerCheck(l obs.LastAnswer, age time.Duration) Check {
	c := Check{Name: "last answer", Status: StatusOK,
		Detail: l.Provider + " · " + l.Model + ", " + obs.Ago(age)}
	switch {
	case l.Provider != l.PinnedEntry():
		c.Status = StatusWarn
		c.Next = `the primary failed at that time; see "provider fallback" in the gateway log`
	case l.Pin != "":
		c.Detail += " (the session pins the entry " + l.PinnedEntry() + ")"
	}
	return c
}

// HostChecks checks the optional host programs: Chrome, python3, pdftotext, git, ffmpeg, and
// the programs of the TTS and STT commands. A missing program is a warning, and the detail
// names the feature that is lost.
func (d *Doctor) HostChecks(cfg *config.Config) []Check {
	var out []Check

	chrome := Check{Name: "chrome", Status: StatusOK}
	if p, err := browser.DetectChrome(cfg.Browser.ChromePath, d.lookPath, d.getenv, runtime.GOOS); err != nil {
		chrome.Status = StatusWarn
		chrome.Detail = "not found, so the browser_* tools fail"
		chrome.Next = hostos.Hint("chrome") + ", or set browser.chrome_path"
	} else {
		chrome.Detail = p
	}
	out = append(out, chrome)

	out = append(out,
		d.program("python3", "execute_code is off", hostos.Hint("python3")),
		d.program("pdftotext", "the agent cannot read the text of PDF files", hostos.Hint("pdftotext")),
		d.program("git", "skills install and update cannot fetch from a git URL", hostos.Hint("git")))

	ffmpeg := d.program("ffmpeg", "Telegram voice replies go as audio files, and whisper-cli cannot convert voice notes",
		hostos.Hint("ffmpeg"))
	if ffmpeg.Status != StatusOK && !voiceOn(cfg) {
		ffmpeg = Check{Name: "ffmpeg", Status: StatusOK, Detail: "not found; Telegram voice is off, so nothing needs it"}
	}
	out = append(out, ffmpeg)

	if prog := commandProgram(cfg.Media.TTS); prog != "" {
		out = append(out, d.program(prog, "text_to_speech fails", hostos.Hint(filepath.Base(prog))+", or change media.tts"))
	}
	if prog := commandProgram(cfg.Media.STT); prog != "" {
		out = append(out, d.program(prog, "transcribe_audio and the voice note transcripts fail",
			hostos.Hint(filepath.Base(prog))+", or change media.stt"))
	}
	return out
}

// program checks one host program. lost names the feature that a missing program stops.
func (d *Doctor) program(name, lost, install string) Check {
	p, err := d.lookPath(name)
	if err != nil || p == "" {
		return Check{Name: name, Status: StatusWarn, Detail: "not found, so " + lost, Next: install}
	}
	return Check{Name: name, Status: StatusOK, Detail: p}
}

// voiceOn reports whether Telegram can get or send voice notes: Telegram is on and a
// speech backend is set.
func voiceOn(cfg *config.Config) bool {
	return cfg.Telegram.Enabled && (cfg.Media.TTS.Backend != "" || cfg.Media.STT.Backend != "")
}

// commandProgram returns the program of a command template backend, or "" for another
// backend.
func commandProgram(b config.MediaBackend) string {
	if b.Backend != "command" {
		return ""
	}
	fields := strings.Fields(b.Command)
	if len(fields) == 0 {
		return ""
	}
	prog := fields[0]
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(prog, "~/") {
		prog = filepath.Join(home, prog[2:])
	}
	return prog
}

// checkMCP starts each enabled MCP server and lists its tools. The servers stop again
// before Run returns.
func (d *Doctor) checkMCP(ctx context.Context, cfg *config.Config, dotenv map[string]string) []Check {
	names := make([]string, 0, len(cfg.MCP.Servers))
	for name := range cfg.MCP.Servers {
		names = append(names, name)
	}
	slices.Sort(names)
	var (
		out    []Check
		closes sync.WaitGroup
	)
	for _, name := range names {
		s := cfg.MCP.Servers[name]
		c := Check{Name: "mcp " + name, Status: StatusOK}
		if !s.Enabled {
			c.Detail = "disabled, not checked"
			out = append(out, c)
			continue
		}
		next := fmt.Sprintf("check mcp.servers.%s in config.yaml, or set enabled: false", name)
		cctx, cancel := context.WithTimeout(ctx, secondsOr(cfg.Doctor.CheckTimeoutS, checkTimeout))
		cl, err := mcp.Dial(cctx, name, s, os.Environ(), dotenv)
		if err != nil {
			cancel()
			c.Status, c.Detail, c.Next = StatusFail, "cannot start: "+err.Error(), next
			out = append(out, c)
			continue
		}
		defs, err := cl.ListTools(cctx)
		cancel()
		// A stdio server can take a few seconds to stop, so the stops run together.
		closes.Add(1)
		go func() {
			defer closes.Done()
			_ = cl.Close()
		}()
		if err != nil {
			c.Status, c.Detail, c.Next = StatusFail, "starts, but cannot list its tools: "+err.Error(), next
		} else {
			c = mcpListCheck(c, name, s, defs)
		}
		out = append(out, c)
	}
	closes.Wait()
	return out
}

// mcpListCheck sets the detail of a server that lists its tools. It adds the count of tools
// that tools.include and tools.exclude hide, and a warning for each filter entry that is wrong.
func mcpListCheck(c Check, name string, s config.MCPServer, defs []mcp.ToolDef) Check {
	c.Detail = fmt.Sprintf("starts and lists %d tools", len(defs))
	if len(s.Tools.Include) == 0 && len(s.Tools.Exclude) == 0 {
		return c
	}
	_, hidden, warnings := mcp.CheckFilter(s, defs)
	c.Detail += fmt.Sprintf("; %d hidden by tools.include or tools.exclude", hidden)
	for _, w := range warnings {
		c.Detail += "; " + w
	}
	if len(warnings) > 0 {
		c.Status = StatusWarn
		c.Next = fmt.Sprintf("check mcp.servers.%s.tools in config.yaml", name)
	}
	return c
}

// checkACP probes each enabled coding agent and checks acp.workdir_allowlist. The
// adapters stop again before it returns.
func (d *Doctor) checkACP(ctx context.Context, cfg *config.Config, dotenv map[string]string) []Check {
	probe := d.probeACP
	if probe == nil {
		probe = acp.Probe
	}
	var out []Check
	ids := cfg.ACP.EnabledAgents()
	if len(ids) == 0 {
		out = append(out, Check{Name: "acp agents", Status: StatusWarn,
			Detail: "acp.enabled is true, but no agent is enabled",
			Next:   "add an agent to acp.agents, for example claude-code"})
	}
	for _, id := range ids {
		a := cfg.ACP.Agents[id]
		pctx, cancel := context.WithTimeout(ctx, secondsOr(cfg.Doctor.ACPCheckTimeoutS, acpCheckTimeout))
		r, err := probe(pctx, id, a, dotenv)
		cancel()
		out = append(out, acpAgentChecks(id, a, r, err)...)
	}

	allow := Check{Name: "acp allowlist", Status: StatusOK}
	if len(cfg.ACP.WorkdirAllowlist) == 0 {
		allow.Status = StatusWarn
		allow.Detail = "acp.workdir_allowlist is empty, so acp_delegate refuses each call"
		allow.Next = "add the folder of your projects to acp.workdir_allowlist"
	} else {
		allow.Detail = strings.Join(cfg.ACP.WorkdirAllowlist, ", ")
	}
	return append(out, allow)
}

// acpAgentChecks returns the checks of one coding agent from its probe result. The rows stop
// at the first failed step that blocks the next steps.
func acpAgentChecks(id string, a config.ACPAgent, r acp.ProbeResult, err error) []Check {
	prefix := "acp " + id + " "
	runByHand := "run the command of acp.agents." + id + " by hand to see its error"
	errText := func() string {
		if err == nil {
			return "unknown error"
		}
		return err.Error()
	}

	if r.Program == "" {
		return []Check{{Name: prefix + "command", Status: StatusFail,
			Detail: "cannot find the program: " + errText(), Next: acpInstallText(id)}}
	}
	out := []Check{{Name: prefix + "command", Status: StatusOK, Detail: r.Program}}

	if len(a.Command) > 0 && !strings.ContainsRune(a.Command[0], '/') && underHome(r.Program) {
		out = append(out, Check{Name: prefix + "path", Status: StatusWarn,
			Detail: r.Program + " comes from the PATH of your shell",
			Next:   "set an absolute command; the tether service does not have your shell PATH"})
	}

	if r.NodeVersion != "" {
		c := Check{Name: prefix + "node", Status: StatusOK, Detail: "node " + r.NodeVersion}
		if nodeMajor(r.NodeVersion) < 22 {
			c.Status = StatusFail
			c.Detail = "node " + r.NodeVersion + " is too old"
			c.Next = "install Node 22 or later"
		}
		out = append(out, c)
	}

	if r.ProtocolVersion == 0 {
		return append(out, Check{Name: prefix + "handshake", Status: StatusFail,
			Detail: "cannot start: " + errText(), Next: runByHand})
	}
	version := r.AgentVersion
	if version == "" {
		version = "unknown"
	}
	hs := Check{Name: prefix + "handshake", Status: StatusOK,
		Detail: fmt.Sprintf("protocol %d, agent version %s", r.ProtocolVersion, version)}
	if a.VersionPin != "" && a.VersionPin != r.AgentVersion {
		hs.Status = StatusWarn
		hs.Detail += " (version_pin " + a.VersionPin + ")"
		hs.Next = "install version " + a.VersionPin + " of the adapter, or change acp.agents." + id + ".version_pin"
	}
	out = append(out, hs)

	sess := Check{Name: prefix + "session", Status: StatusOK}
	switch {
	case r.SessionOK:
		sess.Detail = "session start ok (the login is checked at the first prompt)"
	case r.NotLoggedIn:
		sess.Status, sess.Detail = StatusFail, "not logged in"
		sess.Next = "run claude once as the user that runs tether, and sign in"
	default:
		sess.Status, sess.Detail, sess.Next = StatusFail, "session start failed: "+errText(), runByHand
	}
	return append(out, sess)
}

// acpInstallText returns the next action for an adapter program that is not found.
func acpInstallText(id string) string {
	switch id {
	case "claude-code":
		return "install @agentclientprotocol/claude-agent-acp, or set acp.agents.claude-code.command"
	case "codex":
		return "install codex-acp, or set acp.agents.codex.command"
	}
	return "install the adapter of " + id + ", or set acp.agents." + id + ".command"
}

// underHome reports whether path is in the home folder of the user.
func underHome(path string) bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	rel, err := filepath.Rel(home, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}

// nodeMajor returns the major version of a node version text such as "v22.3.0". A text that
// does not parse gives 0, which counts as too old.
func nodeMajor(v string) int {
	major, _, _ := strings.Cut(strings.TrimPrefix(v, "v"), ".")
	n, err := strconv.Atoi(major)
	if err != nil {
		return 0
	}
	return n
}

// checkDisk checks the free disk space of the data folder. A minFree of 0 gives minFreeBytes.
func (d *Doctor) checkDisk(minFree uint64) Check {
	if minFree == 0 {
		minFree = minFreeBytes
	}
	c := Check{Name: "disk", Status: StatusOK}
	dir := d.DataDir
	// The data folder can be missing before the first run. Use the nearest parent.
	for {
		if _, err := os.Stat(dir); err == nil || filepath.Dir(dir) == dir {
			break
		}
		dir = filepath.Dir(dir)
	}
	free := d.freeBytes
	if free == nil {
		free = statfsFree
	}
	n, err := free(dir)
	if err != nil {
		c.Status, c.Detail, c.Next = StatusWarn, "cannot read the free space: "+err.Error(), "check the disk of "+dir
		return c
	}
	c.Detail = fmt.Sprintf("%.1f GB free in %s", float64(n)/(1<<30), dir)
	if n < minFree {
		c.Status = StatusWarn
		c.Next = "free some disk space; the logs, the cache, and state.db need room"
	}
	return c
}

// checkCheckpoints shows whether the file checkpoints of /rollback are on, whether git 2.32
// or later is there for them, and the size of the store.
func (d *Doctor) checkCheckpoints(ctx context.Context, cfg *config.Config) Check {
	c := Check{Name: "checkpoints", Status: StatusOK}
	if !cfg.Checkpoints.Enabled {
		c.Detail = "off (checkpoints.enabled: false)"
		return c
	}
	noGit := func() Check {
		c.Status, c.Detail = StatusWarn, "on, but git 2.32 or later is not installed"
		c.Next = "install git 2.32 or later, or set checkpoints.enabled: false"
		return c
	}
	bin, err := d.lookPath("git")
	if err != nil {
		return noGit()
	}
	gctx, cancel := context.WithTimeout(ctx, secondsOr(cfg.Doctor.CheckTimeoutS, checkTimeout))
	defer cancel()
	if checkpoint.CheckGit(gctx, bin) != nil {
		return noGit()
	}
	n, err := checkpoint.StoreSize(d.DataDir)
	if err != nil {
		c.Status, c.Detail = StatusWarn, "on; cannot read the size of the store: "+err.Error()
		c.Next = "check the mode of " + filepath.Join(d.DataDir, "checkpoints")
		return c
	}
	c.Detail = fmt.Sprintf("on; the store uses %.1f MB of %d MB", float64(n)/(1<<20), cfg.Checkpoints.MaxTotalSizeMB)
	return c
}

// checkMemory lists the entries of memory.md and user_profile.md that the memory threat scan
// blocks. The prompt shows a BLOCKED line in place of such an entry. entryMax is
// memory.entry_max_chars, so the check blocks the same entries as the prompt. A value of 0 or
// less uses the default limit.
func (d *Doctor) checkMemory(entryMax int) Check {
	c := Check{Name: "memory", Status: StatusOK}
	dir := filepath.Join(d.DataDir, "memory")
	// Open makes the folder, so look first.
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		c.Detail = "no memory yet"
		return c
	}
	st, err := memory.Open(dir, 0, 0, 0)
	if err != nil {
		c.Status, c.Detail, c.Next = StatusWarn, "cannot open the memory store: "+err.Error(), "check the folder "+dir
		return c
	}
	var items []string
	var firstID string
	for _, t := range []struct{ target, file string }{
		{memory.TargetMemory, "memory.md"},
		{memory.TargetUser, "user_profile.md"},
		{memory.TargetRule, "rules.md"},
	} {
		entries, err := st.ReadEntries(t.target)
		if err != nil {
			c.Status, c.Detail, c.Next = StatusWarn, "cannot read "+t.file+": "+err.Error(), "check the file "+filepath.Join(dir, t.file)
			return c
		}
		for _, e := range entries {
			if _, blocked := tools.MemoryBlockedLineWithin(e, entryMax); !blocked {
				continue
			}
			id := tools.MemoryEntryID(e)
			if firstID == "" {
				firstID = id
			}
			items = append(items, t.file+" "+id+" ("+strings.Join(tools.MemoryThreatIDsWithin(e, entryMax), ", ")+")")
		}
	}
	if len(items) == 0 {
		c.Detail = "no blocked entries"
		return c
	}
	c.Status = StatusWarn
	noun := "entries"
	if len(items) == 1 {
		noun = "entry"
	}
	c.Detail = fmt.Sprintf("%d blocked %s: %s", len(items), noun, strings.Join(items, "; "))
	c.Next = "ask the agent to remove each entry with the memory tool, for example: remove " + firstID
	return c
}

// checkDataDir warns when other users can read the data folder. app.New also tightens the
// mode. The check gives a warning, not a failure, because some file systems have no Unix modes.
func (d *Doctor) checkDataDir() Check {
	c := Check{Name: "data folder", Status: StatusOK}
	info, err := os.Stat(d.DataDir)
	if errors.Is(err, fs.ErrNotExist) {
		c.Detail = "not created yet"
		return c
	}
	if err != nil {
		c.Status, c.Detail, c.Next = StatusWarn, "cannot read the data folder: "+err.Error(), "check the permissions of "+filepath.Dir(d.DataDir)
		return c
	}
	perm := info.Mode().Perm()
	if perm&0o077 == 0 {
		c.Detail = fmt.Sprintf("mode %04o", perm)
		return c
	}
	c.Status = StatusWarn
	kept := d.modesKept
	if kept == nil {
		kept = probeModes
	}
	if kept(d.DataDir) {
		c.Detail = fmt.Sprintf("mode %04o: other users can read the data folder", perm)
		c.Next = "chmod 700 " + d.DataDir
		return c
	}
	c.Detail = fmt.Sprintf("mode %04o; the file system does not keep Unix modes", perm)
	c.Next = "move the data folder to a Linux file system and set TETHER_HOME to it"
	return c
}

// probeModes reports whether the file system of dir keeps Unix modes. It returns false only
// when a file keeps no mode of 0600 after a chmod.
func probeModes(dir string) bool {
	f, err := os.CreateTemp(dir, ".doctor-mode-*")
	if err != nil {
		return true
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)
	if err := os.Chmod(name, 0o600); err != nil {
		return true
	}
	info, err := os.Stat(name)
	if err != nil {
		return true
	}
	return info.Mode().Perm() == 0o600
}

// checkRelease compares Version with the newest release on GitHub. A dev build sends no
// request. A failure is a warning, because doctor must not fail without the network.
// A timeout of 0 or less gives checkTimeout.
func (d *Doctor) checkRelease(ctx context.Context, timeout time.Duration) Check {
	if timeout <= 0 {
		timeout = checkTimeout
	}
	c := Check{Name: "release", Status: StatusOK}
	if update.IsDev(d.Version) {
		c.Detail = "dev build; the release check is off"
		return c
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cl := update.Client{HC: d.hc(), APIBase: d.ReleaseAPI, UserAgent: "tether-agent/" + d.Version}
	rel, err := cl.Latest(ctx)
	if err != nil {
		c.Status, c.Detail = StatusWarn, "cannot reach GitHub: "+err.Error()
		c.Next = "check the network, or run tether update --check later"
		return c
	}
	cmp, err := update.Compare(d.Version, rel.Version)
	if err != nil {
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("cannot compare %s with %s: %v", d.Version, rel.Version, err)
		return c
	}
	switch {
	case cmp < 0:
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("%s is available; you run %s (released %s)",
			rel.Version, d.Version, rel.PublishedAt.Format("2006-01-02"))
		c.Next = "run tether update"
	case cmp == 0:
		c.Detail = d.Version + " is the newest release"
	default:
		c.Detail = fmt.Sprintf("%s is newer than the newest release, %s", d.Version, rel.Version)
	}
	return c
}

// statfsFree returns the free bytes of the file system of dir for a normal user.
func statfsFree(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
