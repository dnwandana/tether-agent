// Package gateway connects the channels (the CLI and Telegram) to the agent runs.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"github.com/ergochat/readline"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// CLI is the interactive chat on the terminal.
type CLI struct {
	In  io.Reader
	Out io.Writer
	// Key is the session key, cli:<os user name>.
	Key string
	Log *slog.Logger
	// HistoryFile keeps the readline history. Empty means no saved history.
	HistoryFile string
	// Deps holds the dependencies of the chat. It is required. With Deps.Agent set, each
	// line runs an agent turn with tools.
	Deps *Deps
	// Turn runs one user message, writes the answer to out, and returns the result of the
	// turn. Nil uses AgentTurn, which needs Deps.Agent.
	Turn func(ctx context.Context, sess *sessions.Session, text string, out io.Writer) (agent.TurnResult, error)
	// Interrupts receives one value for each Ctrl-C. Nil listens for SIGINT of the process.
	Interrupts <-chan os.Signal
	// LimitTimer calls fire after d and returns the stop of the timer. Nil uses
	// time.AfterFunc.
	LimitTimer func(d time.Duration, fire func()) (stop func())

	stopMu sync.Mutex
	// stopTurn stops the running turn. It is nil when no turn runs.
	stopTurn func()
	// stopPending is true after a Ctrl-C that came between two turns of a wake loop. The
	// next turn or step of the loop does not run, so the loop stops. stopMu guards it.
	stopPending bool

	wakeOnce sync.Once
	waker    *GoalWaker
	// wakes gives the continuations of the waker to the REPL loop. It holds one wake.
	wakes chan goals.Continuation
	// slashText is the slash text of the skill command that runs now. AgentTurn marks the
	// turn with this text as a slash command, and then clears the field.
	slashText string

	// wait is the wait after a usage limit, or nil. waitGen is the number of its newest
	// timer. The REPL goroutine owns both.
	wait    *cliWait
	waitGen int
	// limitWakes gives the number of a timer to the REPL loop. It holds one value.
	limitWakes chan int
	// run marks the next turn as a continuation after a usage limit, and force makes the
	// next turn also try the entries in a skip. AgentTurn reads and clears both.
	run   *limitRun
	force bool
	// turnRun is run for the turn that runs now. runTurn reads it after the turn.
	turnRun *limitRun
	// goalOutside holds the outside facts of the goal, for the next goal
	// turn. turnLoop reads and clears it.
	goalOutside tools.OutsideFacts
}

// refresher is a lineReader that can show its prompt again, for example readline.
type refresher interface {
	Refresh()
}

// lineReader gives one input line for each call and io.EOF at the end.
type lineReader interface {
	ReadLine() (string, error)
	Close() error
}

// secretReader is a lineReader with a masked read that writes no history line.
type secretReader interface {
	ReadSecret(prompt string) (string, error)
}

// promptSetter is a lineReader that shows a prompt, for example readline.
type promptSetter interface {
	SetPrompt(prompt string)
}

// replPrompt is the readline prompt of the REPL.
const replPrompt = "> "

// errInterrupted is the result of a read that a Ctrl-C ended.
var errInterrupted = errors.New("interrupted")

// StoppedReply is the line that the CLI prints after Ctrl-C stops a turn.
const StoppedReply = "⚡ Stopped. You can continue this session."

// cliInterruptReason is the paused reason of a goal after Ctrl-C stops a turn or a step.
// Hermes uses "user-interrupted (Ctrl+C)".
const cliInterruptReason = "interrupted by Ctrl-C"

// goalInterruptedLine is the Hermes line after Ctrl-C pauses a goal.
const goalInterruptedLine = "⏸ Goal paused — turn was interrupted. Use /goal resume to continue, or /goal clear to stop."

// cliTurnFunc is the type of CLI.Turn.
type cliTurnFunc = func(context.Context, *sessions.Session, string, io.Writer) (agent.TurnResult, error)

