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

// A diagnostic behind a write that is stuck holding the stream's lock is
// waited for diagnosticBudget at most: the CLI returns its exit code.
func TestSyncWriter_WriteDiagnosticBehindAStuckWrite(t *testing.T) {
	stuck := newStuckWriter(t)
	w := &syncWriter{w: stuck}
	go func() { _, _ = w.Write([]byte("output")) }()
	stuck.awaitWrite(t)
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		w.writeDiagnostic([]byte("Error: x\n"))
	}()
	select {
	case <-done:
	case <-time.After(stalledReturn):
		t.Fatal("writeDiagnostic waited on the stuck write")
	}
	if took := time.Since(start); took < diagnosticBudget {
		t.Errorf("writeDiagnostic returned after %s, before its wait of %s", took, diagnosticBudget)
	}
}

// A reader that stops reading at the diagnostic itself, with the stream
// free before it, is waited for diagnosticBudget at most too.
func TestSyncWriter_WriteDiagnosticToAStuckReader(t *testing.T) {
	stuck := newStuckWriter(t)
	w := &syncWriter{w: stuck}
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		w.writeDiagnostic([]byte("Error: x\n"))
	}()
	select {
	case <-done:
	case <-time.After(stalledReturn):
		t.Fatal("writeDiagnostic waited on the stuck reader")
	}
	if took := time.Since(start); took < diagnosticBudget {
		t.Errorf("writeDiagnostic returned after %s, before its wait of %s", took, diagnosticBudget)
	}
	if got := stuck.first(); got != "Error: x\n" {
		t.Errorf("the reader got %q", got)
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

// A reader that takes the write under way within the budget gets the
// diagnostic too, in order.
func TestSyncWriter_WriteDiagnosticBehindAWriteThatEnds(t *testing.T) {
	g := &gatedWriter{entered: make(chan struct{}), open: make(chan struct{})}
	w := &syncWriter{w: g}
	go func() { _, _ = w.Write([]byte("output\n")) }()
	<-g.entered
	time.AfterFunc(20*time.Millisecond, func() { close(g.open) })
	w.writeDiagnostic([]byte("Error: x\n"))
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
// left behind the run included, writeDiagnostic waits for it diagnosticBudget
// at most; the error follows once the lock is free.
func TestSyncWriter_WriteDiagnosticWithTheLockHeld(t *testing.T) {
	var buf safeBuffer
	w := &syncWriter{w: &buf}
	w.mu.Lock()
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		w.writeDiagnostic([]byte("Error: x\n"))
	}()
	select {
	case <-done:
	case <-time.After(stalledReturn):
		w.mu.Unlock()
		t.Fatal("writeDiagnostic waited for the lock")
	}
	if took := time.Since(start); took < diagnosticBudget {
		t.Errorf("writeDiagnostic returned after %s, before its wait of %s", took, diagnosticBudget)
	}
	w.mu.Unlock()
	waitFor(t, func() bool { return buf.String() == "Error: x\n" }, "the error once the lock is free")
}

// A slow but live reader gets the diagnostic in full before writeDiagnostic
// returns, after the writes before it.
func TestSyncWriter_WriteDiagnosticAfterEndedWritesIsWhole(t *testing.T) {
	slow := &slowWriter{}
	w := &syncWriter{w: slow}
	_, _ = w.Write([]byte("output\n"))
	w.writeDiagnostic([]byte("Error: x\n"))
	if got := slow.String(); got != "output\nError: x\n" {
		t.Errorf("stderr %q", got)
	}
}
