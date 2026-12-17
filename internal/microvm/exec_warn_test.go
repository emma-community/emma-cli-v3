package microvm_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
)

// blockWarnings makes the warnings go to a reader that stops reading, a
// stderr under XOFF: each one is recorded, then waits until the test ends.
func (h *execHarness) blockWarnings(t *testing.T) {
	t.Helper()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.c.Warn = func(msg string) {
		h.mu.Lock()
		h.warns = append(h.warns, msg)
		h.mu.Unlock()
		<-release
	}
}

// refuseRefreshes makes a held command's lifetime extensions refused, and
// the warnings go to a reader that stops reading.
func (h *execHarness) refuseRefreshes(t *testing.T) {
	t.Helper()
	h.blockWarnings(t)
	h.hold()
	h.rt.OnRefresh(status(http.StatusInternalServerError))
}

// refused fires the first refresh and waits for its warning to reach the
// stalled warning reader.
func (h *execHarness) refused(t *testing.T) {
	t.Helper()
	h.tick(t, 1)
	eventually(t, func() bool { return len(h.warnings()) == 1 }, "the refresh warning")
}

// A warning reader that stops reading does not hold off --timeout.
func TestExec_StalledWarningsTimeoutKills(t *testing.T) {
	h := newExecHarness(t)
	h.refuseRefreshes(t)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: cadence + 30*time.Second})
	h.refused(t)
	h.fc.Advance(30 * time.Second)
	eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "the SIGTERM")
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout {
		t.Fatalf("%T %v", err, err)
	}
}

// A warning reader that stops reading does not hold off the first interrupt.
func TestExec_StalledWarningsCancelKills(t *testing.T) {
	h := newExecHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.refuseRefreshes(t)
	r := h.start(ctx, microvm.ExecOptions{Lease: lease})
	h.refused(t)
	cancel()
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByCancel {
		t.Fatalf("%T %v", err, err)
	}
}

// A warning reader that stops reading does not hold off the end of a kill
// whose output is cut short.
func TestExec_StalledWarningsDuringACut(t *testing.T) {
	h := newExecHarness(t)
	h.blockWarnings(t)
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
	h.rt.Push(end(143, true, "exit status 143"))
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout || killed.Result.ExitCode != 143 {
		t.Fatalf("%T %v", err, err)
	}
	if got := h.rt.Signals(); len(got) != 1 {
		t.Errorf("signals %v, want only the SIGTERM", got)
	}
}

// With the output and the warning readers both stalled, Exec still returns
// soon after the end: it waits a bounded time for each.
func TestExec_StalledOutputAndWarningsAtTheEnd(t *testing.T) {
	h := newExecHarness(t)
	h.blockWarnings(t)
	w := h.stall(t)
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.rt.Push(stdout("working"))
	w.next(t)
	h.fc.AwaitTimer(t, time.Second)
	began := time.Now()
	h.fc.Advance(time.Second)
	_, err := r.wait(t, h)
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("Exec returned %s after the end", took)
	}
	if !errors.As(err, new(*microvm.KilledError)) {
		t.Fatalf("%T %v", err, err)
	}
	eventually(t, func() bool { return len(h.warnings()) == 1 }, "the cut")
	if w := h.warnings()[0]; !strings.Contains(w, "cut short") {
		t.Errorf("warning %q", w)
	}
}
