package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/issues"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/setup"
)

// runDoctor runs the doctor checks and returns the exit code.
func runDoctor(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("doctor", flag.ContinueOnError)
	dataFlag := fl.String("data-dir", "", "data folder (default: TETHER_HOME, then ~/.tether)")
	issuesFlag := fl.Bool("issues", false, "show the failure report, not the checks")
	daysFlag := fl.Int("days", 7, "--issues only: the number of days, 1 to 90")
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) > 0 {
		return usageError(stderr, "doctor", "unexpected argument: "+rest[0])
	}
	daysSet := false
	fl.Visit(func(f *flag.Flag) { daysSet = daysSet || f.Name == "days" })
	if daysSet && !*issuesFlag {
		return usageError(stderr, "doctor", "--days needs --issues")
	}
	if *daysFlag < 1 || *daysFlag > 90 {
		return usageError(stderr, "doctor", "--days must be 1 to 90")
	}
	if *issuesFlag {
		return runIssues(dataDir(*dataFlag), *daysFlag, stdout, stderr)
	}
	d := &setup.Doctor{DataDir: dataDir(*dataFlag), HC: newCLIClient(), TelegramBase: telegramBaseURL,
		Version: version, ReleaseAPI: doctorReleaseAPI}
	checks := d.Run(context.Background())
	fmt.Fprint(stdout, setup.Format(checks))
	if setup.HasFail(checks) {
		return 1
	}
	return 0
}

// runIssues prints the failure report of the last days. It opens state.db
// read-only, so it never migrates and works while the gateway runs. It always
// returns 0, because it is a report. An item holds stored text, so it removes
// each control rune before the print.
func runIssues(dir string, days int, stdout, stderr io.Writer) int {
	d, err := db.OpenReadOnly(filepath.Join(dir, "state.db"))
	if err != nil {
		fmt.Fprintf(stderr, "doctor --issues: %v\n", err)
		return 0
	}
	defer d.Close()
	r, err := issues.Build(context.Background(), d, days, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "doctor --issues: %v\n", err)
		return 0
	}
	for i := range r.Items {
		r.Items[i].Kind = security.CleanSummary(r.Items[i].Kind)
		r.Items[i].Text = security.CleanSummary(r.Items[i].Text)
	}
	fmt.Fprint(stdout, issues.Format(r))
	return 0
}
