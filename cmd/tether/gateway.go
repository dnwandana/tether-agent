package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/dashboard"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/gatewaylock"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/setup"
)

// gatewayContext returns the base context of the gateway. Tests replace it to stop the
// gateway without a signal.
var gatewayContext = context.Background

// drainOf returns the maximum time that the gateway waits for the running turns at a stop.
// The turns that still run after it are cancelled.
func drainOf(cfg *config.Config) time.Duration {
	return time.Duration(cfg.Agent.RestartDrainTimeoutS) * time.Second
}

// gatewayUnitPaths replaces the unit files that the boot check reads. Tests set it. Nil
// uses the default unit paths.
var gatewayUnitPaths []string

// shutdownGrace is the maximum time that the gateway waits for the cancelled work at a
// stop. Hermes also waits 5 s after it interrupts the running agents.
const shutdownGrace = 5 * time.Second

// notifySignal is signal.Notify for SIGUSR1, the reload signal of the unit. Tests replace it.
var notifySignal = signal.Notify

// stopStepLimit is the maximum time of the notify step and of the stopping step. Each step
// has its own limit, so it takes no time from the drain.
const stopStepLimit = 5 * time.Second

// turnContextSetter is a channel that runs its turns under a separate context. The Run
// context of such a channel stops only its receive loop, so the running turns can end at a
// stop. SetTurnContext must run before Run.
type turnContextSetter interface {
	SetTurnContext(ctx context.Context)
}

