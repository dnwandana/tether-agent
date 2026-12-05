package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write the golden file")

func TestParseCSV(t *testing.T) {
	f, err := os.Open("testdata/bench.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := parseCSV(f, 24)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 8 {
		t.Fatalf("want 8 rows with no geomean row, got %d: %+v", len(rows), rows)
	}
	want := benchRow{Name: "Append/assistant", Unit: "sec/op", Before: 0.008, After: 0.00825,
		Delta: "+3.13%", P: 0.011, RunsBefore: 10, RunsAfter: 10}
	if rows[3] != want {
		t.Fatalf("got %+v, want %+v", rows[3], want)
	}
	if rows[0].Name != "Turn20Rounds" || rows[1].Unit != "rows/turn" || rows[6].Before != 3.3554432e+07 ||
		rows[7].Name != "TerminalLargeOutput/capture" || rows[7].Delta != "?" {
		t.Fatalf("%+v", rows)
	}
}

func TestBenchResult(t *testing.T) {
	for _, c := range []struct {
		delta string
		p     float64
		want  string
	}{
		{"-74.51%", 0.000, "Better"},
		{"+3.13%", 0.011, "Worse"},
		{"+3.13%", 0.05, "Worse"},
		{"-2.00%", 0.06, "Same"},
		{"~", 0.739, "Same"},
		{"0.00%", 1, "Same"},
		{"?", 1, "Same"},
	} {
		if got := benchResult(c.delta, c.p); got != c.want {
			t.Errorf("benchResult(%q, %v) = %q, want %q", c.delta, c.p, got, c.want)
		}
	}
}

func TestWholeChange(t *testing.T) {
	for _, c := range []struct {
		before, after  float64
		change, result string
	}{
		{100, 104.9, "+4.90%", "Same"},
		{100, 105, "+5.00%", "Worse"},
		{100, 95, "-5.00%", "Better"},
		{227, 120, "-47.14%", "Better"},
		{78, 76, "-2.56%", "Same"},
		{0, 3, "?", "Same"},
	} {
		change, result := wholeChange(c.before, c.after)
		if change != c.change || result != c.result {
			t.Errorf("wholeChange(%v, %v) = %q, %q, want %q, %q", c.before, c.after, change, result, c.change, c.result)
		}
	}
}

func TestFormatValue(t *testing.T) {
	for _, c := range []struct {
		unit string
		v    float64
		want string
	}{
		{"sec/op", 0.0412, "41.20 ms"},
		{"sec/op", 2.5e-7, "250.00 ns"},
		{"sec/op", 1.5e-5, "15.00 µs"},
		{"sec/op", 3, "3.00 s"},
		{"B/op", 512, "512 B"},
		{"B/op", 5120, "5.00 KiB"},
		{"B-kept", 3.3554432e+07, "32.00 MiB"},
		{"B", 3 << 30, "3.00 GiB"},
		{"rows/turn", 20210, "20210"},
		{"ms-max-blocked", 212.5, "212.50"},
	} {
		if got := formatValue(c.unit, c.v); got != c.want {
			t.Errorf("formatValue(%q, %v) = %q, want %q", c.unit, c.v, got, c.want)
		}
	}
}

