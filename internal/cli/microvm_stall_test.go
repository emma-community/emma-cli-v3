package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// stalledReturn bounds how long a run whose reader stalled takes to return
// once its command ended: the last write's and the warnings' waits, then the
// final error's diagnosticBudget, with room for -race.
const stalledReturn = 5 * time.Second

// stuckWriter is a reader that stopped reading: every write blocks until the
// test ends. entered is closed by the first write, which is kept.
type stuckWriter struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
	got     string
}

func newStuckWriter(t *testing.T) *stuckWriter {
	w := &stuckWriter{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { close(w.release) })
	return w
}

func (w *stuckWriter) Write(p []byte) (int, error) {
	w.once.Do(func() {
		w.got = string(p)
		close(w.entered)
	})
	<-w.release
	return len(p), nil
}

// first is the first write; "" before it.
func (w *stuckWriter) first() string {
	select {
	case <-w.entered:
		return w.got
	default:
		return ""
	}
}

func (w *stuckWriter) awaitWrite(t *testing.T) {
	t.Helper()
	select {
	case <-w.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("waited 5 s for a write to the stuck reader")
	}
}

// slowWriter is a reader that is alive but slow: each write takes longer
// than a stalled stream is waited for.
type slowWriter struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(300 * time.Millisecond)
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *slowWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// stderrHarness is clockedHarness with a command that writes "working" to
// stderr, which goes to stuck.
func stderrHarness(t *testing.T, stuck *stuckWriter) (*harness, *testutil.MicroVMRuntime, *testutil.FakeClock) {
	t.Helper()
	h, _, rt := microVMHarness(t)
	fc := testutil.NewFakeClock()
	rt.UseClock(fc)
	h.configure = func(a *App) {
		a.timers = fc
		a.IO.Err = stuck
	}
	rt.Stream(testutil.Run(nil, []byte("working"), 0)[:2], nil)
	rt.Hold()
	return h, rt, fc
}

// awaitStalledRun waits stalledReturn for the run: a CLI that hangs on a
// stalled stream fails the test instead of the suite.
func awaitStalledRun(t *testing.T, ch <-chan result) result {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(stalledReturn):
		t.Fatal("the CLI did not return its exit code: it waits on the stalled stream")
		return result{}
	}
}

// A stderr that stalled during the run does not keep the exit code of a
// --timeout kill from the caller: the final error is waited for
// diagnosticBudget at most.
func TestMicroVMExec_StalledStderrTimeoutReturns(t *testing.T) {
	stuck := newStuckWriter(t)
	h, rt, fc := stderrHarness(t, stuck)
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--timeout", "2s", "--", "make")
	fc.AwaitTimer(t, 2*time.Second)
	stuck.awaitWrite(t)
	fc.Advance(2 * time.Second)
	waitFor(t, func() bool { return len(rt.Signals()) == 1 }, "the SIGTERM")
	if r := awaitStalledRun(t, ch); r.code != exitcode.Timeout {
		t.Errorf("code %d, want %d", r.code, exitcode.Timeout)
	}
}

// The same for the first interrupt: exit 130 or 143 arrives.
func TestMicroVMExec_StalledStderrInterruptReturns(t *testing.T) {
	for sig, want := range map[os.Signal]int{os.Interrupt: exitcode.InterruptedSIGINT, syscall.SIGTERM: exitcode.InterruptedSIGTERM} {
		stuck := newStuckWriter(t)
		h, rt, fc := stderrHarness(t, stuck)
		ctx, cancel := context.WithCancelCause(context.Background())
		h.ctx = ctx
		ch := runAsync(h, "microvm", "exec", microVMInstance, "--", "make")
		fc.AwaitTimer(t, fixtureCadence)
		stuck.awaitWrite(t)
		cancel(&signalCause{sig: sig})
		waitFor(t, func() bool { return len(rt.Signals()) == 1 }, "the SIGTERM")
		if r := awaitStalledRun(t, ch); r.code != want {
			t.Errorf("%v: code %d, want %d", sig, r.code, want)
		}
	}
}

