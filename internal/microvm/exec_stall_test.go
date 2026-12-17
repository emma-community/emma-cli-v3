package microvm_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// stalledWriter is a reader that stops reading, a pager nobody scrolls: each
// write waits until the test lets it through, or fails it.
type stalledWriter struct {
	started chan string
	release chan error

	mu  sync.Mutex
	got bytes.Buffer
}

// newStalledWriter is a stalled writer that lets every write through when the
// test ends.
func newStalledWriter(t *testing.T) *stalledWriter {
	w := &stalledWriter{started: make(chan string, 16), release: make(chan error)}
	t.Cleanup(func() { close(w.release) })
	return w
}

func (w *stalledWriter) Write(p []byte) (int, error) {
	w.started <- string(p)
	if err := <-w.release; err != nil {
		return 0, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.got.Write(p)
}

// next waits for a write to start and returns what it writes.
func (w *stalledWriter) next(t *testing.T) string {
	t.Helper()
	select {
	case p := <-w.started:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("no write started")
		return ""
	}
}

// let lets the write under way through.
func (w *stalledWriter) let() { w.release <- nil }

// fail ends the write under way with err.
func (w *stalledWriter) fail(err error) { w.release <- err }

func (w *stalledWriter) written() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.got.String()
}

func stdout(s string) *process.ProcessEvent {
	return testutil.Run([]byte(s), nil, 0)[1]
}

// stall makes the run's output go to a stalled reader.
func (h *execHarness) stall(t *testing.T) *stalledWriter {
	t.Helper()
	w := newStalledWriter(t)
	h.out = w
	return w
}

// A reader that stops reading does not hold off --timeout: SIGTERM is sent
// and the end of the command is returned while the write still waits, with
// a warning that the output is cut short.
func TestExec_StalledReaderTimeoutKills(t *testing.T) {
	h := newExecHarness(t)
	w := h.stall(t)
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.rt.Push(stdout("working"))
	if got := w.next(t); got != "working" {
		t.Fatalf("write %q", got)
	}
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout {
		t.Fatalf("%T %v", err, err)
	}
	if got := h.rt.Signals(); len(got) != 1 || got[0].Signal != process.Signal_SIGNAL_SIGTERM {
		t.Errorf("signals %v", got)
	}
	if w := h.warnings(); len(w) != 1 || !strings.Contains(w[0], "could not write the command's output") || !strings.Contains(w[0], "cut short") {
		t.Errorf("warnings %q, want one that the output is cut short", w)
	}
}

// A reader that stops reading does not hold off the first interrupt.
func TestExec_StalledReaderCancelKills(t *testing.T) {
	h := newExecHarness(t)
	w := h.stall(t)
	h.hold()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := h.start(ctx, microvm.ExecOptions{Lease: lease})
	h.rt.Push(stdout("working"))
	w.next(t)
	cancel()
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByCancel {
		t.Fatalf("%T %v", err, err)
	}
	if got := h.rt.Signals(); len(got) != 1 || got[0].Signal != process.Signal_SIGNAL_SIGTERM {
		t.Errorf("signals %v", got)
	}
}

// The microVM's lifetime is extended on schedule while the reader is stalled.
func TestExec_StalledReaderKeepsTheLease(t *testing.T) {
	h := newExecHarness(t)
	w := h.stall(t)
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.rt.Push(stdout("working"))
	w.next(t)
	h.tick(t, 1)
	w.let()
	h.rt.Push(end(0, true, "exit status 0"))
	res, err := r.wait(t, h)
	if err != nil || res.ExitCode != 0 || w.written() != "working" {
		t.Fatalf("res %+v, err %v, output %q", res, err, w.written())
	}
}

// A stalled reader is not the agent's silence: the watchdog waits for the
// write, then counts again from there.
func TestExec_StalledReaderIsNotSilence(t *testing.T) {
	h := newExecHarness(t)
	w := h.stall(t)
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.rt.Push(stdout("working"))
	w.next(t)
	h.fc.Advance(silence + time.Second)
	w.let()
	h.rt.Push(end(0, true, "exit status 0"))
	res, err := r.wait(t, h)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("res %+v, err %v: a stalled reader was taken for a silent agent", res, err)
	}
}

// A slow reader sets the pace: every output is written, in order, and the end
// is returned only after the last of it.
func TestExec_SlowReaderGetsAllOutputInOrder(t *testing.T) {
	h := newExecHarness(t)
	w := h.stall(t)
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	for _, s := range []string{"a", "b", "c"} {
		h.rt.Push(stdout(s))
	}
	h.rt.Push(end(0, true, "exit status 0"))
	for i, want := range []string{"a", "b", "c"} {
		if got := w.next(t); got != want {
			t.Fatalf("write %q, want %q", got, want)
		}
		// The first write takes longer than the run ever waits for one: a
		// run that read on while it waited would drop the rest.
		pause := 10 * time.Millisecond
		if i == 0 {
			pause = 500 * time.Millisecond
		}
		time.Sleep(pause)
		if r.returned() {
			t.Fatalf("Exec returned before %q was written", want)
		}
		w.let()
	}
	res, err := r.wait(t, h)
	if err != nil || res.ExitCode != 0 || w.written() != "abc" || len(h.warnings()) != 0 {
		t.Fatalf("res %+v, err %v, output %q, warnings %q", res, err, w.written(), h.warnings())
	}
}

