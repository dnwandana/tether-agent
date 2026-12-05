package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"syscall"

	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/gateway"
)

// runChat starts the interactive CLI chat and returns the exit code. The logs go to
// <data dir>/logs/tether.log, and never to the terminal unless --log-stderr is given.
func runChat(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("chat", flag.ContinueOnError)
	dataFlag := fl.String("data-dir", "", "data folder (default: TETHER_HOME, then ~/.tether)")
	logStderr := fl.Bool("log-stderr", false, "write the logs to stderr instead of the log file")
	logLevel := fl.String("log-level", "", "log level: debug, info, warn, or error (default: log.level)")
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) > 0 {
		return usageError(stderr, "chat", "unexpected argument: "+rest[0])
	}
	dir := dataDir(*dataFlag)
	// Ctrl-C does not end the chat here: the CLI handles it. During a turn it stops the
	// turn, and at the prompt it ends the chat. SIGTERM and SIGHUP end the chat.
	ctx, stop := notifyContext(context.Background(), chatSignals()...)
	defer stop()
	a, err := app.New(ctx, app.Options{DataDir: dir, LogStderr: *logStderr, LogLevel: *logLevel, LogWriter: stderr,
		Version: version})
	if err != nil {
		fmt.Fprintf(stderr, "chat: %v\n", err)
		return 1
	}
	defer a.Close()
	a.Prices.Start(ctx)
	cli := &gateway.CLI{
		In:          stdin,
		Out:         stdout,
		Store:       a.Store,
		Key:         "cli:" + osUserName(),
		Log:         a.Log,
		HistoryFile: filepath.Join(dir, ".history"),
		Deps:        a.Deps(),
	}
	// A process exit wakes a goal of the chat through the waker of the CLI.
	a.AttachCLI(cli)
	if err := cli.Run(ctx); err != nil {
		a.Log.Error("chat failed", "err", err.Error())
		fmt.Fprintf(stderr, "chat: %v\n", err)
		return 1
	}
	return 0
}

// chatSignals returns the signals that end tether chat. SIGHUP comes when the terminal
// closes, for example at an SSH drop. The normal stop then runs App.Close, which stops the
// coding agents. Under nohup, SIGHUP is ignored, and it stays out of the list:
// signal.Notify turns off the ignore. Ctrl-C is not in the list, because the CLI handles it.
func chatSignals() []os.Signal {
	sigs := []os.Signal{syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	return sigs
}

// osUserName returns the name of the OS user for the CLI session key. It falls back to
// $USER, then to "user".
func osUserName() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if name := os.Getenv("USER"); name != "" {
		return name
	}
	return "user"
}
