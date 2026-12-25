package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// benchRow is one benchmark metric from the CSV of benchstat.
type benchRow struct {
	Name, Unit, Delta string
	Before, After, P  float64
	RunsBefore        int
	RunsAfter         int
}

// macro is the content of one macro.json file.
type macro struct {
	Code             string  `json:"code"`
	Go               string  `json:"go"`
	CPU              string  `json:"cpu"`
	Cores            int     `json:"cores"`
	GoMaxProcs       int     `json:"gomaxprocs"`
	GOOS             string  `json:"goos"`
	GOARCH           string  `json:"goarch"`
	Kernel           string  `json:"kernel"`
	Profile          string  `json:"profile"`
	ProfileCores     int     `json:"profile_cores"`
	ProfileMemMiB    int     `json:"profile_mem_mib"`
	StartupOOM       bool    `json:"startup_oom"`
	SoakOOM          bool    `json:"soak_oom"`
	WebSourceHash    string  `json:"web_source_hash"`
	SuiteWallS       float64 `json:"suite_wall_s"`
	SuiteCPUS        float64 `json:"suite_cpu_s"`
	StartupVersionMS float64 `json:"startup_version_ms"`
	StartupChatMS    float64 `json:"startup_chat_ms"`
	SoakMaxRSSKiB    int     `json:"soak_max_rss_kib"`
	SoakFailed       bool    `json:"soak_failed"`
	BinaryBytes      int     `json:"binary_bytes"`
}

// readMacro reads <dir>/macro.json and rejects unknown fields.
func readMacro(dir string) (macro, error) {
	var m macro
	f, err := os.Open(filepath.Join(dir, "macro.json"))
	if err != nil {
		return m, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("%s: %w", filepath.Join(dir, "macro.json"), err)
	}
	return m, nil
}

// stoppedRun is one line of stopped.txt: a benchmark binary run that the memory limit stopped.
type stoppedRun struct {
	Pkg string
	Run int
}

// readStopped reads <dir>/stopped.txt. A missing file means that no run stopped.
func readStopped(dir string) ([]stoppedRun, error) {
	path := filepath.Join(dir, "stopped.txt")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []stoppedRun
	for i, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			return nil, fmt.Errorf("%s: line %d: want \"<package> <run>\", got %q", path, i+1, line)
		}
		n, err := strconv.Atoi(f[1])
		if err != nil {
			return nil, fmt.Errorf("%s: line %d: want \"<package> <run>\", got %q", path, i+1, line)
		}
		runs = append(runs, stoppedRun{Pkg: f[0], Run: n})
	}
	return runs, nil
}

