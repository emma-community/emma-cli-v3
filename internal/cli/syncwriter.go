package cli

import (
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// syncWriter lets goroutines share one writer, one write at a time: the
// command's stderr, the warnings of its run and the final error all go to
// the CLI's stderr. It counts the writes under way, waiting ones included:
// one still under way when the run is over is a write the run gave up on, a
// stalled reader.
type syncWriter struct {
	mu      sync.Mutex
	w       io.Writer
	pending atomic.Int32
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.pending.Add(1)
	defer s.pending.Add(-1)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// stalledWait is how long the last write waits for a stalled reader: as long
// as a run waits for its own last write.
const stalledWait = 200 * time.Millisecond

// writeLast writes p, the last write of the CLI, and drops its error as the
// CLI does for its error output. When another write is still under way, the
// reader stalled: p is written from a goroutine of its own, which also waits
// for the lock, and waited for stalledWait at most, so that the exit code
// still arrives; the process's exit ends that goroutine.
func (s *syncWriter) writeLast(p []byte) {
	if s.pending.Load() == 0 {
		_, _ = s.Write(p)
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.Write(p)
	}()
	t := time.NewTimer(stalledWait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

// warningLog collects the warnings of a run for its document; they come from
// a goroutine of the run's own.
type warningLog struct {
	mu   sync.Mutex
	msgs []string
}

func (l *warningLog) add(msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, msg)
}

// all is the warnings so far; nil when there are none.
func (l *warningLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.msgs)
}