// Run reads lines until /exit, /quit, EOF, or Ctrl-C at the prompt. A slash command runs at once.
// Each other line runs one turn. Ctrl-C during a turn stops the turn and pauses an active
// goal. After each turn, the goal step runs, and a continuation runs at once. A turn error
// prints one "error: ..." line, and the loop continues. After a usage limit, the chat waits
// and continues the task at the prompt. The wait ends when the chat closes.
func (c *CLI) Run(ctx context.Context) error {
	store := c.Deps.Store
	sess, err := store.ActiveOrCreate(ctx, c.Key, sessions.Session{Source: "cli", Kind: "chat"})
	if err != nil {
		return err
	}
	// A crash or a SIGHUP can leave a goal of the CLI active. No turn runs it now.
	if c.pauseChatEnded(ctx, sess) {
		if st, ok, err := c.Deps.Goals.Load(ctx, sess.ID); err == nil && ok {
			fmt.Fprintln(c.Out, goals.StatusLine(st, time.Now()))
		}
	}
	c.printModeLine(ctx, sess)
	// A command can change the session, so the exit reads sess when it runs.
	defer func() {
		if c.pauseChatEnded(ctx, sess) {
			fmt.Fprintln(c.Out, GoalPausedLine)
		}
	}()
	lr, err := c.newLineReader()
	if err != nil {
		return err
	}
	defer lr.Close()
	ints := c.Interrupts
	if ints == nil {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt)
		defer signal.Stop(ch)
		ints = ch
	}
	feed := newLineFeed(lr, c.interruptWake)
	defer feed.close()
	c.limitWakes = make(chan int, 1)
	feed.limits, feed.current = c.limitWakes, c.limitCurrent
	defer func() {
		if c.endLimit() {
			fmt.Fprintln(c.Out, limitwait.TextChatClosed)
		}
	}()
	if ask := c.Deps.CLIAsk; ask != nil {
		defer ask.attach(c.Out, c.askReader(lr, feed), c.secretReader(lr, feed))()
	}
	turn := c.Turn
	switch {
	case turn != nil:
	case c.Deps != nil && c.Deps.Agent != nil:
		turn = c.AgentTurn
	default:
		return errors.New("cli: no agent is set: set Deps.Agent or Turn")
	}
	if c.Deps.Goals != nil {
		defer c.GoalWaker().Stop()
	}
	wakes := c.wakeChan()
	for ctx.Err() == nil {
		line, wake, err := feed.next(ctx, ints, wakes)
		if errors.Is(err, io.EOF) || errors.Is(err, readline.ErrInterrupt) || errors.Is(err, errInterrupted) {
			return nil
		}
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, errLimitWake) {
			c.runLimitWake(ctx, turn, sess, c.waitGen, ints, lr, feed)
			continue
		}
		if err != nil {
			return fmt.Errorf("cli: cannot read the input: %w", err)
		}
		if wake != nil {
			c.runWake(ctx, turn, sess, *wake, ints, lr, feed)
			continue
		}
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		if text == "/exit" || text == "/quit" {
			return nil
		}
		if name, args, ok := IsCommand(text); ok {
			sess, err = c.command(ctx, sess, name, args, text, feed, ints, turn)
			if err != nil {
				return err
			}
			continue
		}
		c.turnLoop(ctx, turn, sess, text, "", false, ints)
	}
	return nil
}

// GoalWaker returns the waker of the CLI process. Its Fire gives the continuation to the
// REPL loop, which runs it at the prompt. Fire also works before Run starts.
func (c *CLI) GoalWaker() *GoalWaker {
	c.wakeOnce.Do(func() {
		c.wakes = make(chan goals.Continuation, 1)
		c.waker = &GoalWaker{Goals: c.Deps.Goals, Log: c.logger(), Fire: c.fireWake}
	})
	return c.waker
}

// fireWake gives gc to the REPL loop with no wait. A wake that already waits runs the goal,
// so a second wake returns an error, and the waker keeps the barrier.
func (c *CLI) fireWake(_ context.Context, _, _ string, gc goals.Continuation) error {
	select {
	case c.wakes <- gc:
		return nil
	default:
		return errors.New("cli: a goal wake already waits")
	}
}

// wakeChan returns the channel of the goal wakes, or nil when the goals are off.
func (c *CLI) wakeChan() <-chan goals.Continuation {
	if c.Deps.Goals == nil {
		return nil
	}
	c.GoalWaker()
	return c.wakes
}