// parseCSV reads the CSV of benchstat. It skips the geomean rows and the
// rows with one field. It removes the -<gomaxprocs> suffix from each name
// when gomaxprocs is more than 1.
func parseCSV(r io.Reader, gomaxprocs int) ([]benchRow, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	var rows []benchRow
	unit := ""
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(rec) < 2 {
			continue
		}
		if len(rec) >= 3 && rec[2] == "CI" {
			unit = rec[1]
			continue
		}
		name := rec[0]
		if name == "" || name == "geomean" || len(rec) < 7 {
			continue
		}
		if gomaxprocs > 1 {
			name = strings.TrimSuffix(name, "-"+strconv.Itoa(gomaxprocs))
		}
		row := benchRow{Name: name, Unit: unit, Delta: rec[5], P: 1}
		if row.Before, err = parseValue(rec[1]); err != nil {
			return nil, fmt.Errorf("row %q: before value: %w", rec[0], err)
		}
		if row.After, err = parseValue(rec[3]); err != nil {
			return nil, fmt.Errorf("row %q: after value: %w", rec[0], err)
		}
		if err := parseP(&row, rec[6]); err != nil {
			return nil, fmt.Errorf("row %q: %w", rec[0], err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// parseValue reads one value of the CSV. A benchmark that ran on one side only has an empty
// value on the other side, and parseValue gives NaN for it.
func parseValue(s string) (float64, error) {
	if strings.TrimSpace(s) == "" {
		return math.NaN(), nil
	}
	return strconv.ParseFloat(s, 64)
}

// parseP reads "p=0.011 n=10" or "p=0.000 n=10+9" into the row.
func parseP(row *benchRow, s string) error {
	for f := range strings.FieldsSeq(s) {
		switch {
		case strings.HasPrefix(f, "p="):
			p, err := strconv.ParseFloat(strings.TrimPrefix(f, "p="), 64)
			if err != nil {
				return fmt.Errorf("p value: %w", err)
			}
			row.P = p
		case strings.HasPrefix(f, "n="):
			a, b, found := strings.Cut(strings.TrimPrefix(f, "n="), "+")
			na, err := strconv.Atoi(a)
			if err != nil {
				return fmt.Errorf("run count: %w", err)
			}
			nb := na
			if found {
				if nb, err = strconv.Atoi(b); err != nil {
					return fmt.Errorf("run count: %w", err)
				}
			}
			row.RunsBefore, row.RunsAfter = na, nb
		}
	}
	return nil
}

// benchResult maps the delta and the p value of a benchmark row to a result.
// All metrics are lower is better.
func benchResult(delta string, p float64) string {
	if p > 0.05 {
		return "Same"
	}
	switch {
	case strings.HasPrefix(delta, "-"):
		return "Better"
	case strings.HasPrefix(delta, "+"):
		return "Worse"
	}
	return "Same"
}

// wholeChange returns the change text and the result of a whole-program row.
// A change below 5 percent is Same. The check uses no division.
func wholeChange(before, after float64) (change, result string) {
	if before == 0 {
		return "?", "Same"
	}
	change = fmt.Sprintf("%+.2f%%", (after-before)/before*100)
	if math.Abs(after-before)*100 < 5*before {
		return change, "Same"
	}
	if after < before {
		return change, "Better"
	}
	return change, "Worse"
}

// formatValue writes a value in the unit style of the report.
func formatValue(unit string, v float64) string {
	if math.IsNaN(v) {
		return "—"
	}
	switch unit {
	case "sec/op":
		switch {
		case v >= 1:
			return fmt.Sprintf("%.2f s", v)
		case v >= 1e-3:
			return fmt.Sprintf("%.2f ms", v*1e3)
		case v >= 1e-6:
			return fmt.Sprintf("%.2f µs", v*1e6)
		}
		return fmt.Sprintf("%.2f ns", v*1e9)
	case "B/op", "B", "B-kept":
		switch {
		case v < 1024:
			return fmt.Sprintf("%.0f B", v)
		case v < 1<<20:
			return fmt.Sprintf("%.2f KiB", v/(1<<10))
		case v < 1<<30:
			return fmt.Sprintf("%.2f MiB", v/(1<<20))
		}
		return fmt.Sprintf("%.2f GiB", v/(1<<30))
	}
	if v == math.Trunc(v) {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.2f", v)
}

// areas gives the part of the program that each benchmark measures.
var areas = map[string]string{
	"Turn20Rounds":        "agent turn",
	"DashboardStatus":     "dashboard",
	"UsageReport7d":       "usage report",
	"SessionsPage50":      "dashboard",
	"JobsPage":            "dashboard",
	"IssuesReport7d":      "issues report",
	"Append":              "session writes, migration 017",
	"StreamDelta100KB":    "Telegram stream",
	"ImageMemoryKept":     "image memory",
	"TerminalLargeOutput": "terminal",
	"GateCheck":           "approval gate",
	"AutoCheck":           "approval gate",
	"OwnerWords":          "approval gate",
	"CheckpointTake":      "checkpoints",
	"SeedDBSize":          "migration 017",
}

// areaOf returns the area of a benchmark name, or "-".
func areaOf(name string) string {
	key, _, _ := strings.Cut(name, "/")
	if a, ok := areas[key]; ok {
		return a
	}
	return "-"
}

// wholeRow is one row of the whole-program table.
type wholeRow struct {
	area, name, unit string
	before, after    string
	change, result   string
}

// stoppedCell is the cell text of a value that the memory limit stopped.
const stoppedCell = "— (stopped by the memory limit)"

// isVPS reports whether a side ran under a vps profile.
func isVPS(m macro) bool { return strings.HasPrefix(m.Profile, "vps-") }

// startupCell marks a startup value: a stopped run has no value, and a vps side shows the 100 ms limit.
func startupCell(m macro, v float64) string {
	switch {
	case m.StartupOOM && v == 0:
		return stoppedCell
	case isVPS(m) && v > 100:
		return fmt.Sprintf("%.2f (over the 100 ms limit)", v)
	}
	return fmt.Sprintf("%.2f", v)
}

// rssCell marks the max RSS of the soak. The first rule that matches wins.
func rssCell(m macro) string {
	v := m.SoakMaxRSSKiB
	switch {
	case m.SoakOOM && v == 0:
		return stoppedCell
	case m.SoakOOM:
		return fmt.Sprintf("%d (a helper was stopped by the memory limit)", v)
	case m.SoakFailed && v > 40960:
		return fmt.Sprintf("%d (over the 40 MB limit)", v)
	case m.SoakFailed:
		return fmt.Sprintf("%d (the soak failed)", v)
	}
	return fmt.Sprintf("%d", v)
}

// wholeRows builds the whole-program rows in the fixed order.
func wholeRows(b, a macro) []wholeRow {
	two := func(v float64) string { return fmt.Sprintf("%.2f", v) }
	whole := func(v float64) string { return fmt.Sprintf("%.0f", v) }
	mk := func(area, name, unit string, bv, av float64, f func(float64) string) wholeRow {
		c, r := wholeChange(bv, av)
		return wholeRow{area, name, unit, f(bv), f(av), c, r}
	}
	// A stopped cell has no value to compare, so the row gets no change and no result.
	marked := func(r wholeRow, bc, ac string) wholeRow {
		r.before, r.after = bc, ac
		if bc == stoppedCell || ac == stoppedCell {
			r.change, r.result = "—", "—"
		}
		return r
	}
	suite := ""
	if isVPS(b) || isVPS(a) {
		suite = " (no limit)"
	}
	version := mk("-", "Startup of version", "ms", b.StartupVersionMS, a.StartupVersionMS, two)
	version = marked(version, startupCell(b, b.StartupVersionMS), startupCell(a, a.StartupVersionMS))
	chat := mk("-", "Startup of chat", "ms", b.StartupChatMS, a.StartupChatMS, two)
	chat = marked(chat, startupCell(b, b.StartupChatMS), startupCell(a, a.StartupChatMS))
	rss := mk("-", "Idle memory, max RSS", "KiB", float64(b.SoakMaxRSSKiB), float64(a.SoakMaxRSSKiB), whole)
	rss = marked(rss, rssCell(b), rssCell(a))
	return []wholeRow{
		mk("test suite", "Test suite, wall time"+suite, "s", b.SuiteWallS, a.SuiteWallS, two),
		mk("test suite", "Test suite, CPU time"+suite, "s", b.SuiteCPUS, a.SuiteCPUS, two),
		version,
		chat,
		rss,
		mk("-", "Binary size", "B", float64(b.BinaryBytes), float64(a.BinaryBytes), whole),
	}
}

// stoppedLines returns one line for each package of one side, in the order of the first run of
// the package in stopped.txt.
func stoppedLines(side string, runs []stoppedRun) []string {
	var order []string
	byPkg := map[string][]string{}
	for _, r := range runs {
		if _, ok := byPkg[r.Pkg]; !ok {
			order = append(order, r.Pkg)
		}
		byPkg[r.Pkg] = append(byPkg[r.Pkg], strconv.Itoa(r.Run))
	}
	var lines []string
	for _, pkg := range order {
		word := "run"
		if len(byPkg[pkg]) > 1 {
			word = "runs"
		}
		lines = append(lines, fmt.Sprintf("Stopped by the memory limit: %s on the %s side, %s %s.",
			pkg, side, word, strings.Join(byPkg[pkg], ", ")))
	}
	return lines
}

// profileName returns the profile of one side, or "not recorded" for an old macro.json.
func profileName(m macro) string {
	if m.Profile == "" {
		return "not recorded"
	}
	return m.Profile
}

// coreLimit returns the core limit of one side as text.
func coreLimit(m macro) string {
	if m.ProfileCores == 0 {
		return "no limit"
	}
	return strconv.Itoa(m.ProfileCores)
}

// memLimit returns the memory limit of one side as text.
func memLimit(m macro) string {
	if m.ProfileMemMiB == 0 {
		return "no limit"
	}
	return fmt.Sprintf("%d MiB, no swap", m.ProfileMemMiB)
}

// statement returns the paragraph that tells the reader where the numbers come from.
func statement(m macro) string {
	if !strings.HasPrefix(m.Profile, "vps-") {
		return "**These numbers come from one PC with no limit on the cores or the RAM.** They do not show the speed on a VPS. Use them to compare two versions of the code."
	}
	threads := fmt.Sprintf("%d CPU threads", m.ProfileCores)
	if m.ProfileCores == 1 {
		threads = "1 CPU thread"
	}
	return fmt.Sprintf("**These numbers come from one PC, not from a VPS.** The profile `%s` limits each measured run to %s and %d MiB of RAM of that PC, with no swap. The CPU model, the disk, and the kernel are the values of that PC. A VPS core is often slower, and other users share it. A VPS disk is often slower too. On a VPS, the operating system uses part of the RAM, so the program gets less than the plan size. The test suite and the binary size ran with no limit. Use these numbers to compare two versions of the code. Do not use them as the speed on a VPS.", m.Profile, threads, m.ProfileMemMiB)
}

// render writes the report.
func render(w io.Writer, rows []benchRow, before, after macro, stoppedBefore, stoppedAfter []stoppedRun) error {
	var sb strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&sb, format+"\n", args...) }

	runsB, runsA := 0, 0
	for _, r := range rows {
		runsB = max(runsB, r.RunsBefore)
		runsA = max(runsA, r.RunsAfter)
	}

	p("# Benchmarks")
	p("")
	if after.Profile == "" {
		p("The command `make bench-report BENCH_PROFILE=host` writes this file.")
	} else {
		p("The command `make bench-report BENCH_PROFILE=%s` writes this file.", after.Profile)
	}
	p("")
	p("## Machine and code")
	p("")
	p("| Item | Before | After |")
	p("| --- | --- | --- |")
	p("| Profile | %s | %s |", profileName(before), profileName(after))
	p("| Core limit | %s | %s |", coreLimit(before), coreLimit(after))
	p("| Memory limit | %s | %s |", memLimit(before), memLimit(after))
	p("| Code | %s | %s |", before.Code, after.Code)
	p("| Go | %s | %s |", before.Go, after.Go)
	p("| CPU of the test PC | %s | %s |", before.CPU, after.CPU)
	p("| Cores of the test PC | %d | %d |", before.Cores, after.Cores)
	p("| GOMAXPROCS | %d | %d |", before.GoMaxProcs, after.GoMaxProcs)
	p("| OS and architecture | %s/%s | %s/%s |", before.GOOS, before.GOARCH, after.GOOS, after.GOARCH)
	p("| Kernel | %s | %s |", before.Kernel, after.Kernel)
	p("| Dashboard page hash | %s | %s |", before.WebSourceHash, after.WebSourceHash)
	p("| Runs of each benchmark | %d | %d |", runsB, runsA)
	p("")
	p("%s", statement(after))
	p("")
	p("The two sides ran in turns on one machine. About 1 row in 20 can show a false Better or Worse at p ≤ 0.05.")
	p("")
	p("## Hot paths")
	p("")
	p("| Area | Benchmark | Metric | Before | After | Change | Result |")
	p("| --- | --- | --- | --- | --- | --- | --- |")
	var worse []string
	for _, r := range rows {
		res := benchResult(r.Delta, r.P)
		if math.IsNaN(r.Before) || math.IsNaN(r.After) {
			// The benchmark ran on one side only, so the row has no result.
			res = "—"
		}
		name := "`Benchmark" + r.Name + "`"
		p("| %s | %s | %s | %s | %s | %s | %s |", areaOf(r.Name), name, r.Unit,
			formatValue(r.Unit, r.Before), formatValue(r.Unit, r.After), r.Delta, res)
		if res == "Worse" {
			worse = append(worse, fmt.Sprintf("%s %s: %s", name, r.Unit, r.Delta))
		}
	}
	p("")
	stopped := append(stoppedLines("before", stoppedBefore), stoppedLines("after", stoppedAfter)...)
	if len(stopped) > 0 {
		for _, l := range stopped {
			p("- %s", l)
		}
		p("")
	}
	p("## Whole program")
	p("")
	p("| Area | Value | Metric | Before | After | Change | Result |")
	p("| --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range wholeRows(before, after) {
		p("| %s | %s | %s | %s | %s | %s | %s |", r.area, r.name, r.unit, r.before, r.after, r.change, r.result)
		if r.result == "Worse" {
			worse = append(worse, fmt.Sprintf("%s %s: %s", r.name, r.unit, r.change))
		}
	}
	p("")
	p("## What went up, and why")
	p("")
	p("The test suite time includes the new tests and benchmarks of this change.")
	p("")
	if len(worse) == 0 {
		p("No row went up.")
	}
	for _, l := range worse {
		p("- %s. Reason: (write the reason here).", l)
	}
	_, err := io.WriteString(w, sb.String())
	return err
}