// runGateway runs the gateway role and returns the exit code.
func runGateway(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("gateway", flag.ContinueOnError)
	dataFlag := fl.String("data-dir", "", "data folder (default: TETHER_HOME, then ~/.tether)")
	logStderr := fl.Bool("log-stderr", false, "write the logs to stderr instead of the log file")
	logLevel := fl.String("log-level", "", "log level: debug, info, warn, or error (default: log.level)")
	rest, code, ok := parseCommand(fl, args, stdout, stderr)
	if !ok {
		return code
	}
	if len(rest) > 0 {
		return usageError(stderr, "gateway", "unexpected argument: "+rest[0])
	}
	dir := dataDir(*dataFlag)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(stderr, "gateway: cannot make the data folder: %v\n", err)
		return 1
	}
	release, err := gatewaylock.Acquire(filepath.Join(dir, "gateway.lock"))
	if err != nil {
		fmt.Fprintf(stderr, "gateway: %v\n", err)
		return 1
	}
	defer release()
	ctx, stop := notifyContext(gatewayContext(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// SIGUSR1 restarts the gateway. Keep the handler until the return: the default action
	// of SIGUSR1 ends the process at once.
	reload := make(chan os.Signal, 1)
	notifySignal(reload, syscall.SIGUSR1)
	defer signal.Stop(reload)
	ring := obs.NewRing(2000)
	// Only the gateway role builds the cron scheduler and polls Telegram.
	a, err := app.New(ctx, app.Options{DataDir: dir, LogStderr: *logStderr, LogLevel: *logLevel, LogWriter: stderr,
		LogRing: ring, Role: app.RoleGateway, TelegramBaseURL: telegramBaseURL, Version: version})
	if err != nil {
		fmt.Fprintf(stderr, "gateway: %v\n", err)
		return 1
	}
	defer a.Close()
	log := a.Log
	// One doctor serves the dashboard and /doctor, so the limit of one run a minute covers
	// both.
	doc := gatewayDoctor(a, dir)
	a.Doctor = chatDoctor(doc)
	if a.Cfg.Telegram.Enabled {
		// AddTelegram also gives the cron deliverer its send function and the home channel.
		if _, err := a.AddTelegram(ctx); err != nil {
			log.Error("gateway: the Telegram channel cannot start", "err", err.Error())
			fmt.Fprintf(stderr, "gateway: %v\n", err)
			return 1
		}
	} else {
		log.Info("telegram is disabled, so a cron job cannot deliver to a chat", "setting", "telegram.enabled")
	}
	// The dashboard comes after Telegram, so its sign-in cards also go to Telegram, and
	// before BootNotice and Housekeeping, so resumed turns find the channel. A bad value
	// or an error never stops the gateway.
	if a.Cfg.Dashboard.Enabled {
		if ch, err := a.AddDashboard(ctx, dashboardFuncs(a, dir, doc)); err != nil {
			fmt.Fprintf(stderr, "gateway: %v\n", err)
		} else {
			ch.AddRoutes(dashboard.NewLogsAPI(ring, ch.Hub()))
			notice := dashboardNotice(a.Cfg.Dashboard)
			fmt.Fprint(stderr, notice)
			log.Warn(strings.TrimRight(notice, "\n"))
		}
	}
	warnOldUnit(log, a.Cfg)
	if geteuid() == 0 {
		log.Warn(gatewayRootWarning)
	}
	if addr := os.Getenv("TETHER_PPROF"); addr != "" {
		srv, err := startPprof(addr)
		if err != nil {
			fmt.Fprintf(stderr, "gateway: %v\n", err)
			return 1
		}
		defer srv.Close()
		log.Info("pprof started", "addr", addr)
	}

	// recvCtx stops the receive loops of the channels. workCtx stops the turns, the
	// background delegations, the cron scheduler, and the other background work. The two
	// contexts do not end with ctx: the stop below ends them in order.
	base := context.WithoutCancel(ctx)
	recvCtx, stopRecv := context.WithCancel(base)
	defer stopRecv()
	workCtx, stopWork := context.WithCancel(base)
	defer stopWork()
	if a.Batches != nil {
		a.Batches.Ctx = workCtx
	}
	a.Agent.Background = workCtx
	// The restart line goes out before the replies of the resumed turns.
	// A gateway of the new release ends the probation of an update. The time counts from
	// the start of the process.
	a.StartProbation(workCtx, version)
	// Read the clean-stop record before Housekeeping writes the first heartbeat.
	a.CheckUncleanStop(workCtx)
	a.BootNotice(workCtx, version)
	a.Housekeeping(workCtx)
	a.Prices.Start(workCtx)
	gw := a.Gateway()
	var channels sync.WaitGroup
	for name, ch := range gw.Channels {
		if s, ok := ch.(turnContextSetter); ok {
			s.SetTurnContext(workCtx)
		}
		channels.Add(1)
		go func() {
			defer channels.Done()
			if err := ch.Run(recvCtx, gw); err != nil && recvCtx.Err() == nil {
				log.Error("gateway: the channel stopped", "channel", name, "err", err.Error())
			}
		}()
	}
	channelsDone := make(chan struct{})
	go func() {
		channels.Wait()
		close(channelsDone)
	}()
	schedDone := make(chan struct{})
	go func() {
		defer close(schedDone)
		a.Sched.Start(workCtx)
	}()
	log.Info("gateway started", "pid", os.Getpid(), "channels", len(gw.Channels))

	// reason is the stop reason: "signal", "reload", or "restart". skipKey is the key that
	// sent /restart. Its command reply already tells the chat, so it gets no stop notice.
	var reason, skipKey string
	select {
	case <-ctx.Done():
		reason = "signal"
	case <-reload:
		reason = "reload"
	case req := <-a.Restarts():
		reason, skipKey = req.Reason, req.Key
	}
	// From now on, a /restart starts no new stop, and a SIGUSR1 has no effect.
	a.MarkStopping()
	// Restore the default signal action now, so that a second Ctrl-C ends the process.
	stop()
	drain := drainOf(a.Cfg)
	log.Info("gateway stopping", "reason", reason, "busy_keys", len(gw.BusyKeys()), "drain", drain.String())
	waits := []stopWait{
		{name: "channels", wait: waitChan(channelsDone)},
		{name: "cron", wait: waitChan(schedDone)},
		{name: "background reviews", wait: a.Agent.WaitReviews},
		{name: "checkpoint snapshots", wait: a.Agent.WaitCheckpointEnds},
	}
	if a.Batches != nil {
		waits = append(waits, stopWait{name: "background delegations", wait: a.Batches.Wait})
	}
	if a.Dashboard != nil {
		// The SSE streams end with workCtx. Shutdown then closes the server before a.Close
		// closes the database.
		waits = append(waits, dashboardStopWait(base, a.Dashboard))
	}
	gatewayStop{
		drain: drain,
		grace: shutdownGrace,
		begin: func() {
			gw.StopStarted()
			if err := app.WriteAliveAt(base, a.DB); err != nil {
				a.Log.Warn("gateway: cannot save the heartbeat", "err", err.Error())
			}
		},
		stopReceive: stopRecv,
		notify: func() {
			nctx, cancel := context.WithTimeout(base, stopStepLimit)
			defer cancel()
			gw.NotifyStopping(nctx, gateway.StopNotice(reason, drain), skipKey)
		},
		stopping: func() {
			sctx, cancel := context.WithTimeout(base, stopStepLimit)
			defer cancel()
			gw.BeginStopping(sctx)
		},
		waitTurns: gw.Wait,
		stopWork:  stopWork,
		waits:     waits,
		progress: func(elapsed time.Duration) {
			if a.Dashboard == nil {
				return
			}
			goalsN := 0
			if a.Goals != nil {
				if act, err := a.Goals.Active(base); err == nil {
					goalsN = len(act)
				}
			}
			a.Dashboard.PublishRestart(dashboard.RestartProgress{Reason: "stopping",
				ElapsedS: int(elapsed / time.Second), DrainS: int(drain / time.Second),
				Turns: len(gw.BusyKeys()), Goals: goalsN})
		},
		log: log,
	}.run()
	// A clean stop of the new release also ends the probation.
	a.EndProbation(version)
	// The deferred a.Close closes the database after this write.
	a.WriteCleanStop(base)
	// The deferred a.Close closes MCP, Chrome, and the database last.
	log.Info("gateway stopped")
	return restartExitCode(reason, os.Getenv)
}

// gatewayRootWarning is the start warning of a gateway that runs as root.
const gatewayRootWarning = `gateway runs as root: each command of the agent runs as root too. See "Host execution" in docs/SECURITY.md.`

// warnOldUnit logs one warning when the gateway runs under systemd with a unit file that
// is too old for the restart. It does nothing outside systemd or when no unit file exists.
func warnOldUnit(log *slog.Logger, cfg *config.Config) {
	if os.Getenv("INVOCATION_ID") == "" {
		return
	}
	path, text, ok := setup.FindUnit(gatewayUnitPaths)
	if !ok {
		return
	}
	problems := setup.UnitProblems(text, cfg.Agent.RestartDrainTimeoutS)
	if len(problems) == 0 {
		return
	}
	system := strings.HasPrefix(path, "/etc/systemd/system/")
	log.Warn("gateway: the systemd unit is old", "path", path,
		"problems", strings.Join(problems, " "), "next", setup.UnitNext(system))
}

// gatewayStop holds the steps of a gateway stop.
type gatewayStop struct {
	// drain is the maximum time for the running turns. grace is the maximum time for the
	// cancelled work.
	drain, grace time.Duration
	// begin marks the start of the stop, before the receive loops stop. A nil field is skipped.
	begin func()
	// stopReceive stops the receive loops of the channels.
	stopReceive func()
	// notify tells the busy chats that the gateway stops. A nil field is skipped.
	notify func()
	// stopping runs after the drain, also when all turns ended. Then no new turn starts.
	// A nil field is skipped.
	stopping func()
	// waitTurns waits for the running turns and for the messages that the channels still
	// prepare. It returns false at the timeout.
	waitTurns func(timeout time.Duration) bool
	// stopWork cancels the turns, the background work, and the cron scheduler.
	stopWork func()
	// waits are the parts that end after stopWork.
	waits []stopWait
	// progress reports the drain progress with the time since the drain started. It runs
	// at each progressEvery while waitTurns waits, and never after the drain. A nil field
	// is skipped.
	progress func(elapsed time.Duration)
	// progressEvery is the interval of progress. 0 uses restartProgressEvery.
	progressEvery time.Duration
	log           *slog.Logger
}

// restartProgressEvery is the interval of the drain progress of a stop.
const restartProgressEvery = 2 * time.Second

// stopWait is one part that a gateway stop waits for.
type stopWait struct {
	name string
	// wait returns false at the timeout.
	wait func(timeout time.Duration) bool
}

// run stops the gateway in the order of Hermes. First, the channels stop to receive
// messages. Then the running turns and the messages that the channels still prepare get
// the drain time to end. Then the stopping step makes the gateway refuse new work, the
// remaining work is cancelled, and each part gets the rest of the grace time.
func (s gatewayStop) run() {
	if s.begin != nil {
		s.begin()
	}
	s.stopReceive()
	if s.notify != nil {
		s.notify()
	}
	start := time.Now()
	stopProgress := s.startProgress(start)
	drained := s.waitTurns(s.drain)
	stopProgress()
	if drained {
		s.log.Info("gateway: all turns ended", "wait", time.Since(start).Round(time.Millisecond).String())
	} else {
		s.log.Warn("gateway: some turns did not end in time, so the gateway cancels them", "wait", s.drain.String())
	}
	// A message that a channel submits after the drain must not start a turn that
	// stopWork then cancels at once. So the stopping step runs in both cases.
	if s.stopping != nil {
		s.stopping()
	}
	s.stopWork()
	end := time.Now().Add(s.grace)
	for _, w := range s.waits {
		if !w.wait(max(time.Until(end), 0)) {
			s.log.Warn("gateway: a part did not stop in time after the cancel", "part", w.name, "wait", s.grace.String())
		}
	}
}

// startProgress starts the goroutine that calls progress during the drain. The returned
// function stops it and waits until it exits, so no call comes after it returns.
func (s gatewayStop) startProgress(start time.Time) (stop func()) {
	if s.progress == nil {
		return func() {}
	}
	every := s.progressEvery
	if every <= 0 {
		every = restartProgressEvery
	}
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				s.progress(time.Since(start))
			}
		}
	}()
	return func() {
		close(done)
		<-exited
	}
}