// runWake runs the continuation of a wake at the prompt. It drops a wake for another
// session or for an old epoch of the goal.
func (c *CLI) runWake(ctx context.Context, turn cliTurnFunc, sess *sessions.Session, wake goals.Continuation,
	ints <-chan os.Signal, lr lineReader, feed *lineFeed) {
	if wake.SessionID != sess.ID || !c.Deps.Goals.IsCurrent(wake.SessionID, wake.Epoch) {
		c.logger().Debug("goal wake dropped", "session", wake.SessionID, "epoch", wake.Epoch)
		return
	}
	// A turn that ran while the wake waited can have added facts to the goal.
	if f := activeGoalOutside(ctx, c.Deps, sess, c.logger()); len(f.Sources) > 0 {
		wake.Outside = f
	}
	c.wakeTurn(lr, feed, func() {
		c.run, c.goalOutside = goalRun(wake), wake.Outside
		c.turnLoop(ctx, turn, sess, wake.Text, cliGoalLine(wake), true, ints)
	})
}

// wakeTurn runs the turns of f while the prompt shows.
func (c *CLI) wakeTurn(lr lineReader, feed *lineFeed, f func()) {
	// The prompt shows, so the output starts on a new line.
	fmt.Fprintln(c.Out)
	// The read of the prompt goes on during the turns, so Ctrl-C comes through the feed.
	feed.inTurn.Store(true)
	f()
	feed.inTurn.Store(false)
	// A Ctrl-C after the last step of the loop must not stop a later turn.
	c.stopMu.Lock()
	c.stopPending = false
	c.stopMu.Unlock()
	if r, ok := lr.(refresher); ok {
		r.Refresh()
	}
}

// interruptible runs f with a context that a Ctrl-C or interruptTurn cancels. It returns
// after f returns. stopped is true when the user stopped f and ctx did not end. After a
// Ctrl-C between two turns of a wake loop, f does not run and stopped is true.
func (c *CLI) interruptible(ctx context.Context, ints <-chan os.Signal, f func(ctx context.Context)) (stopped bool) {
	fctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	result := make(chan bool, 1)
	stopReq := make(chan struct{}, 1)
	pending := c.armStopTurn(func() {
		select {
		case stopReq <- struct{}{}:
		default:
		}
	})
	defer c.setStopTurn(nil)
	if pending {
		return ctx.Err() == nil
	}
	go func() {
		select {
		case <-ints:
		case <-stopReq:
		case <-done:
			result <- false
			return
		}
		cancel()
		result <- true
	}()
	f(fctx)
	close(done)
	return <-result && ctx.Err() == nil
}

// runTurn runs one turn. A Ctrl-C during the turn cancels the context of the turn. It prints
// no error for a turn that handledLimit reports.
func (c *CLI) runTurn(ctx context.Context, turn cliTurnFunc, sess *sessions.Session, text string,
	ints <-chan os.Signal) (res agent.TurnResult, stopped bool, err error) {
	stopped = c.interruptible(ctx, ints, func(tctx context.Context) {
		res, err = turn(tctx, sess, text, c.Out)
	})
	if stopped {
		c.logger().Info("turn stopped by the user", "session", sess.ID)
		fmt.Fprintln(c.Out, StoppedReply)
		return res, true, err
	}
	if err != nil && ctx.Err() == nil {
		c.logger().Error("turn failed", "session", sess.ID, "err", err.Error())
		if !c.handledLimit(res, err) {
			if text, ok := agent.LimitReply(err, nowFunc(), false); ok {
				if _, noCredit := provider.NoCreditOf(err); noCredit {
					text = StripMarkdown(text)
				}
				fmt.Fprintln(c.Out, text)
			} else {
				fmt.Fprintf(c.Out, "error: %s\n", termSafe(err.Error()))
			}
		}
	}
	return res, false, err
}

// cliGoalLine returns the dim line that the CLI prints before the goal turn of gc, or ""
// for no line. A continuation after a judge verdict uses the Hermes CLI text. A start after a
// limit wait has no line here, because its line comes at the first good stream event.
func cliGoalLine(gc goals.Continuation) string {
	switch gc.LineKind {
	case "", goals.LineLimit:
		return ""
	case goals.LineContinue:
		return fmt.Sprintf("↻ Continuing toward goal (%d/%d): %s", gc.Used, gc.Max, gc.Reason)
	}
	return gc.StatusLine()
}