// A warning stuck on stderr holds the lock of the stream when the final
// error comes: the exit code still arrives.
func TestMicroVMExec_StuckWarningHoldsTheStream(t *testing.T) {
	stuck := newStuckWriter(t)
	h, _, rt := microVMHarness(t)
	fc := testutil.NewFakeClock()
	rt.UseClock(fc)
	h.configure = func(a *App) {
		a.timers = fc
		a.IO.Err = stuck
	}
	rt.Stream(testutil.Run(nil, nil, 0)[:1], nil) // starts, writes nothing
	rt.Hold()
	rt.OnRefresh(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--timeout", "61s", "--", "make")
	fc.AwaitTimer(t, fixtureCadence)
	fc.Advance(fixtureCadence)
	stuck.awaitWrite(t) // the refusal's warning
	fc.Advance(time.Second)
	waitFor(t, func() bool { return len(rt.Signals()) == 1 }, "the SIGTERM")
	if r := awaitStalledRun(t, ch); r.code != exitcode.Timeout {
		t.Errorf("code %d, want %d", r.code, exitcode.Timeout)
	}
}

// A stdout that stalled in a table run is cut short; stdout gets nothing
// after the run, and the error goes in full to a stderr that reads.
func TestMicroVMExec_StalledStdoutTimeoutReturns(t *testing.T) {
	stuck := newStuckWriter(t)
	h, _, rt, fc := clockedHarness(t)
	clock := h.configure
	h.configure = func(a *App) {
		clock(a)
		a.IO.Out = stuck
	}
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--timeout", "2s", "--", "make")
	fc.AwaitTimer(t, 2*time.Second)
	stuck.awaitWrite(t)
	fc.Advance(2 * time.Second)
	waitFor(t, func() bool { return len(rt.Signals()) == 1 }, "the SIGTERM")
	r := awaitStalledRun(t, ch)
	if r.code != exitcode.Timeout || !strings.Contains(r.err, "Error: the command ran past --timeout 2s and was terminated") ||
		!strings.Contains(r.err, "the reader did not take the last output") {
		t.Errorf("code %d, stderr %q", r.code, r.err)
	}
}

// One terminal stalled (XOFF): stdout and stderr are the same stuck sink.
// The command's output stalls on it, then the cut-short warning: the final
// error is waited for diagnosticBudget at most, and exit 4 arrives.
func TestMicroVMExec_StalledTerminalTimeoutReturns(t *testing.T) {
	stuck := newStuckWriter(t)
	h, _, rt, fc := clockedHarness(t)
	clock := h.configure
	h.configure = func(a *App) {
		clock(a)
		a.IO.Out, a.IO.Err = stuck, stuck
	}
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--timeout", "2s", "--", "make")
	fc.AwaitTimer(t, 2*time.Second)
	stuck.awaitWrite(t)
	fc.Advance(2 * time.Second)
	waitFor(t, func() bool { return len(rt.Signals()) == 1 }, "the SIGTERM")
	if r := awaitStalledRun(t, ch); r.code != exitcode.Timeout {
		t.Errorf("code %d, want %d", r.code, exitcode.Timeout)
	}
}

// A slow but live reader gets the final writes in full: the whole error
// line, the whole documents.
func TestMicroVMExec_SlowReaderGetsTheFinalWrites(t *testing.T) {
	// A table run whose command writes to stderr, then fails: its stderr,
	// then one error line.
	h, _, rt := microVMHarness(t)
	rt.Stream(testutil.Run([]byte("working"), []byte("oops\n"), 3), nil)
	slowErr := &slowWriter{}
	h.configure = func(a *App) { a.IO.Err = slowErr }
	if r := h.run("microvm", "exec", microVMInstance, "--", "make"); r.code != exitcode.CommandFailed {
		t.Fatalf("table: code %d", r.code)
	}
	if got := slowErr.String(); got != "oops\nError: the command exited with code 3\n" {
		t.Errorf("table: stderr %q", got)
	}

	// A --timeout kill under -o json: the result document on stdout, the
	// error document on stderr.
	h, _, rt, fc := clockedHarness(t)
	slowOut, slowErr := &slowWriter{}, &slowWriter{}
	clock := h.configure
	h.configure = func(a *App) {
		clock(a)
		a.IO.Out, a.IO.Err = slowOut, slowErr
	}
	ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", "json", "--timeout", "2s", "--", "make")
	fc.AwaitTimer(t, 2*time.Second)
	awaitStart(t, rt)
	fc.Advance(2 * time.Second)
	if r := awaitRun(t, ch); r.code != exitcode.Timeout {
		t.Fatalf("json: code %d", r.code)
	}
	if m := decode(t, slowOut.String()); m["stdout"] != "working" {
		t.Errorf("json: document %v", m)
	}
	if e := decode(t, slowErr.String()); e["code"] != "TIMEOUT" {
		t.Errorf("json: error document %v", e)
	}
}

// A silent command, then a paused terminal: the first write the stderr
// reader stops at is the final error itself, with the stream free before it.
// It is waited for diagnosticBudget at most, and exit 4 arrives.
func TestMicroVMExec_SilentCommandStalledStderrTimeoutReturns(t *testing.T) {
	stuck := newStuckWriter(t)
	h, _, rt, fc := clockedHarness(t)
	clock := h.configure
	h.configure = func(a *App) {
		clock(a)
		a.IO.Err = stuck
	}
	rt.Stream(testutil.Run(nil, nil, 0)[:1], nil) // starts, writes nothing
	rt.Hold()
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--timeout", "2s", "--", "make")
	fc.AwaitTimer(t, 2*time.Second)
	awaitStart(t, rt)
	fc.Advance(2 * time.Second)
	waitFor(t, func() bool { return len(rt.Signals()) == 1 }, "the SIGTERM")
	if r := awaitStalledRun(t, ch); r.code != exitcode.Timeout {
		t.Errorf("code %d, want %d", r.code, exitcode.Timeout)
	}
	if got := stuck.first(); !strings.HasPrefix(got, "Error: the command ran past --timeout 2s") {
		t.Errorf("the reader stopped at %q, want the final error", got)
	}
}

// A stderr paused before the run: the connect's warning, a refused lifetime,
// is waited for diagnosticBudget at most, the command runs and its exit code
// arrives.
func TestMicroVMExec_StalledStderrAtConnectReturns(t *testing.T) {
	stuck := newStuckWriter(t)
	h, _, rt := microVMHarness(t)
	h.configure = func(a *App) { a.IO.Err = stuck }
	rt.OnConnect(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); len(body) > 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":400,"message":"timeout too long"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sandboxID": testutil.MicroVMID, "templateID": "base", "clientID": "00000000", "envdVersion": "0.2.0",
			"envdAccessToken": testutil.MicroVMAccessToken, "domain": testutil.MicroVMDomain,
		})
	})
	rt.Stream(testutil.Run([]byte("done"), nil, 0), nil)
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--", "make")
	r := awaitStalledRun(t, ch)
	if r.code != exitcode.OK || r.out != "done" {
		t.Errorf("code %d, stdout %q", r.code, r.out)
	}
	if got := stuck.first(); !strings.HasPrefix(got, "Warning: the runtime refused a microVM lifetime") {
		t.Errorf("the reader stopped at %q, want the connect's warning", got)
	}
}