// During a kill the output that comes while the reader is stalled is
// dropped, with one warning, and the end of the command wins.
func TestExec_StalledReaderDuringAKillCutsTheOutput(t *testing.T) {
	h := newExecHarness(t)
	w := h.stall(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.rt.Push(stdout("working"))
	w.next(t)
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "the SIGTERM")
	h.rt.Push(stdout("cleaning up"))
	h.rt.Push(stdout("done"))
	h.rt.Push(end(143, true, "exit status 143"))
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout || killed.Result.ExitCode != 143 {
		t.Fatalf("%T %v", err, err)
	}
	warns := h.warnings()
	if len(warns) != 1 || !strings.Contains(warns[0], "could not write the command's output") || !strings.Contains(warns[0], "cut short") {
		t.Errorf("warnings %q, want one that the output is cut short", warns)
	}
	if got := h.rt.Signals(); len(got) != 1 {
		t.Errorf("signals %v, want only the SIGTERM", got)
	}
}

// A kill whose end never comes is given up as before while the reader is
// stalled: SIGKILL after the grace, then the confirm wait.
func TestExec_StalledReaderKillNotConfirmed(t *testing.T) {
	h := newExecHarness(t)
	w := h.stall(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.rt.Push(stdout("working"))
	w.next(t)
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	for _, d := range []time.Duration{microvm.KillGrace, microvm.KillConfirm} {
		h.fc.AwaitTimer(t, d)
		h.fc.Advance(d)
	}
	_, err := r.wait(t, h)
	var ue *microvm.UnkilledError
	if !errors.As(err, &ue) || ue.Reason != microvm.KilledByTimeout || !ue.Signalled || len(h.rt.Signals()) != 2 {
		t.Fatalf("%T %v, signals %v", err, err, h.rt.Signals())
	}
}

// lateWriter is a reader that keeps up, only not at once: each write takes a
// moment, less than the run waits for it.
type lateWriter struct {
	mu  sync.Mutex
	got bytes.Buffer
}

func (w *lateWriter) Write(p []byte) (int, error) {
	time.Sleep(20 * time.Millisecond)
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.got.Write(p)
}

func (w *lateWriter) written() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.got.String()
}

// A reader that is only slow loses nothing to a kill: output that comes while
// it writes is kept, and the run returns after the last write.
func TestExec_SlowReaderDuringAKillKeepsTheOutput(t *testing.T) {
	h := newExecHarness(t)
	w := &lateWriter{}
	h.out = w
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.rt.Push(stdout("working,"))
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "the SIGTERM")
	h.rt.Push(stdout("cleaning up"))
	h.rt.Push(end(143, true, "exit status 143"))
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout {
		t.Fatalf("%T %v", err, err)
	}
	if got := w.written(); got != "working,cleaning up" {
		t.Errorf("output %q", got)
	}
	if len(h.warnings()) != 0 {
		t.Errorf("warnings %q: nothing was dropped", h.warnings())
	}
}

// A cut is warned about once: the stalled write that then fails adds no
// second warning.
func TestExec_StalledWriteThatFailsAfterTheCutIsNotWarnedAgain(t *testing.T) {
	h := newExecHarness(t)
	w := h.stall(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.rt.Push(stdout("working"))
	w.next(t)
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "the SIGTERM")
	h.rt.Push(stdout("cleaning up"))
	eventually(t, func() bool { return len(h.warnings()) == 1 }, "the cut")
	w.fail(syscall.ENOSPC)
	time.Sleep(50 * time.Millisecond) // the run takes the failure before the end
	h.rt.Push(end(143, true, "exit status 143"))
	_, err := r.wait(t, h)
	if !errors.As(err, new(*microvm.KilledError)) {
		t.Fatalf("%T %v", err, err)
	}
	if w := h.warnings(); len(w) != 1 || !strings.Contains(w[0], "terminated") {
		t.Errorf("warnings %q, want only the cut", w)
	}
}

// The last write of a killed command that fails after its end is warned
// about once, unless the reader is gone (a broken pipe), as during the run.
func TestExec_LastWriteFailsAfterTheEndOfAKill(t *testing.T) {
	for _, tc := range []struct {
		err   error
		warns int
	}{
		{syscall.ENOSPC, 1},
		{syscall.EPIPE, 0},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			h := newExecHarness(t)
			w := h.stall(t)
			h.hold()
			h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
			r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
			h.rt.Push(stdout("working"))
			w.next(t)
			h.fc.AwaitTimer(t, time.Second)
			h.fc.Advance(time.Second)
			eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "the SIGTERM")
			h.rt.Push(end(143, true, "exit status 143"))
			time.Sleep(50 * time.Millisecond) // the run has the end and waits for the write
			w.fail(tc.err)
			_, err := r.wait(t, h)
			// The failure may still come before the end: a broken pipe then
			// ends the run with its own error, as during the run.
			killed := errors.As(err, new(*microvm.KilledError))
			gone := tc.warns == 0 && errors.Is(err, tc.err)
			if !killed && !gone {
				t.Fatalf("%T %v", err, err)
			}
			warns := h.warnings()
			if len(warns) != tc.warns || tc.warns == 1 && (!strings.Contains(warns[0], tc.err.Error()) || !strings.Contains(warns[0], "cut short")) {
				t.Errorf("warnings %q, want %d", warns, tc.warns)
			}
		})
	}
}