// renderFixture runs the renderer on the fixtures in dir and returns the report.
func renderFixture(t *testing.T, dir string) string {
	t.Helper()
	before, err := readMacro(filepath.Join(dir, "before"))
	if err != nil {
		t.Fatal(err)
	}
	after, err := readMacro(filepath.Join(dir, "after"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "bench.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := parseCSV(f, before.GoMaxProcs)
	if err != nil {
		t.Fatal(err)
	}
	stoppedBefore, err := readStopped(filepath.Join(dir, "before"))
	if err != nil {
		t.Fatal(err)
	}
	stoppedAfter, err := readStopped(filepath.Join(dir, "after"))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := render(&buf, rows, before, after, stoppedBefore, stoppedAfter); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestRenderRows(t *testing.T) {
	out := renderFixture(t, "testdata")
	for _, line := range []string{
		"| Code | bfbab0e + harness | working tree |",
		"| Runs of each benchmark | 10 | 10 |",
		"| agent turn | `BenchmarkTurn20Rounds` | sec/op | 41.20 ms | 10.50 ms | -74.51% | Better |",
		"| agent turn | `BenchmarkTurn20Rounds` | rows/turn | 20210 | 1030 | -94.90% | Better |",
		"| session writes, migration 017 | `BenchmarkAppend/assistant` | sec/op | 8.00 ms | 8.25 ms | +3.13% | Worse |",
		"| session writes, migration 017 | `BenchmarkAppend/tool` | B/op | 5.00 KiB | 5.00 KiB | ~ | Same |",
		"| session writes, migration 017 | `BenchmarkAppend/assistant` | B/op | 2.00 KiB | 2.00 KiB | 0.00% | Same |",
		"| image memory | `BenchmarkImageMemoryKept` | B-kept | 32.00 MiB | 1.14 MiB | -96.42% | Better |",
		"| terminal | `BenchmarkTerminalLargeOutput/capture` | allocs/op | 0 | 0 | ? | Same |",
		"| test suite | Test suite, wall time | s | 227.00 | 120.00 | -47.14% | Better |",
		"| test suite | Test suite, CPU time | s | 78.00 | 76.00 | -2.56% | Same |",
		"| - | Startup of chat | ms | 38.50 | 40.50 | +5.19% | Worse |",
		"| - | Idle memory, max RSS | KiB | 42100 (over the 40 MB limit) | 30100 | -28.50% | Better |",
		"| - | Binary size | B | 32400000 | 32500000 | +0.31% | Same |",
		"- `BenchmarkAppend/assistant` sec/op: +3.13%. Reason: (write the reason here).",
		"- Startup of chat ms: +5.19%. Reason: (write the reason here).",
		"The test suite time includes the new tests and benchmarks of this change.",
		"The command `make bench-report BENCH_PROFILE=host` writes this file.",
		"| Profile | not recorded | not recorded |",
		"| Core limit | no limit | no limit |",
		"| Memory limit | no limit | no limit |",
		"| CPU of the test PC | Test CPU 9000 | Test CPU 9000 |",
		"| Cores of the test PC | 24 | 24 |",
		hostStatement,
	} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("the report has no line %q", line)
		}
	}
}

func TestRenderGolden(t *testing.T) {
	for _, c := range []struct{ dir, golden string }{
		{"testdata", "testdata/BENCHMARKS.golden.md"},
		{"testdata/vps", "testdata/BENCHMARKS.vps.golden.md"},
	} {
		t.Run(filepath.Base(c.golden), func(t *testing.T) {
			out := renderFixture(t, c.dir)
			if *update {
				if err := os.WriteFile(c.golden, []byte(out), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(c.golden)
			if err != nil {
				t.Fatal(err)
			}
			if out != string(want) {
				t.Fatalf("the report differs from %s. Run go test ./scripts/benchreport/ -run TestRenderGolden -update, and check the diff.\n%s", c.golden, out)
			}
		})
	}
}

const vpsStatement2c4g = "**These numbers come from one PC, not from a VPS.** The profile `vps-2c4g` limits each measured run to 2 CPU threads and 4096 MiB of RAM of that PC, with no swap. The CPU model, the disk, and the kernel are the values of that PC. A VPS core is often slower, and other users share it. A VPS disk is often slower too. On a VPS, the operating system uses part of the RAM, so the program gets less than the plan size. The test suite and the binary size ran with no limit. Use these numbers to compare two versions of the code. Do not use them as the speed on a VPS."

const vpsStatement1c512m = "**These numbers come from one PC, not from a VPS.** The profile `vps-1c512m` limits each measured run to 1 CPU thread and 512 MiB of RAM of that PC, with no swap. The CPU model, the disk, and the kernel are the values of that PC. A VPS core is often slower, and other users share it. A VPS disk is often slower too. On a VPS, the operating system uses part of the RAM, so the program gets less than the plan size. The test suite and the binary size ran with no limit. Use these numbers to compare two versions of the code. Do not use them as the speed on a VPS."

const hostStatement = "**These numbers come from one PC with no limit on the cores or the RAM.** They do not show the speed on a VPS. Use them to compare two versions of the code."

func TestReadStopped(t *testing.T) {
	dir := t.TempDir()
	got, err := readStopped(dir)
	if err != nil || got != nil {
		t.Fatalf("readStopped of a folder with no stopped.txt = %v, %v, want nil, nil", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stopped.txt"), []byte("internal/telegram 3\ninternal/app 7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = readStopped(dir)
	want := []stoppedRun{{Pkg: "internal/telegram", Run: 3}, {Pkg: "internal/app", Run: 7}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("readStopped = %v, %v, want %v", got, err, want)
	}
	if err := os.WriteFile(filepath.Join(dir, "stopped.txt"), []byte("internal/app x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readStopped(dir); err == nil || !strings.Contains(err.Error(), "stopped.txt") {
		t.Fatalf("readStopped of a bad line: err = %v, want an error that names stopped.txt", err)
	}
	got, err = readStopped("testdata/vps/before")
	if err != nil || !slices.Equal(got, []stoppedRun{{Pkg: "internal/telegram", Run: 3}}) {
		t.Fatalf("readStopped(testdata/vps/before) = %v, %v", got, err)
	}
	if got, err := readStopped("testdata/vps/after"); err != nil || got != nil {
		t.Fatalf("readStopped(testdata/vps/after) = %v, %v, want nil, nil", got, err)
	}
}

func TestRenderProfile(t *testing.T) {
	for _, c := range []struct {
		name string
		m    macro
		want []string
	}{
		{"vps-2c4g", macro{Profile: "vps-2c4g", ProfileCores: 2, ProfileMemMiB: 4096}, []string{
			"The command `make bench-report BENCH_PROFILE=vps-2c4g` writes this file.",
			"| Profile | vps-2c4g | vps-2c4g |",
			"| Core limit | 2 | 2 |",
			"| Memory limit | 4096 MiB, no swap | 4096 MiB, no swap |",
			vpsStatement2c4g,
		}},
		{"vps-1c512m", macro{Profile: "vps-1c512m", ProfileCores: 1, ProfileMemMiB: 512}, []string{
			"The command `make bench-report BENCH_PROFILE=vps-1c512m` writes this file.",
			"| Core limit | 1 | 1 |",
			"| Memory limit | 512 MiB, no swap | 512 MiB, no swap |",
			vpsStatement1c512m,
		}},
		{"host", macro{Profile: "host"}, []string{
			"The command `make bench-report BENCH_PROFILE=host` writes this file.",
			"| Profile | host | host |",
			"| Core limit | no limit | no limit |",
			"| Memory limit | no limit | no limit |",
			hostStatement,
		}},
		{"not recorded", macro{}, []string{
			"The command `make bench-report BENCH_PROFILE=host` writes this file.",
			"| Profile | not recorded | not recorded |",
			"| Core limit | no limit | no limit |",
			"| Memory limit | no limit | no limit |",
			hostStatement,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := render(&buf, nil, c.m, c.m, nil, nil); err != nil {
				t.Fatal(err)
			}
			out := buf.String()
			for _, line := range c.want {
				if !strings.Contains(out, line+"\n") {
					t.Errorf("the report has no line %q\n%s", line, out)
				}
			}
			// The statement is one paragraph between the table and the note on the runs.
			if !strings.Contains(out, "|\n\n"+c.want[len(c.want)-1]+"\n\nThe two sides ran in turns on one machine.") {
				t.Errorf("the statement is not between the machine table and the note on the runs\n%s", out)
			}
		})
	}
}

func TestRenderVPSFixture(t *testing.T) {
	out := renderFixture(t, "testdata/vps")
	table := `| Item | Before | After |
| --- | --- | --- |
| Profile | vps-2c4g | vps-2c4g |
| Core limit | 2 | 2 |
| Memory limit | 4096 MiB, no swap | 4096 MiB, no swap |
| Code | bfbab0e + harness | working tree |
| Go | go1.26.0 | go1.26.0 |
| CPU of the test PC | Test CPU 9000 | Test CPU 9000 |
| Cores of the test PC | 24 | 24 |
| GOMAXPROCS | 2 | 2 |
| OS and architecture | linux/amd64 | linux/amd64 |
| Kernel | Linux 6.6.87 | Linux 6.6.87 |
| Dashboard page hash | aaa111 | bbb222 |
| Runs of each benchmark | 10 | 10 |
`
	if !strings.Contains(out, table) {
		t.Errorf("the machine table differs, want\n%s\ngot\n%s", table, out)
	}
	for _, line := range []string{
		"The command `make bench-report BENCH_PROFILE=vps-2c4g` writes this file.",
		vpsStatement2c4g,
		"| agent turn | `BenchmarkTurn20Rounds` | sec/op | 82.40 ms | 21.00 ms | -74.51% | Better |",
		"| Telegram stream | `BenchmarkStreamDelta100KB/paced` | sec/op | 67.60 s | 67.50 s | ~ | Same |",
		"| test suite | Test suite, wall time (no limit) | s | 227.00 | 120.00 | -47.14% | Better |",
		"| test suite | Test suite, CPU time (no limit) | s | 78.00 | 76.00 | -2.56% | Same |",
		"| - | Startup of version | ms | — (stopped by the memory limit) | 5.10 | — | — |",
		"| - | Startup of chat | ms | — (stopped by the memory limit) | 120.50 (over the 100 ms limit) | — | — |",
		"| - | Idle memory, max RSS | KiB | — (stopped by the memory limit) | 39000 (the soak failed) | — | — |",
		"| - | Binary size | B | 32400000 | 32500000 | +0.31% | Same |",
		"- Stopped by the memory limit: internal/telegram on the before side, run 3.",
		"No row went up.",
	} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("the report has no line %q", line)
		}
	}
}

// TestWriteVPS checks that write reads the stopped.txt files and gives the same report as the golden file.
func TestWriteVPS(t *testing.T) {
	out := filepath.Join(t.TempDir(), "BENCHMARKS.md")
	if err := write("testdata/vps/bench.csv", "testdata/vps/before", "testdata/vps/after", out); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/BENCHMARKS.vps.golden.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("write gives a report that differs from testdata/BENCHMARKS.vps.golden.md\n%s", got)
	}
}

func TestWholeMarks(t *testing.T) {
	const vps = "vps-2c4g"
	const stopped = "— (stopped by the memory limit)"
	for _, c := range []struct {
		name                          string
		b, a                          macro
		row                           int // 2 startup of version, 3 startup of chat, 4 max RSS
		before, after, change, result string
	}{
		{"startup of version stopped before",
			macro{Profile: vps, StartupOOM: true}, macro{Profile: vps, StartupVersionMS: 5.1},
			2, stopped, "5.10", "—", "—"},
		{"startup of chat stopped before",
			macro{Profile: vps, StartupOOM: true}, macro{Profile: vps, StartupChatMS: 40},
			3, stopped, "40.00", "—", "—"},
		{"startup of chat stopped after",
			macro{Profile: vps, StartupChatMS: 40}, macro{Profile: vps, StartupOOM: true},
			3, "40.00", stopped, "—", "—"},
		{"startup OOM with a value keeps the value",
			macro{Profile: vps, StartupChatMS: 40}, macro{Profile: vps, StartupOOM: true, StartupChatMS: 41},
			3, "40.00", "41.00", "+2.50%", "Same"},
		{"vps startup over 100 ms",
			macro{Profile: vps, StartupChatMS: 90}, macro{Profile: vps, StartupChatMS: 120.5},
			3, "90.00", "120.50 (over the 100 ms limit)", "+33.89%", "Worse"},
		{"vps startup at 100 ms",
			macro{Profile: vps, StartupChatMS: 90}, macro{Profile: vps, StartupChatMS: 100},
			3, "90.00", "100.00", "+11.11%", "Worse"},
		{"host startup over 100 ms",
			macro{Profile: "host", StartupChatMS: 90}, macro{Profile: "host", StartupChatMS: 120.5},
			3, "90.00", "120.50", "+33.89%", "Worse"},
		{"not recorded startup over 100 ms",
			macro{StartupChatMS: 90}, macro{StartupChatMS: 120.5},
			3, "90.00", "120.50", "+33.89%", "Worse"},
		{"soak stopped with RSS 0",
			macro{Profile: vps, SoakOOM: true, SoakFailed: true}, macro{Profile: vps, SoakMaxRSSKiB: 30000},
			4, stopped, "30000", "—", "—"},
		{"soak helper stopped",
			macro{Profile: vps, SoakMaxRSSKiB: 30000}, macro{Profile: vps, SoakOOM: true, SoakFailed: true, SoakMaxRSSKiB: 35000},
			4, "30000", "35000 (a helper was stopped by the memory limit)", "+16.67%", "Worse"},
		{"soak failed over 40 MB",
			macro{SoakMaxRSSKiB: 30000}, macro{SoakFailed: true, SoakMaxRSSKiB: 42100},
			4, "30000", "42100 (over the 40 MB limit)", "+40.33%", "Worse"},
		{"soak failed at 40960 KiB",
			macro{SoakMaxRSSKiB: 40000}, macro{SoakFailed: true, SoakMaxRSSKiB: 40960},
			4, "40000", "40960 (the soak failed)", "+2.40%", "Same"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := wholeRows(c.b, c.a)[c.row]
			if r.before != c.before || r.after != c.after || r.change != c.change || r.result != c.result {
				t.Errorf("row %q = %q, %q, %q, %q, want %q, %q, %q, %q", r.name,
					r.before, r.after, r.change, r.result, c.before, c.after, c.change, c.result)
			}
		})
	}
}

func TestWholeSuiteLabel(t *testing.T) {
	for _, c := range []struct {
		profile   string
		wall, cpu string
	}{
		{"vps-2c4g", "Test suite, wall time (no limit)", "Test suite, CPU time (no limit)"},
		{"vps-1c512m", "Test suite, wall time (no limit)", "Test suite, CPU time (no limit)"},
		{"host", "Test suite, wall time", "Test suite, CPU time"},
		{"", "Test suite, wall time", "Test suite, CPU time"},
	} {
		m := macro{Profile: c.profile}
		rows := wholeRows(m, m)
		if rows[0].name != c.wall || rows[1].name != c.cpu {
			t.Errorf("profile %q: suite labels %q, %q, want %q, %q", c.profile, rows[0].name, rows[1].name, c.wall, c.cpu)
		}
		if rows[2].name != "Startup of version" || rows[3].name != "Startup of chat" {
			t.Errorf("profile %q: the startup labels changed: %q, %q", c.profile, rows[2].name, rows[3].name)
		}
	}
}

// TestStoppedRowHasNoWorseLine checks that a stopped value gives no line in "What went up".
func TestStoppedRowHasNoWorseLine(t *testing.T) {
	b := macro{Profile: "vps-2c4g", StartupOOM: true, SoakOOM: true, SoakFailed: true}
	a := macro{Profile: "vps-2c4g", StartupVersionMS: 5, StartupChatMS: 40, SoakMaxRSSKiB: 30000}
	var buf bytes.Buffer
	if err := render(&buf, nil, b, a, nil, nil); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "No row went up.\n") || strings.Contains(out, "- Startup of") || strings.Contains(out, "- Idle memory") {
		t.Fatalf("a stopped row has a line in What went up\n%s", out)
	}
}

func TestStoppedList(t *testing.T) {
	var buf bytes.Buffer
	before := []stoppedRun{{Pkg: "internal/telegram", Run: 3}, {Pkg: "internal/app", Run: 2}, {Pkg: "internal/telegram", Run: 7}}
	after := []stoppedRun{{Pkg: "internal/app", Run: 4}}
	if err := render(&buf, nil, macro{}, macro{}, before, after); err != nil {
		t.Fatal(err)
	}
	want := "| Area | Benchmark | Metric | Before | After | Change | Result |\n" +
		"| --- | --- | --- | --- | --- | --- | --- |\n" +
		"\n" +
		"- Stopped by the memory limit: internal/telegram on the before side, runs 3, 7.\n" +
		"- Stopped by the memory limit: internal/app on the before side, run 2.\n" +
		"- Stopped by the memory limit: internal/app on the after side, run 4.\n" +
		"\n" +
		"## Whole program\n"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("the stopped-runs list differs, want\n%s\ngot\n%s", want, buf.String())
	}
	buf.Reset()
	if err := render(&buf, nil, macro{}, macro{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "Stopped by the memory limit") {
		t.Fatalf("a report with no stopped run has a stopped-runs list\n%s", buf.String())
	}
}