// turnLoop runs one turn, the goal step, and then the limit wait of the chat. A continuation
// of the step runs at once as the next turn, with no read of input. The loop ends when the
// step gives no continuation. goal is true when the first turn is a goal turn. Ctrl-C during a
// turn or during the step pauses an active goal.
func (c *CLI) turnLoop(ctx context.Context, turn cliTurnFunc, sess *sessions.Session, text, goalLine string,
	goal bool, ints <-chan os.Signal) {
	// Only the first turn can be the continuation of a limit wait.
	run, outside := c.run, c.goalOutside
	for first := true; ; first = false {
		if goalLine != "" {
			_, _ = io.WriteString(c.Out, ansiDim+termSafe(goalLine)+ansiReset+"\n")
		}
		c.run, c.turnRun, c.goalOutside = run, run, outside
		// A message during a wait also tries the entries in a skip.
		c.force = false
		if first && run == nil && !goal && c.Deps.limitWaitMax() > 0 {
			_, goalWaits := c.goalWait(ctx, sess.ID)
			c.force = c.wait != nil || goalWaits
		}
		res, stopped, err := c.runTurn(ctx, turn, sess, text, ints)
		c.run, c.turnRun, c.force = nil, nil, false
		c.goalOutside = tools.OutsideFacts{}
		d := c.Deps
		if d.Goals != nil && (stopped || ctx.Err() != nil) {
			// No step runs, so the goal gets the outside facts of the turn here.
			d.Goals.KeepOutside(ctx, sess.ID, res.Outside)
		}
		if ctx.Err() != nil {
			// At the end of ctx, the exit of Run pauses the goal.
			return
		}
		if stopped {
			// No step runs after a stopped turn.
			if d.Goals != nil {
				c.pauseInterrupted(ctx, sess)
			}
			return
		}
		var step goals.StepResult
		if d.Goals != nil {
			out := goals.TurnOutcome{Key: c.Key, Session: sess, Final: res.Final, Err: err,
				Streamed: res.Streamed, Outside: res.Outside}
			// interruptible waits for the step to return, so the pause below is the last write.
			if c.interruptible(ctx, ints, func(sctx context.Context) { step = d.Goals.AfterTurn(sctx, out) }) {
				c.logger().Info("goal step stopped by the user", "session", sess.ID)
				fmt.Fprintln(c.Out, StoppedReply)
				c.pauseInterrupted(ctx, sess)
				return
			}
			if ctx.Err() != nil {
				return
			}
			for _, n := range step.Notices {
				fmt.Fprintln(c.Out, StripMarkdown(FormatNotice(n).Text))
				if n.Kind == goals.NoticeParkedLimit {
					c.printLimit(limitwait.HintCLIGoal)
				}
			}
			c.afterStep(ctx, sess, step)
		}
		c.limitAfter(ctx, sess, run, goal, res, err, step)
		if step.Continuation == nil {
			return
		}
		run, goal = nil, true
		outside = step.Continuation.Outside
		text, goalLine = step.Continuation.Text, cliGoalLine(*step.Continuation)
	}
}

// afterStep handles the parts of a step result that wait: a parked goal and a retry.
// The timers fire through the waker of the CLI.
func (c *CLI) afterStep(ctx context.Context, sess *sessions.Session, res goals.StepResult) {
	armAfterStep(ctx, *c.Deps, c.GoalWaker(), c.Key, sess.ID, res, c.logger())
}

// pauseInterrupted pauses an active goal of sess after Ctrl-C stopped a turn or a step,
// and prints the Hermes line. The context of the step can be cancelled, so the pause does
// not use its cancel.
func (c *CLI) pauseInterrupted(ctx context.Context, sess *sessions.Session) {
	paused, err := pauseGoal(context.WithoutCancel(ctx), c.Deps, sess.ID, cliInterruptReason)
	if err != nil {
		c.logger().Error("cannot pause the goal after Ctrl-C", "session", sess.ID, "err", err.Error())
		return
	}
	if paused {
		fmt.Fprintln(c.Out, goalInterruptedLine)
	}
}

// pauseStopped pauses an active goal of sess for /stop and /stop keep. It returns true when
// it paused a goal. A failure is logged, and the command goes on.
func (c *CLI) pauseStopped(ctx context.Context, sess *sessions.Session) bool {
	return pauseForStop(ctx, *c.Deps, sess.ID, c.logger())
}

