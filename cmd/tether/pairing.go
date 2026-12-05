package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/telegram"
)

// runPairing runs the pairing subcommand and returns the exit code. It opens state.db and
// nothing else. The running gateway reads the pairing table on each message, so a change is
// visible at once.
func runPairing(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("pairing", flag.ContinueOnError)
	dataFlag := fl.String("data-dir", "", "data folder (default: TETHER_HOME, then ~/.tether)")
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) == 0 {
		return usageError(stderr, "pairing", "a command is needed: list, approve, or revoke")
	}
	cmd, params := rest[0], rest[1:]
	platform := defaultPairPlatform
	switch cmd {
	case "list":
		if len(params) > 1 {
			return usageError(stderr, "pairing", "unexpected argument: "+params[1])
		}
		platform = ""
		if len(params) == 1 {
			platform = params[0]
		}
	case "approve", "revoke":
		switch len(params) {
		case 0:
			what := "a code"
			if cmd == "revoke" {
				what = "a user id"
			}
			return usageError(stderr, "pairing", cmd+" needs "+what)
		case 1:
		case 2:
			platform, params = params[0], params[1:]
		default:
			return usageError(stderr, "pairing", "unexpected argument: "+params[2])
		}
	default:
		return usageError(stderr, "pairing", "unknown command: "+cmd)
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	dbPath := filepath.Join(dataDir(*dataFlag), "state.db")
	if _, err := os.Stat(dbPath); err != nil {
		fmt.Fprintf(stderr, "pairing: cannot open %s: %v\n", dbPath, err)
		return 1
	}
	d, err := db.Open(dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "pairing: %v\n", err)
		return 1
	}
	defer d.Close()
	p := &telegram.Pairing{DB: d}
	ctx := context.Background()
	switch cmd {
	case "list":
		return pairingList(ctx, p, platform, stdout, stderr)
	case "approve":
		return pairingApprove(ctx, p, platform, params[0], stdout, stderr)
	default:
		return pairingRevoke(ctx, p, platform, params[0], stdout, stderr)
	}
}

// pairingList prints the pending requests and the approved users. It never prints a code,
// because the table keeps only a hash of each code.
func pairingList(ctx context.Context, p *telegram.Pairing, platform string, stdout, stderr io.Writer) int {
	rows, err := p.List(ctx, platform)
	if err != nil {
		fmt.Fprintf(stderr, "pairing list: %v\n", err)
		return 1
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "No pairing data found. No one has tried to pair yet.")
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PLATFORM\tUSER ID\tNAME\tSTATUS\tSINCE")
	for _, r := range rows {
		since := r.CreatedAt
		if r.Status == telegram.PairApproved {
			since = r.ApprovedAt
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Platform, r.UserID, r.UserName, r.Status,
			since.Local().Format(time.DateTime))
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	return 0
}

// pairingApprove approves a pairing code and prints the Hermes messages.
func pairingApprove(ctx context.Context, p *telegram.Pairing, platform, code string, stdout, stderr io.Writer) int {
	uid, err := p.Approve(ctx, platform, code)
	switch {
	case err == nil:
		fmt.Fprintf(stdout, "Approved! User %s on %s can now use the bot.\n", uid, platform)
		fmt.Fprintln(stdout, "The bot recognizes the user on the next message.")
		return 0
	case errors.Is(err, telegram.ErrPairLockedOut):
		fmt.Fprintf(stderr, "pairing approve: platform %s is locked after too many failed approvals.\n", platform)
		fmt.Fprintln(stderr, "The lock stays for 1 hour after the last failed approval. Try again after that time.")
		return 1
	case errors.Is(err, telegram.ErrPairCodeNotFound), errors.Is(err, telegram.ErrPairCodeExpired):
		fmt.Fprintf(stderr, "pairing approve: code %s not found or expired for platform %s.\n",
			strings.ToUpper(strings.TrimSpace(code)), platform)
		fmt.Fprintln(stderr, "Run 'tether pairing list' to see the pending requests.")
		return 1
	default:
		fmt.Fprintf(stderr, "pairing approve: %v\n", err)
		return 1
	}
}

// pairingRevoke removes the access of a user.
func pairingRevoke(ctx context.Context, p *telegram.Pairing, platform, userID string, stdout, stderr io.Writer) int {
	err := p.Revoke(ctx, platform, userID)
	switch {
	case err == nil:
		fmt.Fprintf(stdout, "Revoked access for user %s on %s.\n", userID, platform)
		return 0
	case errors.Is(err, telegram.ErrPairUserNotFound):
		fmt.Fprintf(stderr, "pairing revoke: User %s not found for platform %s.\n", userID, platform)
		return 1
	default:
		fmt.Fprintf(stderr, "pairing revoke: %v\n", err)
		return 1
	}
}
