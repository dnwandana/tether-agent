package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/obs"
)

// runUsage runs the usage subcommand and returns the exit code. It opens only state.db and
// does not load the config.
func runUsage(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("usage", flag.ContinueOnError)
	dataFlag := fl.String("data-dir", "", "data folder (default: TETHER_HOME, then ~/.tether)")
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) > 1 {
		return usageError(stderr, "usage", "unexpected argument: "+rest[1])
	}
	scope := "today"
	if len(rest) == 1 {
		scope = rest[0]
	}
	since, ok := obs.UsageSince(scope, time.Now())
	if !ok {
		r := obs.UsageRanges
		list := strings.Join(r[:len(r)-1], ", ") + ", or " + r[len(r)-1]
		return usageError(stderr, "usage", "unknown range "+scope+"; use "+list)
	}
	dir := dataDir(*dataFlag)
	dbPath := filepath.Join(dir, "state.db")
	if _, err := os.Stat(dbPath); err != nil {
		fmt.Fprintf(stderr, "usage: cannot open %s: %v\n", dbPath, err)
		return 1
	}
	d, err := db.Open(dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "usage: %v\n", err)
		return 1
	}
	defer d.Close()
	rows, compactions, err := obs.UsageReport(context.Background(), d, since, "")
	if err != nil {
		fmt.Fprintf(stderr, "usage: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Usage %s (all chats):\n%s\nCompactions: %d\n", obs.UsageRangeHead(scope), obs.FormatUsage(rows), compactions)
	return 0
}
