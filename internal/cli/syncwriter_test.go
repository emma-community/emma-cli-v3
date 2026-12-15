package cli

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

// Writes and warnings from goroutines of their own reach the CLI's stderr
// whole, one at a time.
func TestSyncWriter_ConcurrentWrites(t *testing.T) {
	var buf bytes.Buffer
	w := &syncWriter{w: &buf}
	log := &warningLog{}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				_, _ = w.Write([]byte("line\n"))
				log.add("warning")
				_ = log.all()
			}
		})
	}
	wg.Wait()
	if got := strings.Count(buf.String(), "line\n"); got != 400 || len(log.all()) != 400 {
		t.Errorf("%d lines, %d warnings, want 400 each", got, len(log.all()))
	}
}

// A run with no warnings leaves them out of its document.
func TestWarningLog_NoneIsNil(t *testing.T) {
	if got := (&warningLog{}).all(); got != nil {
		t.Errorf("warnings %q, want nil", got)
	}
}

// The final write behind a write that is stuck holding the stream's lock
// waits only briefly: the CLI returns its exit code.
func TestSyncWriter_WriteLastBehindAStuckWrite(t *testing.T) {
	stuck := newStuckWriter(t)
	w := &syncWriter{w: stuck}
	go func() { _, _ = w.Write([]byte("output")) }()
	stuck.awaitWrite(t)
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		w.writeLast([]byte("Error: x\n"))
	}()
	select {
	case <-done:
	case <-time.After(stalledReturn):
		t.Fatal("writeLast waited on the stuck write")
	}
	if took := time.Since(start); took < stalledWait {
		t.Errorf("writeLast returned after %s, before its wait of %s", took, stalledWait)
	}
}

// gatedWriter holds its first write until open is closed.
type gatedWriter struct {
	once    sync.Once
	entered chan struct{}
	open    chan struct{}
	mu      sync.Mutex
	buf     bytes.Buffer
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.open
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.Write(p)
}

// A reader that takes the write under way within the wait gets the final
// write too, in order.
func TestSyncWriter_WriteLastBehindAWriteThatEnds(t *testing.T) {
	g := &gatedWriter{entered: make(chan struct{}), open: make(chan struct{})}
	w := &syncWriter{w: g}
	go func() { _, _ = w.Write([]byte("output\n")) }()
	<-g.entered
	time.AfterFunc(20*time.Millisecond, func() { close(g.open) })
	w.writeLast([]byte("Error: x\n"))
	g.mu.Lock()
	defer g.mu.Unlock()
	if got := g.buf.String(); got != "output\nError: x\n" {
		t.Errorf("stderr %q", got)
	}
}
