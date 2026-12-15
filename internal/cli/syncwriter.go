package cli

import (
	"io"
	"slices"
	"sync"
)

// syncWriter lets goroutines share one writer, one write at a time: the
// command's stderr and the warnings of its run both go to the CLI's stderr.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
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
