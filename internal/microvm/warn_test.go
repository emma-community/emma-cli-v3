package microvm

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// A warning reader that stops reading holds off neither a warning nor the
// end of the run: the warnings past the queue are dropped, and the flush
// waits for the reader only writeSettle.
func TestWarner_AStalledReaderHoldsOffNothing(t *testing.T) {
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	var mu sync.Mutex
	var got []string
	w := newWarner(&Client{Warn: func(msg string) {
		mu.Lock()
		got = append(got, msg)
		mu.Unlock()
		<-release
	}})
	within(t, "the warnings", func() {
		for i := range warnQueue + 5 {
			w.warn(fmt.Sprint(i))
		}
	})
	began := time.Now()
	within(t, "the flush", w.flush)
	if took := time.Since(began); took < writeSettle {
		t.Errorf("flush took %s, want %s for the stalled reader", took, writeSettle)
	}
	unblock()
	<-w.done
	mu.Lock()
	defer mu.Unlock()
	// The reader took the first at once, then the queue filled.
	if len(got) < warnQueue || len(got) > warnQueue+1 || got[0] != "0" {
		t.Errorf("%d warnings reached the reader, starting %q", len(got), got[0])
	}
}

// within runs f and fails the test unless it ends within twice writeSettle.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(2 * writeSettle):
		t.Fatal(what + " waited for a stalled reader")
	}
}

// A reader that keeps up gets every warning, in order, before the flush ends.
func TestWarner_FlushDeliversEveryWarning(t *testing.T) {
	var got []string // read after the flush, which waits for the reader
	w := newWarner(&Client{Warn: func(msg string) { got = append(got, msg) }})
	w.warn("a")
	w.warn("b")
	w.flush()
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("warnings %q", got)
	}
}
