package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/gatewaylock"
	"github.com/dnwandana/tether-agent/internal/update"
)

// newUpdater builds the Updater of the update command. Tests replace it.
var newUpdater func(stdout io.Writer, download, api time.Duration) *update.Updater = defaultUpdater

// systemUnitPath is the system-wide unit of the gateway. When it exists, the restart hint
// gives the sudo command. Tests replace it.
var systemUnitPath = "/etc/systemd/system/tether.service"

// geteuid returns the effective user ID. Tests replace it.
var geteuid = os.Geteuid

// lookupHome returns the home folder of the OS user name. Tests replace it.
var lookupHome = func(name string) (string, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// userUnitPath returns the user unit of the gateway. Tests replace it.
var userUnitPath = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "systemd", "user", "tether.service")
}

// runSystemctl runs systemctl with args. Tests replace it.
var runSystemctl = func(ctx context.Context, stdout, stderr io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

// defaultUpdater returns the Updater for this binary and the GitHub releases of the
// repository. Progress lines go to stdout.
func defaultUpdater(stdout io.Writer, download, api time.Duration) *update.Updater {
	return &update.Updater{
		Current: version,
		Client:  &update.Client{UserAgent: "tether-agent/" + version, APITimeout: api},
		Out:     stdout,

		DownloadTimeout: download,
	}
}

// runUpdate replaces this binary with a GitHub release. It reads config.yaml and .env of the
// data folder only for the update time limits. A file that does not load gives a warning and
// the default limits. It never reads state.db. It reads and writes the files in <data>/update/: the
// skip list of the rolled-back versions and the probation of a new release. It probes gateway.lock
// to find a running gateway.
func runUpdate(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fl.Bool("check", false, "")
	tag := fl.String("tag", "", "")
	force := fl.Bool("force", false, "")
	dir := fl.String("data-dir", "", "")
	restart := fl.Bool("restart", false, "")
	noRestart := fl.Bool("no-restart", false, "")
	rollback := fl.Bool("rollback", false, "")
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) > 0 {
		return usageError(stderr, "update", "unexpected argument: "+rest[0])
	}
	if *restart && *noRestart {
		return usageError(stderr, "update", "--restart and --no-restart cannot be used together")
	}
	if *rollback && (*check || *tag != "" || *force) {
		return usageError(stderr, "update", "--rollback cannot be used with --check, --tag, or --force")
	}

	data := sudoDataDir(*dir)
	cfg := config.Default()
	if _, err := os.Stat(filepath.Join(data, "config.yaml")); err == nil {
		if loaded, err := skillsConfig(data); err != nil {
			cause := strings.ReplaceAll(err.Error(), "\n", "; ")
			fmt.Fprintf(stderr, "Warning: cannot read config.yaml (%s). The update uses the default time limits.\n", cause)
		} else {
			cfg = loaded
		}
	}

	// An interrupt cancels the download, so the install does not start with a part file.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *rollback {
		return runRollback(ctx, data, stdout, stderr, *restart, *noRestart)
	}
	var skipped []string
	if *tag == "" {
		var err error
		if skipped, err = update.ReadSkipped(data); err != nil {
			fmt.Fprintf(stderr, "Warning: cannot read the skip list (%v). The update skips no release.\n", err)
			skipped = nil
		}
	}
	// Updater.Run adds the v prefix to a tag without one.
	opts := update.Options{Tag: *tag, Check: *check, Force: *force, Skip: skipped}
	res, err := newUpdater(stdout, time.Duration(cfg.Update.DownloadTimeoutS)*time.Second,
		time.Duration(cfg.Update.APITimeoutS)*time.Second).Run(ctx, opts)
	if err != nil {
		fmt.Fprintf(stderr, "update: %v\n", err)
		return 1
	}

	switch res.State {
	case update.StateNewer:
		fmt.Fprintf(stdout, "tether %s is available; you run %s. Run tether update to install it.\n",
			res.Available, res.Current)
	case update.StateSame:
		fmt.Fprintf(stdout, "tether %s is the newest release\n", res.Current)
	case update.StateAhead:
		fmt.Fprintf(stdout, "tether %s is newer than the newest release, %s\n", res.Current, res.Available)
	case update.StateDev:
		fmt.Fprintf(stdout, "this is a dev build; the newest release is %s\n", res.Available)
	case update.StateSkipped:
		fmt.Fprintf(stdout, "%s was rolled back. Run tether update --tag %s to install it.\n", res.Available, res.Available)
	case update.StateUpdated:
		fmt.Fprintf(stdout, "updated tether %s → %s at %s\n", res.Current, res.Available, res.BinPath)
		if *tag != "" {
			if info, err := os.Stat(data); err == nil && info.IsDir() {
				if err := update.RemoveSkipped(data, res.Available); err != nil {
					fmt.Fprintf(stderr, "Warning: cannot update the skip list: %v\n", err)
				}
			}
		}
		if err := writeProbation(data, res); err != nil {
			fmt.Fprintf(stderr, "Warning: cannot start the probation of the new release: %v\n", err)
		}
		// gatewaylock.Held opens the file read-only and never creates it. An error gives no hint.
		held, err := gatewaylock.Held(filepath.Join(data, "gateway.lock"))
		if err == nil && held {
			return restartGateway(ctx, stdout, stderr, "tether "+res.Available, *restart, *noRestart)
		}
	}
	return 0
}

