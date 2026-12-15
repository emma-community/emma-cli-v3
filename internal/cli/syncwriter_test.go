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

// safeBuffer is a bytes.Buffer that goroutines share.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Whatever holds the stream's lock when the final error comes, a warning
// left behind the run included, writeLast waits for it only briefly; the
// error follows once the lock is free.
func TestSyncWriter_WriteLastWithTheLockHeld(t *testing.T) {
	var buf safeBuffer
	w := &syncWriter{w: &buf}
	w.mu.Lock()
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		w.writeLast([]byte("Error: x\n"))
	}()
	select {
	case <-done:
	case <-time.After(stalledReturn):
		w.mu.Unlock()
		t.Fatal("writeLast waited for the lock")
	}
	if took := time.Since(start); took < stalledWait {
		t.Errorf("writeLast returned after %s, before its wait of %s", took, stalledWait)
	}
	w.mu.Unlock()
	waitFor(t, func() bool { return buf.String() == "Error: x\n" }, "the error once the lock is free")
}

// Writes that ended leave the stream free: the final error is written in
// full before writeLast returns, however slow the reader.
func TestSyncWriter_WriteLastAfterEndedWritesIsWhole(t *testing.T) {
	slow := &slowWriter{}
	w := &syncWriter{w: slow}
	_, _ = w.Write([]byte("output\n"))
	w.writeLast([]byte("Error: x\n"))
	if got := slow.String(); got != "output\nError: x\n" {
		t.Errorf("stderr %q", got)
	}
}