// pauseChatEnded pauses an active goal of sess, because no chat runs its turns. It
// returns true when it paused a goal.
func (c *CLI) pauseChatEnded(ctx context.Context, sess *sessions.Session) bool {
	d := c.Deps
	if d.Goals == nil || sess == nil {
		return false
	}
	paused, err := pauseGoal(context.WithoutCancel(ctx), d, sess.ID, ReasonChatEnded)
	if err != nil {
		c.logger().Error("cannot pause the goal at the end of the chat", "session", sess.ID, "err", err.Error())
		return false
	}
	return paused
}

func (c *CLI) setStopTurn(f func()) {
	c.stopMu.Lock()
	c.stopTurn = f
	c.stopMu.Unlock()
}

// armStopTurn sets f as the stop of the turn that starts. It returns true when a Ctrl-C
// came before the turn, and then the turn must not run.
func (c *CLI) armStopTurn(f func()) (pending bool) {
	c.stopMu.Lock()
	defer c.stopMu.Unlock()
	c.stopTurn = f
	pending = c.stopPending
	c.stopPending = false
	return pending
}

// interruptTurn stops the running turn, the same as Ctrl-C. It returns false when no turn runs.
func (c *CLI) interruptTurn() bool {
	c.stopMu.Lock()
	f := c.stopTurn
	c.stopMu.Unlock()
	if f == nil {
		return false
	}
	f()
	return true
}

// interruptWake gets a readline Ctrl-C during a wake loop. It stops the running turn. When
// no turn runs, the loop is between two turns, so the next turn or step of the loop does
// not run. It always returns true, because the Ctrl-C must not end the chat.
func (c *CLI) interruptWake() bool {
	c.stopMu.Lock()
	f := c.stopTurn
	if f == nil {
		c.stopPending = true
	}
	c.stopMu.Unlock()
	if f != nil {
		f()
	}
	return true
}