// restartGateway restarts the running gateway after an update, or prints the hint. The order
// of the checks is: the gateway runs this command, --no-restart or a user unit under sudo,
// --restart, a terminal that answers the question, and else the hint. Hermes restarts every gateway after an update with
// no question. Here the owner chooses, because a restart ends the running turns.
// running names the version that runs after the restart, for example "tether 0.9.0".
func restartGateway(ctx context.Context, stdout, stderr io.Writer, running string, force, skip bool) int {
	if os.Getenv("TETHER_GATEWAY") == "1" {
		fmt.Fprintln(stdout, "the gateway runs this command, so it cannot restart itself. Send /restart in the chat.")
		return 0
	}
	_, statErr := os.Stat(systemUnitPath)
	systemUnit := statErr == nil
	hint := restartHint(runtime.GOOS, systemUnit)
	if skip || !systemUnit && sudoUserUnit() {
		fmt.Fprintln(stdout, hint)
		return 0
	}
	if !force {
		if !stdioIsTerminal() {
			fmt.Fprintln(stdout, hint)
			return 0
		}
		p := &termPrompter{ctx: ctx, r: bufio.NewReader(stdin), out: stdout}
		yes, err := p.ConfirmYes("Restart the gateway now? The running turns get time to end first.")
		if err != nil || !yes {
			fmt.Fprintln(stdout, hint)
			return 0
		}
	}

	var args []string
	switch {
	case runtime.GOOS != "linux":
		fmt.Fprintln(stdout, "the gateway does not run under systemd; stop it and start it again")
		return 0
	case systemUnit && geteuid() == 0:
		args = []string{"restart", "tether"}
	case systemUnit:
		fmt.Fprintln(stdout, hint)
		return 0
	default:
		if _, err := os.Stat(userUnitPath()); err != nil {
			fmt.Fprintln(stdout, "the gateway does not run under systemd; stop it and start it again")
			return 0
		}
		args = []string{"--user", "restart", "tether"}
	}
	command := "systemctl " + strings.Join(args, " ")
	fmt.Fprintf(stdout, "restarting the gateway: %s\n", command)
	if err := runSystemctl(ctx, stdout, stderr, args...); err != nil {
		fmt.Fprintf(stderr, "update: the binary is updated, but the restart failed: %v. Run: %s\n", err, command)
		return 1
	}
	fmt.Fprintf(stdout, "the gateway restarted with %s\n", running)
	return 0
}

// binVersion runs "<bin> version" and returns the version that it prints, or "" when the run
// fails. Tests replace it.
var binVersion = func(ctx context.Context, bin string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "version").Output()
	if err != nil {
		return ""
	}
	v, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "tether ")
	if !ok {
		return ""
	}
	return v
}

// writeProbation starts the probation of the release that res installed. While the file
// exists, the start script of the unit counts the starts of the new binary. It writes
// nothing when the data folder does not exist, because no gateway ran there.
func writeProbation(data string, res update.Result) error {
	if info, err := os.Stat(data); err != nil || !info.IsDir() {
		return nil
	}
	p := update.Probation{From: res.Current, To: res.Available, At: time.Now().UnixMilli()}
	if err := update.WriteProbation(data, p); err != nil {
		return err
	}
	return giveToSudoUser(update.StateDir(data))
}

