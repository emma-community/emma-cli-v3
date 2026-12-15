package cli

import (
	"bytes"
	"strings"
	"sync"
	"testing"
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
