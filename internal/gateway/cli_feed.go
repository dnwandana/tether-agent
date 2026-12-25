package gateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"github.com/ergochat/readline"

	"github.com/dnwandana/tether-agent/internal/goals"
)

// lineFeed reads lines in a goroutine, one line for each request, so that a read can stop
// on Ctrl-C or at the end of the context. It reads only when the loop or a CLIAsk question
// asks for a line, so the prompt does not show during a turn. mu lets one caller read at a
// time, so the REPL and a question never get the same line.
type lineFeed struct {
	mu      sync.Mutex
	lr      lineReader
	req     chan feedReq
	res     chan lineResult
	pending bool
	// pendingSecret is true when pending is a masked read that the end of its context
	// left open. The next read drops its result.
	pendingSecret bool
	// interrupt stops the running turn and returns false when no turn runs. Nil stops
	// nothing.
	interrupt func() bool
	// inTurn is true while a turn runs during a read, for example a wake turn.
	inTurn atomic.Bool
	// limits gives the numbers of the limit wait timers to next. Nil gets no wake. current
	// reports whether a number is the number of the newest timer.
	limits  <-chan int
	current func(gen int) bool
}

// errLimitWake is the result of next when the timer of the limit wait fires.
var errLimitWake = errors.New("cli: the limit wait is over")

// feedReq is one read request of the feed. A secret read uses the masked read of the reader
// and writes no history line.
type feedReq struct {
	prompt string
	secret bool
}

// errFeedBusy is the result of a masked read while a plain read waits.
var errFeedBusy = errors.New("cli: a plain read waits")

// errNoMaskedRead is the result of a masked read on a reader that cannot mask, for example a pipe.
var errNoMaskedRead = errors.New("cli: the input has no masked read")

type lineResult struct {
	line string
	err  error
}

// newLineFeed starts the reads of lr. interrupt gets each readline Ctrl-C that comes while
// inTurn is true.
func newLineFeed(lr lineReader, interrupt func() bool) *lineFeed {
	f := &lineFeed{lr: lr, req: make(chan feedReq), res: make(chan lineResult, 1), interrupt: interrupt}
	go func() {
		for rq := range f.req {
			if rq.secret {
				// A masked read does not loop on Ctrl-C. The caller decides.
				line, err := lr.(secretReader).ReadSecret(rq.prompt)
				f.res <- lineResult{line, err}
				continue
			}
			prompt := rq.prompt
			line, err := readPrompt(lr, prompt)
			// A wake turn runs while readline reads, and readline turns off the signals of
			// the terminal. So Ctrl-C comes here as ErrInterrupt and not as SIGINT. It stops
			// the turn, or the loop when it comes between two turns. It must not end the
			// chat, so the read starts again, and a line typed later still goes to the next
			// caller.
			for errors.Is(err, readline.ErrInterrupt) && f.inTurn.Load() && f.interrupt != nil && f.interrupt() {
				line, err = readPrompt(lr, "")
			}
			f.res <- lineResult{line, err}
		}
	}()
	return f
}

// readPrompt reads one line from lr with prompt. An empty prompt keeps the REPL prompt.
func readPrompt(lr lineReader, prompt string) (string, error) {
	sp, ok := lr.(promptSetter)
	if ok && prompt != "" {
		sp.SetPrompt(prompt)
	}
	line, err := lr.ReadLine()
	if ok && prompt != "" {
		sp.SetPrompt(replPrompt)
	}
	return line, err
}

// next returns the next line, or a goal wake from wakes. It returns errInterrupted on
// Ctrl-C and ctx.Err() at the end of ctx. A read that did not finish gives its line to the
// next call, also after a wake. A nil wakes gets no wake. It returns errLimitWake when the
// newest timer of the limit wait fires, and it ignores an older timer.
func (f *lineFeed) next(ctx context.Context, ints <-chan os.Signal, wakes <-chan goals.Continuation) (line string, wake *goals.Continuation, err error) {
	return f.read(ctx, ints, wakes, f.limits, "")
}

// nextPrompt is next with a readline prompt for this line and no wake. A question uses it, so a wake waits for the end of the question. An empty prompt keeps the REPL
// prompt. A nil ints ignores Ctrl-C.
func (f *lineFeed) nextPrompt(ctx context.Context, ints <-chan os.Signal, prompt string) (string, error) {
	line, _, err := f.read(ctx, ints, nil, nil, prompt)
	return line, err
}

