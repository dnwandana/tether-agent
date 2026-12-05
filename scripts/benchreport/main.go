// Command benchreport writes docs/BENCHMARKS.md from the CSV of benchstat
// and the two macro.json files.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

const usage = "usage: go run ./scripts/benchreport -csv <file> -before <dir> -after <dir> -out <file>"

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	fs := flag.NewFlagSet("benchreport", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	csvPath := fs.String("csv", "", "CSV of benchstat")
	beforeDir := fs.String("before", "", "folder with the macro.json of the before side")
	afterDir := fs.String("after", "", "folder with the macro.json of the after side")
	out := fs.String("out", "", "report file to write")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *csvPath == "" || *beforeDir == "" || *afterDir == "" || *out == "" {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	if err := write(*csvPath, *beforeDir, *afterDir, *out); err != nil {
		fmt.Fprintf(os.Stderr, "benchreport: %v\n", err)
		return 1
	}
	return 0
}

func write(csvPath, beforeDir, afterDir, out string) error {
	before, err := readMacro(beforeDir)
	if err != nil {
		return err
	}
	after, err := readMacro(afterDir)
	if err != nil {
		return err
	}
	stoppedBefore, err := readStopped(beforeDir)
	if err != nil {
		return err
	}
	stoppedAfter, err := readStopped(afterDir)
	if err != nil {
		return err
	}
	f, err := os.Open(csvPath)
	if err != nil {
		return err
	}
	defer f.Close()
	rows, err := parseCSV(f, before.GoMaxProcs)
	if err != nil {
		return fmt.Errorf("%s: %w", csvPath, err)
	}
	var buf bytes.Buffer
	if err := render(&buf, rows, before, after, stoppedBefore, stoppedAfter); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(out), ".benchreport-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), out)
}