// waitChan returns a wait function that waits until done is closed.
func waitChan(done <-chan struct{}) func(time.Duration) bool {
	return func(timeout time.Duration) bool {
		select {
		case <-done:
			return true
		default:
		}
		t := time.NewTimer(timeout)
		defer t.Stop()
		select {
		case <-done:
			return true
		case <-t.C:
			return false
		}
	}
}

// dashboardNotice returns the start notice of the dashboard. It adds the plain HTTP part
// when the server uses plain HTTP, the listen host is not a loopback name or address,
// and public_url is empty.
func dashboardNotice(c config.DashboardConfig) string {
	origin := c.Origin()
	out := "⚠ dashboard: on at " + origin + "\n" +
		"  A signed-in device can chat, approve commands, and change settings as the owner.\n" +
		"  Sign in: open the address and tap \"Request access\", or run\n" +
		"  tether dashboard link in a terminal on this host.\n"
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil {
		host = c.Listen
	}
	loopback := host == "localhost"
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.IsLoopback() {
		loopback = true
	}
	if !c.TLS() && !loopback && c.PublicURL == "" {
		out += "⚠ dashboard: plain HTTP on " + c.Listen + ".\n" +
			"  Limit access with a VPN or a firewall. Voice notes, Copy, and notifications need HTTPS:\n" +
			"  set dashboard.tls_cert and dashboard.tls_key, or put a TLS proxy in front and set\n" +
			"  dashboard.public_url.\n"
	}
	return out
}

// dashboardStopWait returns the stop part that shuts down the dashboard server. The
// server stops when Shutdown returns or the timeout ends.
func dashboardStopWait(base context.Context, srv interface {
	Shutdown(ctx context.Context) error
}) stopWait {
	return stopWait{name: "dashboard", wait: func(timeout time.Duration) bool {
		ctx, cancel := context.WithTimeout(base, timeout)
		defer cancel()
		return srv.Shutdown(ctx) == nil
	}}
}

// startPprof serves net/http/pprof on addr. The host of addr must be a loopback address,
// because the profiles show the memory of the process.
func startPprof(addr string) (*http.Server, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("TETHER_PPROF %q is not a host:port address: %w", addr, err)
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("TETHER_PPROF %q must be a loopback address, for example 127.0.0.1:6060", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("TETHER_PPROF: cannot listen on %s: %w", addr, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return srv, nil
}