// read asks for one line with prompt and waits for the line, a Ctrl-C, a wake, a limit
// wake, or the end of ctx.
func (f *lineFeed) read(ctx context.Context, ints <-chan os.Signal, wakes <-chan goals.Continuation,
	limits <-chan int, prompt string) (string, *goals.Continuation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pendingSecret {
		// A masked read that ctx ended is still open. Drop its result, so a late secret
		// never becomes a chat line.
		select {
		case <-f.res:
			f.pending, f.pendingSecret = false, false
		case <-ctx.Done():
			return "", nil, ctx.Err()
		}
	}
	if !f.pending {
		f.req <- feedReq{prompt: prompt}
		f.pending = true
	} else if prompt != "" {
		// The pending read shows the REPL prompt, for example during a wake turn. A question
		// must show its own prompt, so the reader shows the question until the answer.
		f.showPrompt(prompt)
		defer f.showPrompt(replPrompt)
	}
	for {
		select {
		case r := <-f.res:
			f.pending = false
			return r.line, nil, r.err
		case w := <-wakes:
			return "", &w, nil
		case gen := <-limits:
			if f.current(gen) {
				return "", nil, errLimitWake
			}
		case <-ints:
			return "", nil, errInterrupted
		case <-ctx.Done():
			return "", nil, ctx.Err()
		}
	}
}

// secret reads one masked line with prompt. It never writes a history line. It refuses
// while a plain read waits, because that read cannot stop.
func (f *lineFeed) secret(ctx context.Context, prompt string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.lr.(secretReader); !ok {
		return "", errNoMaskedRead
	}
	if f.pending {
		return "", errFeedBusy
	}
	f.req <- feedReq{prompt: prompt, secret: true}
	f.pending = true
	select {
	case r := <-f.res:
		f.pending = false
		return r.line, r.err
	case <-ctx.Done():
		f.pendingSecret = true
		return "", ctx.Err()
	}
}

// showPrompt shows prompt on a reader that reads now. A reader with no prompt shows
// nothing.
func (f *lineFeed) showPrompt(prompt string) {
	sp, ok := f.lr.(promptSetter)
	if !ok {
		return
	}
	sp.SetPrompt(prompt)
	if r, ok := f.lr.(refresher); ok {
		r.Refresh()
	}
}

func (f *lineFeed) close() { close(f.req) }

// maskedReadline is a readline instance with a masked read.
type maskedReadline struct{ *readline.Instance }

// ReadSecret reads one line with no echo and no history line.
func (m maskedReadline) ReadSecret(prompt string) (string, error) {
	b, err := m.Instance.ReadPassword(prompt)
	return string(b), err
}

// newLineReader returns a readline prompt when In is a terminal, and a plain line scanner
// for other input, for example a pipe or a test.
func (c *CLI) newLineReader() (lineReader, error) {
	// A test gives its own line reader as In.
	if lr, ok := c.In.(lineReader); ok {
		return lr, nil
	}
	if f, ok := c.In.(*os.File); ok && isTerminal(f) {
		if c.HistoryFile != "" {
			// readline makes the file with mode 0666. The history can hold secrets, so make
			// the file first with mode 0600.
			h, err := os.OpenFile(c.HistoryFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
			if err != nil {
				return nil, fmt.Errorf("cli: cannot open the history file: %w", err)
			}
			h.Close()
		}
		rl, err := readline.NewFromConfig(&readline.Config{
			Prompt:            replPrompt,
			HistoryFile:       c.HistoryFile,
			HistorySearchFold: true,
			Stdin:             f,
			Stdout:            c.Out,
		})
		if err != nil {
			return nil, fmt.Errorf("cli: cannot start the prompt: %w", err)
		}
		return maskedReadline{rl}, nil
	}
	sc := bufio.NewScanner(c.In)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	return &scanReader{sc: sc}, nil
}

// isTerminal reports whether f is a character device, for example a terminal.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// scanReader reads lines with a bufio.Scanner.
type scanReader struct{ sc *bufio.Scanner }

func (r *scanReader) ReadLine() (string, error) {
	if r.sc.Scan() {
		return r.sc.Text(), nil
	}
	if err := r.sc.Err(); err != nil {
		return "", err
	}
	return "", io.EOF
}

func (r *scanReader) Close() error { return nil }
