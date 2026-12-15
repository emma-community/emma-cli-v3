package cli

import (
	"io"
	"slices"
	"sync"
	"time"
)

// syncWriter lets goroutines share one writer, one write at a time: the
// command's stderr, the warnings of its run and the final error all go to
// the CLI's stderr.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// diagnosticBudget is how long the CLI waits for a diagnostic of its own on
// stderr, such as the final error: long enough for a slow but live reader,
// short enough that the exit code always arrives.
const diagnosticBudget = 1 * time.Second

// writeDiagnostic writes p and drops its error, as the CLI does for its error
// output. The write, with its wait for the stream, runs on a goroutine of its
// own that is waited for diagnosticBudget at most: a reader that stopped
// reading, or a write it left holding the stream, cannot keep the CLI from
// going on. A write left behind ends with the process.
func (s *syncWriter) writeDiagnostic(p []byte) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.Write(p)
	}()
	t := time.NewTimer(diagnosticBudget)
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