// askReader returns the line reader of CLIAsk. It reads through the line feed of the
// REPL with prompt. Ctrl-C at a readline question stops the turn, the same as Ctrl-C
// during the turn.
func (c *CLI) askReader(lr lineReader, feed *lineFeed) func(ctx context.Context, prompt string) (string, error) {
	_, shows := lr.(promptSetter)
	return func(ctx context.Context, prompt string) (string, error) {
		if !shows {
			_, _ = io.WriteString(c.Out, prompt)
		}
		line, err := feed.nextPrompt(ctx, nil, prompt)
		if errors.Is(err, readline.ErrInterrupt) && c.interruptTurn() {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return line, err
	}
}

// secretReader returns the masked line reader of CLIAsk. It is nil when lr has no masked
// read, for example a pipe. It writes the prompt, because the masked read of readline shows
// no prompt.
func (c *CLI) secretReader(lr lineReader, feed *lineFeed) func(ctx context.Context, prompt string) (string, error) {
	if _, ok := lr.(secretReader); !ok {
		return nil
	}
	return func(ctx context.Context, prompt string) (string, error) {
		_, _ = io.WriteString(c.Out, prompt)
		line, err := feed.secret(ctx, prompt)
		if err == nil {
			// ReadPassword leaves the cursor on the prompt line.
			_, _ = io.WriteString(c.Out, "\n")
			return line, nil
		}
		// The prompt line has no new line yet. An early refusal gives the line end only.
		_, _ = io.WriteString(c.Out, "\n")
		if errors.Is(err, errFeedBusy) || errors.Is(err, errNoMaskedRead) {
			return "", err
		}
		// The read stopped. The next line that the owner types can go to the stopped read.
		_, _ = io.WriteString(c.Out, "The secret read stopped. Press Enter to continue.\n")
		if errors.Is(err, readline.ErrInterrupt) && c.interruptTurn() {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "", err
	}
}

// command runs one slash command and returns the session that the key uses after it.
func (c *CLI) command(ctx context.Context, sess *sessions.Session, name, args, text string, feed *lineFeed,
	ints <-chan os.Signal, turn cliTurnFunc) (*sessions.Session, error) {
	cmd, ok := lookupCommand(name)
	if !ok {
		return c.skillCommand(ctx, sess, name, text, ints, turn), nil
	}
	// A goal turn that the command starts runs after the reply of the command.
	var kick *goals.Continuation
	cc := &CommandCtx{
		Deps:    c.Deps,
		Key:     c.Key,
		Source:  "cli",
		Owner:   true,
		Session: sess,
		Reply:   func(text string) { fmt.Fprintln(c.Out, StripMarkdown(text)) },
		Confirm: func(prompt string) bool {
			fmt.Fprintf(c.Out, "%s [y/N] ", prompt)
			// A limit wake waits for the end of the question.
			line, err := feed.nextPrompt(ctx, ints, "")
			if err != nil {
				fmt.Fprintln(c.Out)
				return false
			}
			a := strings.ToLower(strings.TrimSpace(line))
			return a == "y" || a == "yes"
		},
		// No turn runs while the REPL reads a command. So /stop and /stop keep find no
		// task, but they pause a parked goal, so that its wake starts no turn, and they end
		// the limit wait. /now finds no waiting message (no Now hook), and /steer runs its
		// text as a normal message. The CLI has no queue, so no goal turn waits to be
		// dropped. "/wait now" marks the wait, and its turn runs after the reply.
		Hooks: CommandHooks{
			Stop: func() {
				paused := c.pauseStopped(ctx, sess)
				reply := NoTaskReply
				if c.endLimit() {
					reply = limitwait.TextCancelled
				}
				fmt.Fprintln(c.Out, StripMarkdown(stopGoalText(reply, paused)))
			},
			StopKeep:      func() (bool, int, bool) { return false, 0, c.pauseStopped(ctx, sess) },
			Steer:         func(text string) { c.turnLoop(ctx, turn, sess, text, "", false, ints) },
			StartGoalTurn: func(gc goals.Continuation) { kick = &gc },
			DropGoalTurns: func() {},
			ArmWake:       func(id string, st goals.State) { c.GoalWaker().Arm(c.Key, id, st) },
			WaitShow:      c.waitShow,
			WaitCancel:    c.waitCancel,
			WaitNow:       func(_ context.Context, ref string) bool { return c.waitNow(ref) },
			WaitOK:        c.waitOK,
		},
	}
	if err := cmd.Run(ctx, cc, args); err != nil {
		c.logger().Error("command failed", "command", name, "err", err.Error())
		fmt.Fprintf(c.Out, "error: %s\n", termSafe(err.Error()))
	}
	// A command can point the key at another session, or delete the current one.
	next, err := c.Deps.Store.ActiveOrCreate(ctx, c.Key, sessions.Session{Source: "cli", Kind: "chat"})
	// A wait belongs to one session. /new, /resume, and /fork end it with no text.
	if err == nil && c.wait != nil && c.wait.row.SessionID != next.ID {
		c.endLimit()
	}
	switch {
	case err != nil:
		return next, err
	case c.wait != nil && c.wait.row.State == sessions.LimitRunning:
		// "/wait now" marked the wait.
		c.continueLimit(ctx, turn, next, true, ints)
	case kick != nil && kick.SessionID == next.ID:
		c.run, c.goalOutside = goalRun(*kick), kick.Outside
		c.turnLoop(ctx, turn, next, kick.Text, cliGoalLine(*kick), true, ints)
	default:
		return next, nil
	}
	return c.Deps.Store.ActiveOrCreate(ctx, c.Key, sessions.Session{Source: "cli", Kind: "chat"})
}

// skillCommand runs text as a skill turn when name is a skill command of the CLI. Else it
// prints the Unknown command line. It returns the session of the key.
func (c *CLI) skillCommand(ctx context.Context, sess *sessions.Session, name, text string,
	ints <-chan os.Signal, turn cliTurnFunc) *sessions.Session {
	sc, ok := ResolveSkill(c.Deps.SkillCommandsFor("cli"), name)
	if !ok {
		fmt.Fprintf(c.Out, "Unknown command /%s. Send /help to see the commands.\n", name)
		return sess
	}
	_, _ = io.WriteString(c.Out, ansiDim+termSafe("⚡ Loading skill: "+sc.Skill.Name)+ansiReset+"\n")
	// Deps.Turn resolves the skill again and builds the text, because the turn is marked.
	c.slashText = text
	c.turnLoop(ctx, turn, sess, text, "", false, ints)
	// A custom Turn does not call AgentTurn, so the field is cleared here too.
	c.slashText = ""
	return sess
}

// newSink returns the sink of one CLI turn. The minute lines wait while a CLIAsk prompt is open.
func (c *CLI) newSink(out io.Writer) *CLISink {
	s := &CLISink{W: out, Line: c.Deps.toolLine}
	if c.Deps.CLIAsk != nil {
		s.Prompting = c.Deps.CLIAsk.Prompting
		s.promptMu = &c.Deps.CLIAsk.pmu
	}
	return s
}

// AgentTurn runs one agent turn with tools. It streams the answer and the dim tool
// progress lines to out. The fixed text of a turn with no summary does not stream, so
// AgentTurn prints it.
func (c *CLI) AgentTurn(ctx context.Context, sess *sessions.Session, text string, out io.Writer) (agent.TurnResult, error) {
	d := c.Deps
	sink := c.newSink(out)
	if d.CLIAsk != nil {
		defer d.CLIAsk.useSink(sink)()
	}
	// A review notice, for example "💾 Memory updated", shows after the answer. A summary
	// with several lines prints one dim line for each line.
	notify, release := agent.HoldNotices(sink.Notices)
	// A change line shows after the answer as its text. A change card shows as its text with the command lines.
	card, releaseCards := agent.HoldCards(func(n agent.Notice) { sink.Notices(c.cardText(ctx, n)) })
	// Only the first turn after a skill command is marked. A goal continuation of the loop
	// has another text, and the field is empty then.
	slash := text != "" && text == c.slashText
	c.slashText = ""
	in := TurnInput{Text: text, Channel: "cli", Sink: sink, Notify: notify, Card: card, Slash: slash, Owner: true,
		Force: c.force, OutsideFacts: c.goalOutside}
	if run := c.run; run != nil {
		in.Force, in.ReuseNote, in.Limit = true, true, true
		in.OutsideFacts = run.outside
		if run.line != "" {
			in.OnStream = func() { sink.Notice(run.line) }
		}
	}
	c.run, c.force = nil, false
	res, err := d.Turn(ctx, sess, in)
	sink.Finish()
	// The stream already showed each other final text.
	if res.NoSummary {
		fmt.Fprintln(out, res.Final)
	}
	release()
	releaseCards()
	return res, err
}

// cardText returns the text of a change line or a change card for the CLI. A card with a
// notices row gets the command lines of its buttons. A line, another card, or a failed read
// gives the text of n.
func (c *CLI) cardText(ctx context.Context, n agent.Notice) string {
	if rep, ok := cardFor(ctx, *c.Deps, n, false); ok {
		return rep.Text
	}
	return n.Text
}

func (c *CLI) logger() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

// printModeLine prints one line at the start when the mode of the CLI differs from the
// default mode of its scope. When both are auto, it prints a one-time line about the auto
// default.
func (c *CLI) printModeLine(ctx context.Context, sess *sessions.Session) {
	d := c.Deps
	if d.ModeOf == nil {
		return
	}
	scope := ModeScope(sess)
	mode := d.ModeOf(ctx, scope)
	if mode == "" {
		mode = security.ModeGuarded
	}
	if mode == d.SecurityGate.DefaultMode(ctx, scope) { // a nil gate gives guarded
		if mode == security.ModeAuto && d.ModesNoticeOnce != nil && d.ModesNoticeOnce(ctx) {
			if d.Cfg != nil && d.Cfg.Approvals.Mode == "off" {
				fmt.Fprintln(c.Out, "Mode: auto. A dangerous command runs with no question and no check, because approvals.mode is off. Hardline and human-only rules still apply.")
				return
			}
			fmt.Fprintln(c.Out, "Mode: auto. A command runs with no question, and a check model blocks a dangerous command that you did not ask for. Send /mode guarded to turn the approval prompts on.")
		}
		return
	}
	switch mode {
	case security.ModeAuto:
		fmt.Fprintln(c.Out, "Mode: auto. Send /mode guarded to turn the approval prompts on again.")
	case security.ModeReadOnly:
		fmt.Fprintln(c.Out, "Mode: read-only. Send /mode guarded to let the agent change files and run commands again.")
	case security.ModeGuarded:
		fmt.Fprintln(c.Out, "Mode: guarded. Send /mode auto to turn the approval prompts off.")
	}
}
