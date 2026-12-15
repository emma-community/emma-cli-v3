package microvm

import "time"

// warnQueue is how many warnings a run holds for a reader that does not take
// them. A run gives a few: those past it are dropped.
const warnQueue = 16

// warner hands a run's warnings to [Client.Warn] on a goroutine of its own,
// so that a reader that stops reading them, a stderr under XOFF, holds off
// nothing: not the kill, its timers nor the lifetime extensions.
type warner struct {
	queue chan string
	done  chan struct{}
}

func newWarner(c *Client) *warner {
	w := &warner{queue: make(chan string, warnQueue), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for msg := range w.queue {
			c.warn(msg)
		}
	}()
	return w
}

// warn queues msg without waiting; when the queue is full, msg is dropped.
func (w *warner) warn(msg string) {
	select {
	case w.queue <- msg:
	default:
	}
}

// flush ends the queue and gives its reader writeSettle to take the warnings
// left in it. A reader that stalls longer gets them after the run, if ever.
func (w *warner) flush() {
	close(w.queue)
	t := time.NewTimer(writeSettle)
	defer t.Stop()
	select {
	case <-w.done:
	case <-t.C:
	}
}
