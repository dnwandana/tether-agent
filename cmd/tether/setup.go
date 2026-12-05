package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/setup"
)

// checkRootUnit refuses a unit that runs the gateway as root. Tests replace it.
var checkRootUnit = setup.CheckRootUnit

// runSetup runs the setup wizard and returns the exit code.
func runSetup(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("setup", flag.ContinueOnError)
	dataFlag := fl.String("data-dir", "", "data folder (default: TETHER_HOME, then ~/.tether)")
	system := fl.Bool("system", false, "write a system unit instead of a user unit (needs root)")
	allowRoot := fl.Bool("allow-root", false, "let the unit run the gateway as root")
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) > 0 {
		return usageError(stderr, "setup", "unexpected argument: "+rest[0])
	}
	// Step 5 writes a unit only on Linux, so the check applies only there.
	if runtime.GOOS == "linux" {
		if err := checkRootUnit(*system, *allowRoot); err != nil {
			fmt.Fprintf(stderr, "%v\n", err)
			return 1
		}
	}
	pick := dataDir
	if *system {
		pick = sudoDataDir
	}
	dir, err := filepath.Abs(pick(*dataFlag))
	if err != nil {
		fmt.Fprintf(stderr, "setup: %v\n", err)
		return 1
	}
	// The system unit runs as the user who called sudo, so that user must own the files.
	if *system {
		defer func() {
			if err := giveToSudoUser(dir); err != nil {
				u := os.Getenv("SUDO_USER")
				fmt.Fprintf(stderr, "setup: cannot give %s to %s: %v. Run: sudo chown -R %s: %s\n", dir, u, err, u, dir)
			}
		}()
	}
	bin, err := os.Executable()
	if err != nil {
		bin = "/usr/local/bin/tether"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	w := &setup.Wizard{
		In:           bufio.NewReader(stdin),
		Out:          stdout,
		DataDir:      dir,
		HC:           newCLIClient(),
		TelegramBase: telegramBaseURL,
		BinPath:      bin,
		System:       *system,
		AllowRoot:    *allowRoot,
	}
	// A real terminal lets the wizard hide the API key and the bot token while the user types.
	if f, ok := stdin.(*os.File); ok {
		w.Term = f
	}
	if err := w.Run(ctx); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	return 0
}

// newCLIClient returns the HTTP client of setup and doctor. It refuses a redirect to another
// host or from https to http, so the API key of an entry stays on the host of the entry.
func newCLIClient() *http.Client {
	return &http.Client{CheckRedirect: provider.CheckRedirect}
}