// runRollback puts <bin>.prev back, keeps the current binary as <bin>.failed, adds this
// version to the skip list, and ends its probation. It skips the two state steps when
// writeRollbackState is false. Then it restarts a running gateway with the flow of an update.
func runRollback(ctx context.Context, data string, stdout, stderr io.Writer, restart, noRestart bool) int {
	bin := newUpdater(io.Discard, 0, 0).BinPath
	if bin == "" {
		var err error
		if bin, err = update.ExecutablePath(); err != nil {
			fmt.Fprintf(stderr, "update: %v\n", err)
			return 1
		}
	}
	if err := update.Rollback(bin); err != nil {
		if errors.Is(err, update.ErrNoPrev) {
			fmt.Fprintf(stderr, "update: No previous binary at %s. Run tether update --tag <version> to install an older release.\n", update.PrevPath(bin))
			return 1
		}
		fmt.Fprintf(stderr, "update: %v\n", err)
		return 1
	}
	to := binVersion(ctx, bin)
	label := "tether " + to
	if to == "" {
		to = "the previous binary"
		label = to
	}
	fmt.Fprintf(stdout, "rolled back tether %s → %s at %s. The failed binary is at %s.failed.\n", version, to, bin, bin)
	if writeRollbackState(data) {
		if err := update.AddSkipped(data, version); err != nil {
			fmt.Fprintf(stderr, "Warning: %v\n", err)
		}
		if _, err := update.EndProbation(data, version); err != nil {
			fmt.Fprintf(stderr, "Warning: %v\n", err)
		}
		if err := giveToSudoUser(update.StateDir(data)); err != nil {
			fmt.Fprintf(stderr, "Warning: %v\n", err)
		}
	}
	held, err := gatewaylock.Held(filepath.Join(data, "gateway.lock"))
	if err == nil && held {
		return restartGateway(ctx, stdout, stderr, label, restart, noRestart)
	}
	return 0
}

// writeRollbackState reports whether runRollback writes the state files of the data folder.
// Like writeProbation, it writes nothing when the data folder does not exist, because no
// gateway ran there. Under sudo, a write would also make the folder as root. A dev build has
// no release version to skip, so it writes nothing too.
func writeRollbackState(data string) bool {
	info, err := os.Stat(data)
	return err == nil && info.IsDir() && update.ValidVersion(version)
}

// sudoUserUnit reports whether the process runs as root under sudo and the user unit of
// SUDO_USER exists. systemctl as root cannot restart the user unit of another user, so the
// command prints the hint for that user and does not ask.
func sudoUserUnit() bool {
	name := os.Getenv("SUDO_USER")
	if name == "" || geteuid() != 0 {
		return false
	}
	home, err := lookupHome(name)
	if err != nil || home == "" {
		return false
	}
	_, err = os.Stat(filepath.Join(home, ".config", "systemd", "user", "tether.service"))
	return err == nil
}

// sudoDataDir returns the data folder for update and for setup --system. The order is
// --data-dir, TETHER_HOME, the home of SUDO_USER when the process runs as root, and then
// ~/.tether. The sudo rule exists because sudo sets the home folder to the home of root.
func sudoDataDir(flagValue string) string {
	if flagValue != "" || os.Getenv("TETHER_HOME") != "" {
		return dataDir(flagValue)
	}
	if name := os.Getenv("SUDO_USER"); name != "" && geteuid() == 0 {
		if home, err := lookupHome(name); err == nil && home != "" {
			return filepath.Join(home, ".tether")
		}
	}
	return dataDir("")
}

// lchown changes the owner of a file. Tests replace it.
var lchown = os.Lchown

// giveToSudoUser gives dir and all its files to the user who called sudo. The gateway of a
// system unit runs as that user, and it cannot read the 0600 files that root wrote. It does
// nothing when the process is not root or when sudo did not set SUDO_UID and SUDO_GID.
func giveToSudoUser(dir string) error {
	if geteuid() != 0 {
		return nil
	}
	uid, uerr := strconv.Atoi(os.Getenv("SUDO_UID"))
	gid, gerr := strconv.Atoi(os.Getenv("SUDO_GID"))
	if uerr != nil || gerr != nil || uid == 0 {
		return nil
	}
	return filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return lchown(path, uid, gid)
	})
}

// restartHint returns the line that tells the user to restart a running gateway. systemUnit
// is true when the system-wide unit of the gateway exists. restartGateway prints it when it
// does not run systemctl itself.
func restartHint(goos string, systemUnit bool) string {
	const head = "the gateway still runs the old version; "
	switch {
	case goos == "linux" && systemUnit:
		return head + "restart it: sudo systemctl restart tether"
	case goos == "linux":
		return head + "restart it: systemctl --user restart tether"
	}
	return head + "stop and start the gateway"
}
