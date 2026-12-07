package telegram

import (
	"context"
	"strconv"
	"sync"
	"time"
)

// typingEvery is the time between two typing actions. Telegram shows the action for
// about 5 s.
const typingEvery = 4 * time.Second

// typingLoop is one typing action loop of a chat. Each user of the loop holds a reference.
type typingLoop struct {
	refs   int
	cancel context.CancelFunc
	done   chan struct{}
}

// startTyping sends the typing action to the chat at once and then every 4 s, until each
// caller called its stop function. Several callers for one chat share one loop. The last
// stop call waits until the loop ended, so no typing action comes after it.
func (ch *Channel) startTyping(ctx context.Context, chatID int64, threadID string) (stop func()) {
	key := strconv.FormatInt(chatID, 10) + ":" + threadID
	ch.typingMu.Lock()
	if ch.typing == nil {
		ch.typing = map[string]*typingLoop{}
	}
	l := ch.typing[key]
	if l == nil {
		lctx, cancel := context.WithCancel(ctx)
		l = &typingLoop{cancel: cancel, done: make(chan struct{})}
		ch.typing[key] = l
		go func() {
			defer close(l.done)
			ch.typingRun(lctx, chatID, threadID)
		}()
	}
	l.refs++
	ch.typingMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			ch.typingMu.Lock()
			l.refs--
			last := l.refs == 0
			if last {
				l.cancel()
				delete(ch.typing, key)
			}
			ch.typingMu.Unlock()
			if last {
				<-l.done
			}
		})
	}
}

// typingRun sends the typing action until ctx ends.
func (ch *Channel) typingRun(ctx context.Context, chatID int64, threadID string) {
	every := ch.typingEvery
	if every <= 0 {
		every = typingEvery
	}
	thread, _ := ThreadParam(threadID, true)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		// A failed typing action is not important, so the error is only logged.
		actx, cancel := context.WithTimeout(ctx, every)
		if err := ch.C.SendChatAction(actx, chatID, thread, "typing"); err != nil && ctx.Err() == nil {
			ch.logger().Debug("telegram: typing action failed", "err", err.Error())
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
