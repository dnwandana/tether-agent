// Package setup holds the doctor checks, the interactive setup wizard, and the systemd
// unit writer.
package setup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/acp"
	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/dashboard"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/telegram"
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

// pendingRecheck is the wait before the second reading of the pending updates. A message
// can arrive during the check, so one reading over 0 is normal.
const pendingRecheck = 5 * time.Second

// aliveWindow is the age under which a gateway heartbeat shows a running gateway.
const aliveWindow = 2 * time.Minute

// Check is the result of one doctor check. Next is the action that fixes a warning or a
// failure.
type Check = gateway.DoctorCheck

// Doctor checks the install: the config, .env, the providers, Telegram, state.db, the host
// programs, the pending Telegram updates, the systemd unit, the user of the gateway, the MCP servers, the disk, the data folder
// mode, the blocked memory entries, the file checkpoints, the local skills, and the newest release. It needs no user input, and it does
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
	// below then treats a bound name as a secret name. The gateway already set the names at
	// its start, so the in-process doctor must not change them.
	if cfg != nil && !d.InProcess {
		security.UpdatePolicy(func(p *security.Policy) { p.BoundSecrets = slices.Sorted(maps.Keys(cfg.ExecSecrets)) })
	}
	// The redactor knows the bound names now. checkCron redacts with it before its cut.
	red := app.NewNamedRedactor(dotenv)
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
	// The 4 network groups run at the same time. Each group writes into its own slot, so the
	// order of the output does not change. The wait runs before the deferred close of state.db.
	hostCfg := cfg
	if hostCfg == nil {
		def := config.Default()
		hostCfg = &def
	}
	var (
		wg                          sync.WaitGroup
		providers, telegramChecks   []Check
		integrations, releaseChecks []Check
		skillChecks                 []Check
	)
	if cfg != nil {
		d.group(&wg, "providers", &providers, func() []Check { return d.checkProviders(ctx, cfg) })
		d.group(&wg, "telegram", &telegramChecks, func() []Check {
			tg := d.checkTelegram(ctx, cfg)
			res := []Check{tg}
			// The pending updates need a bot token that works.
			if cfg.Telegram.Enabled && tg.Status != StatusFail {
				res = append(res, d.checkPendingUpdates(ctx, cfg, sdb, time.Now()))
			}
			return res
		})
		d.group(&wg, "mcp and acp", &integrations, func() []Check {
			res := d.checkMCP(ctx, cfg, dotenv)
			if cfg.ACP.Enabled {
				res = append(res, d.checkACP(ctx, cfg, dotenv)...)
			}
			return res
		})
	}
	// The release check needs no config, so it also runs when the config does not load.
	d.group(&wg, "release", &releaseChecks, func() []Check {
		return []Check{d.checkRelease(ctx, time.Duration(hostCfg.Doctor.CheckTimeoutS)*time.Second)}
	})
	// The skills check reads the files of each skill and needs no config.
	d.group(&wg, "skills", &skillChecks, func() []Check { return []Check{d.checkSkills()} })
	// The slots go in at these places after the wait.
	netAt := len(out)
	if cfg != nil {
		// A database that does not open counts as no signed-in device (nil sdb).
		out = append(out, d.checkDashboard(ctx, cfg, sdb, time.Now()))
	}
	out = append(out, d.checkStateDB(ctx, sdb, openErr)...)
	out = append(out, d.checkSnapshots(ctx, sdb, time.Now()))
	out = append(out, d.checkCron(ctx, sdb, red)...)
	if c, ok := d.checkUncleanStop(ctx, sdb, time.Now()); ok {
		out = append(out, c)
	}
	if cfg != nil {
		out = append(out, d.checkSecrets(ctx, cfg, dotenv)...)
	}
	out = append(out, d.checkDataDir(), d.checkMemory(hostCfg.Memory.EntryMaxChars), d.checkCheckpoints(ctx, hostCfg))
	skillsAt := len(out)
	out = append(out, d.HostChecks(hostCfg)...)
	if c, ok := d.checkUnit(hostCfg.Agent.RestartDrainTimeoutS); ok {
		out = append(out, c)
	}
	out = append(out, d.checkRoot()...)
	integrationsAt := len(out)
	out = append(out, d.checkDisk(uint64(max(hostCfg.Doctor.MinFreeBytes, 0))))
	releaseAt := len(out)

	wg.Wait()
	// Insert from the last place to the first, so the earlier places stay valid.
	out = slices.Insert(out, releaseAt, releaseChecks...)
	out = slices.Insert(out, integrationsAt, integrations...)
	out = slices.Insert(out, skillsAt, skillChecks...)
	out = slices.Insert(out, netAt, slices.Concat(providers, telegramChecks)...)

	for i := range out {
		out[i].Name = red.Redact(out[i].Name)
		out[i].Detail = red.Redact(out[i].Detail)
		out[i].Next = red.Redact(out[i].Next)
	}
	return out
}

// group runs fn in a goroutine and writes its checks into slot. A panic in fn gives one failed
// check with the name of the group, so the other groups still finish and the gateway stays up.
func (d *Doctor) group(wg *sync.WaitGroup, name string, slot *[]Check, fn func() []Check) {
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Default().Error("doctor: a check group stopped", "group", name, "panic", r)
				*slot = []Check{{Name: name, Status: StatusFail,
					Detail: "the check stopped with an internal error; the log has the cause"}}
			}
		}()
		*slot = fn()
	})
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
// not load. A failed CheckConfig keeps the config, so the other checks still run.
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
	if err := app.CheckConfig(cfg); err != nil {
		detail := strings.TrimPrefix(err.Error(), "config: ")
		key, _, _ := strings.Cut(detail, ": ")
		c.Status, c.Detail = StatusFail, detail
		c.Next = "correct " + key + " in " + path + ", then run tether doctor again"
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
		model, ms, err := TestProvider(ctx, name, pc, d.hc(), time.Duration(cfg.Doctor.CheckTimeoutS)*time.Second, cfg.Provider.AnthropicMaxTokens)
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
