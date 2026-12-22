package microvm_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// The lease of these tests: 120 s, refreshed every 60 s; the agent counts as
// gone after 270 s (3 × max(60 s, 90 s)) without an event.
const (
	lease   = 120 * time.Second
	cadence = 60 * time.Second
	silence = 270 * time.Second
)

// execHarness runs Exec on the fake runtime with a fake clock.
type execHarness struct {
	t  *testing.T
	c  *microvm.Client
	rt *testutil.MicroVMRuntime
	fc *testutil.FakeClock

	// started is closed once a held command runs in the agent.
	started <-chan struct{}
	// out, when set, takes the command's output in place of the run's buffer.
	out io.Writer

	mu    sync.Mutex
	warns []string
}

func newExecHarness(t *testing.T) *execHarness {
	t.Helper()
	c, rt := newClient(t)
	h := &execHarness{t: t, c: c, rt: rt, fc: testutil.NewFakeClock()}
	rt.UseClock(h.fc)
	c.Clock = h.fc
	c.Warn = func(msg string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.warns = append(h.warns, msg)
	}
	return h
}

func (h *execHarness) warnings() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.warns...)
}

// hold makes the command send a keepalive and then run until it is signalled,
// pushed an end or broken.
func (h *execHarness) hold() {
	h.rt.Stream([]*process.ProcessEvent{testutil.KeepAlive()}, nil)
	h.started = h.rt.Hold()
}

type execRun struct {
	done chan struct{}
	out  bytes.Buffer
	res  *microvm.Result
	err  error
}

// start runs Exec in the background.
func (h *execHarness) start(ctx context.Context, opts microvm.ExecOptions) *execRun {
	r := &execRun{done: make(chan struct{})}
	out := io.Writer(&r.out)
	if h.out != nil {
		out = h.out
	}
	go func() {
		defer close(r.done)
		r.res, r.err = h.c.Exec(ctx, "make", nil, out, out, opts)
	}()
	if h.started != nil {
		// A held command runs in the agent before the test moves the clock:
		// the deadline timer is armed before the command starts.
		select {
		case <-h.started:
		case <-time.After(5 * time.Second):
			h.t.Fatal("the held command did not start")
		}
	}
	return r
}

// wait waits for Exec to return; once it has, the lease timers must be gone.
func (r *execRun) wait(t *testing.T, h *execHarness) (*microvm.Result, error) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Exec did not return")
	}
	if n := h.fc.Pending(); n != 0 {
		t.Errorf("%d timers still armed after Exec returned", n)
	}
	return r.res, r.err
}

func (r *execRun) returned() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func eventually(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("waited 5 s for " + what)
		}
		time.Sleep(time.Millisecond)
	}
}

func end(code int32, exited bool, status string) *process.ProcessEvent {
	return &process.ProcessEvent{Event: &process.ProcessEvent_End{End: &process.ProcessEvent_EndEvent{ExitCode: code, Exited: exited, Status: status}}}
}

func status(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

func (h *execHarness) tag(t *testing.T) string {
	t.Helper()
	starts := h.rt.Starts()
	if len(starts) != 1 || starts[0].GetTag() == "" {
		t.Fatalf("starts %v: want one with a tag", starts)
	}
	return starts[0].GetTag()
}

// tick fires the n-th refresh and waits for it to reach the runtime.
func (h *execHarness) tick(t *testing.T, n int) {
	t.Helper()
	h.fc.AwaitCreated(t, cadence, n)
	h.fc.AwaitTimer(t, cadence)
	h.fc.Advance(cadence)
	eventually(t, func() bool { return len(h.rt.Refreshes()) >= n }, "the refresh")
}

// retryTick fires the n-th refresh as the retry of a failed one: every
// refresh before it armed a give-up timer and a retry timer.
func (h *execHarness) retryTick(t *testing.T, n int) {
	t.Helper()
	h.fc.AwaitCreated(t, retry, 2*(n-1))
	h.fc.AwaitTimer(t, retry)
	h.fc.Advance(retry)
	eventually(t, func() bool { return len(h.rt.Refreshes()) >= n }, "the retry")
}

// Without a lifetime of its own the microVM has the default, 300 s: the first
// refresh comes half of it after the admission, and refreshes that fail are
// retried until it runs out.
func TestExec_DefaultLifetime(t *testing.T) {
	h := newExecHarness(t)
	h.rt.OnRefresh(status(http.StatusInternalServerError))
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{})
	h.fc.AwaitTimer(t, 150*time.Second)
	h.fc.Advance(150 * time.Second)
	// Retried every 15 s until 300 s after the admission, then at the cadence.
	// Each refresh makes two 15 s timers: its give-up, then, once answered,
	// the retry.
	for i := 1; i <= 10; i++ {
		h.fc.AwaitCreated(t, retry, 2*i)
		h.fc.Advance(retry)
	}
	h.fc.AwaitCreated(t, 150*time.Second, 2)
	h.rt.Push(end(0, true, "exit status 0"))
	if _, err := r.wait(t, h); err != nil {
		t.Fatal(err)
	}
	if got := len(h.rt.Refreshes()); got != 11 {
		t.Fatalf("%d refreshes, want 11 (at 150 s, then every 15 s to 300 s)", got)
	}
}

// While the command runs, the CLI extends the lease every half lease, from
// the first event on; it stops at the end.
func TestExec_RefreshesWhileRunning(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.tick(t, 1)
	h.tick(t, 2)
	refs := h.rt.Refreshes()
	if refs[0].Body != "" || refs[1].At.Sub(refs[0].At) != cadence {
		t.Errorf("refreshes %+v", refs)
	}
	h.rt.Push(end(0, true, "exit status 0"))
	res, err := r.wait(t, h)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if len(h.rt.Signals()) != 0 || len(h.warnings()) != 0 {
		t.Errorf("signals %v, warnings %q", h.rt.Signals(), h.warnings())
	}
	h.fc.Advance(time.Hour)
	if got := len(h.rt.Refreshes()); got != 2 {
		t.Errorf("%d refreshes after the end", got)
	}
}

// No lease timer runs before the agent's first event, nor after the end.
func TestExec_NoLeaseBeforeTheFirstEventOrAfterTheEnd(t *testing.T) {
	h := newExecHarness(t)
	h.rt.Stream(nil, nil)
	started := h.rt.Hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	<-started
	eventually(t, func() bool { return len(h.rt.Starts()) == 1 }, "the start")
	time.Sleep(20 * time.Millisecond)
	if n := h.fc.Pending(); n != 0 {
		t.Fatalf("%d timers armed before the first event", n)
	}
	h.rt.Push(testutil.KeepAlive())
	h.fc.AwaitTimer(t, cadence)
	h.rt.Push(end(0, true, "exit status 0"))
	if _, err := r.wait(t, h); err != nil {
		t.Fatal(err)
	}
	h.fc.Advance(time.Hour)
	if got := len(h.rt.Refreshes()); got != 0 {
		t.Errorf("%d refreshes", got)
	}
}

// A refused refresh never ends the command: one warning per cause, and a
// retry interval later it is tried again.
func TestExec_RefusedRefreshNeverKills(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	answers := make(chan int, 3)
	answers <- http.StatusInternalServerError
	answers <- http.StatusInternalServerError
	answers <- http.StatusTooManyRequests
	h.rt.OnRefresh(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(<-answers) })
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.tick(t, 1)
	h.retryTick(t, 2)
	h.retryTick(t, 3)
	eventually(t, func() bool { return len(h.warnings()) == 2 }, "two warnings")
	h.rt.Push(end(0, true, "exit status 0"))
	res, err := r.wait(t, h)
	if err != nil || res.ExitCode != 0 || len(h.rt.Signals()) != 0 {
		t.Fatalf("res %+v, err %v, signals %v", res, err, h.rt.Signals())
	}
	w := h.warnings()
	if !strings.Contains(w[0], "refused to extend the microVM lifetime") || !strings.Contains(w[0], "500") || !strings.Contains(w[1], "429") ||
		!strings.Contains(w[0], "keeps running") {
		t.Errorf("warnings %q", w)
	}
}

// A refresh that hangs does not hold the end of the command, and is
// cancelled when Exec returns.
func TestExec_HungRefreshDoesNotHoldTheEnd(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	cancelled := make(chan struct{})
	h.rt.OnRefresh(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-time.After(10 * time.Second):
		}
	})
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.tick(t, 1)
	h.rt.Push(end(0, true, "exit status 0"))
	if _, err := r.wait(t, h); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the hung refresh was not cancelled")
	}
}

// The next refresh is due a half lease after the previous one was sent, not
// after it answered: a slow answer does not let the lifetime run out.
func TestExec_CadenceFromTheSend(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	answer := make(chan struct{})
	h.rt.OnRefresh(func(w http.ResponseWriter, _ *http.Request) {
		<-answer
		w.WriteHeader(http.StatusNoContent)
	})
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.tick(t, 1)
	h.fc.Advance(10 * time.Second) // the answer takes 10 s
	close(answer)
	h.fc.AwaitTimer(t, cadence-10*time.Second)
	h.rt.Push(end(0, true, "exit status 0"))
	if _, err := r.wait(t, h); err != nil {
		t.Fatal(err)
	}
}

// A refresh that answers while the command is being killed schedules no
// next one: the kill's own waits bound the run.
func TestExec_NoRefreshDuringAKill(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	answer := make(chan struct{})
	h.rt.OnRefresh(func(w http.ResponseWriter, _ *http.Request) {
		<-answer
		w.WriteHeader(http.StatusNoContent)
	})
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: 2 * cadence})
	h.tick(t, 1)
	h.fc.Advance(cadence) // the deadline, with the refresh in flight
	eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "SIGTERM")
	close(answer)
	h.fc.AwaitTimer(t, microvm.KillGrace)
	eventually(t, func() bool { return h.fc.Pending() == 1 }, "the refresh answer taken")
	time.Sleep(20 * time.Millisecond)
	if n := h.fc.Pending(); n != 1 {
		t.Fatalf("%d timers armed during the kill, want only the grace", n)
	}
	h.fc.Advance(microvm.KillGrace)
	if _, err := r.wait(t, h); !errors.As(err, new(*microvm.KilledError)) {
		t.Fatalf("%T %v", err, err)
	}
	if got := len(h.rt.Refreshes()); got != 1 {
		t.Errorf("%d refreshes, want 1", got)
	}
}

// A stream that breaks after the runtime refused a refresh names that refusal;
// without one it has no lease cause.
func TestExec_PausedMidRun(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.OnRefresh(testutil.PausedOrTimeUp)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.tick(t, 1)
	eventually(t, func() bool { return len(h.warnings()) == 1 }, "the warning")
	h.rt.Break(connect.NewError(connect.CodeUnavailable, errors.New("paused")))
	_, err := r.wait(t, h)
	var se *microvm.StreamError
	if !errors.As(err, &se) || se.Lease == nil || !strings.Contains(se.Lease.Error(), "422") {
		t.Fatalf("%T %v", err, err)
	}

	h = newExecHarness(t)
	h.hold()
	r = h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.fc.AwaitTimer(t, cadence)
	h.rt.Break(connect.NewError(connect.CodeUnavailable, errors.New("paused")))
	if _, err = r.wait(t, h); !errors.As(err, &se) || se.Lease != nil {
		t.Fatalf("%T %v", err, err)
	}
}

// A connection cut while the command runs, as at the gateway's limit for a
// stream, leaves the outcome unknown.
func TestExec_ConnectionCutMidRun(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.rt.Push(testutil.Run([]byte("part"), nil, 0)[1])
	h.fc.AwaitCreated(t, silence, 2) // the keepalive and the output are taken
	h.rt.Break(http.ErrAbortHandler)
	_, err := r.wait(t, h)
	if !errors.As(err, new(*microvm.StreamError)) || r.out.String() != "part" || len(h.rt.Signals()) != 0 {
		t.Fatalf("%T %v, output %q, signals %v", err, err, r.out.String(), h.rt.Signals())
	}
}

// Refreshes that say the microVM is not running end the wait, without a
// signal: two in a row when it is gone, and once its lifetime is over when it
// is not runnable, as the command may run on until then.
func TestExec_WatchdogAbandonsANotRunningVM(t *testing.T) {
	for _, tc := range []struct {
		name      string
		h         http.HandlerFunc
		refreshes int
	}{
		{"gone", testutil.SandboxNotFound, 2},
		{"not runnable", testutil.PausedOrTimeUp, 5}, // at 60, 75, 90, 105 and 120 s
	} {
		h := newExecHarness(t)
		h.hold()
		h.rt.OnRefresh(tc.h)
		r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
		h.tick(t, 1)
		for n := 2; n <= tc.refreshes; n++ {
			h.retryTick(t, n)
		}
		_, err := r.wait(t, h)
		var se *microvm.StreamError
		if !errors.As(err, &se) || se.Lease == nil || len(h.rt.Signals()) != 0 || len(h.rt.Refreshes()) != tc.refreshes {
			t.Fatalf("%s: %T %v, signals %v, %d refreshes", tc.name, err, err, h.rt.Signals(), len(h.rt.Refreshes()))
		}
	}
}

// An agent that sends nothing, not even a keepalive, for 3 × max(cadence,
// 90 s) is given up: the outcome is unknown, nothing is signalled.
func TestExec_WatchdogSilence(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.fc.AwaitTimer(t, silence)
	h.fc.Advance(silence - time.Second)
	h.rt.Push(testutil.KeepAlive()) // an event re-arms the watchdog
	h.fc.AwaitCreated(t, silence, 2)
	h.fc.Advance(time.Second)
	time.Sleep(20 * time.Millisecond)
	if r.returned() {
		t.Fatal("gave up although the agent spoke")
	}
	h.fc.AwaitTimer(t, silence)
	h.fc.Advance(silence)
	_, err := r.wait(t, h)
	var se *microvm.StreamError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "4m30s") || len(h.rt.Signals()) != 0 {
		t.Fatalf("%T %v, signals %v", err, err, h.rt.Signals())
	}
}

// Without --timeout nothing is signalled and no Connect-Timeout-Ms is sent;
// every start carries a tag.
func TestExec_NoTimeoutNoSignalNoHeader(t *testing.T) {
	h := newExecHarness(t)
	res, err := h.start(context.Background(), microvm.ExecOptions{}).wait(t, h)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	h.tag(t)
	if got := h.rt.StartTimeouts(); len(got) != 1 || got[0] != "" || len(h.rt.Signals()) != 0 {
		t.Errorf("timeouts %q, signals %v", got, h.rt.Signals())
	}
}

// --timeout sends SIGTERM by the start's tag; the command's end is a
// KilledError. The deadline of the start leaves room for the kill.
func TestExec_TimeoutKills(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout || killed.Result.Status != "signal: terminated" || killed.Result.Exited {
		t.Fatalf("%T %v", err, err)
	}
	if got := h.rt.Signals(); len(got) != 1 || got[0] != (testutil.SignalRecord{Tag: h.tag(t), Signal: process.Signal_SIGNAL_SIGTERM}) {
		t.Errorf("signals %v", got)
	}
	if got := h.rt.StartTimeouts(); len(got) != 1 || got[0] != "11000" {
		t.Errorf("Connect-Timeout-Ms %q, want 11000 (1 s + 5 s + 2 s + 3 s)", got)
	}
}

// A command that ignores SIGTERM gets SIGKILL after the grace period.
func TestExec_SIGTERMIgnoredThenSIGKILL(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	h.fc.AwaitTimer(t, microvm.KillGrace)
	h.fc.Advance(microvm.KillGrace)
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Result.Status != "signal: killed" {
		t.Fatalf("%T %v", err, err)
	}
	if got := h.rt.Signals(); len(got) != 2 || got[0].Signal != process.Signal_SIGNAL_SIGTERM || got[1].Signal != process.Signal_SIGNAL_SIGKILL {
		t.Errorf("signals %v", got)
	}
}

// raceRuns repeats a test whose outcome a broken run loop would leave to
// select's random choice, so that such a regression passes only once in 2^20.
const raceRuns = 20

// An end that comes while the SIGKILL call still runs wins over the confirm
// timer that fired meanwhile: the command was killed, not left running.
func TestExec_EndDuringASlowSIGKILLWins(t *testing.T) {
	for range raceRuns {
		endDuringASlowSIGKILL(t)
	}
}

func endDuringASlowSIGKILL(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
	h.rt.OnSignal(func(_ context.Context, sig process.Signal) {
		if sig != process.Signal_SIGNAL_SIGKILL {
			return
		}
		h.rt.Push(end(-1, false, "signal: killed"))
		// The end waits on the run loop, which is still in the SIGKILL call,
		// when the confirm timer fires.
		time.Sleep(50 * time.Millisecond)
		h.fc.Advance(microvm.KillConfirm)
	})
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, cadence) // the keepalive is taken: the end is the next item
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	h.fc.AwaitTimer(t, microvm.KillGrace)
	h.fc.Advance(microvm.KillGrace)
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout || killed.Result.Status != "signal: killed" {
		t.Fatalf("%T %v", err, err)
	}
}

// An end that comes while the SIGTERM call still runs wins over the grace
// timer that fired meanwhile: no SIGKILL follows.
func TestExec_EndDuringASlowSIGTERMWins(t *testing.T) {
	for range raceRuns {
		endDuringASlowSIGTERM(t)
	}
}

func endDuringASlowSIGTERM(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	h.rt.OnSignal(func(_ context.Context, sig process.Signal) {
		if sig != process.Signal_SIGNAL_SIGTERM {
			return
		}
		h.rt.Push(end(143, true, "exit status 143"))
		time.Sleep(50 * time.Millisecond)
		h.fc.Advance(microvm.KillGrace)
	})
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	// The keepalive is taken (it arms the lease): the end is the next item.
	h.fc.AwaitTimer(t, cadence)
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Result.ExitCode != 143 {
		t.Fatalf("%T %v", err, err)
	}
	if got := h.rt.Signals(); len(got) != 1 {
		t.Errorf("signals %v, want only the SIGTERM", got)
	}
}

type slowWriter struct{}

func (slowWriter) Write(p []byte) (int, error) {
	time.Sleep(time.Millisecond)
	return len(p), nil
}

// A command that keeps writing while it is killed does not hold the kill off:
// SIGKILL follows the grace, and the confirm wait ends the run.
func TestExec_OutputDuringAKillDoesNotHoldItOff(t *testing.T) {
	h := newExecHarness(t)
	h.out = slowWriter{}
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
	stop := make(chan struct{})
	defer close(stop)
	h.rt.OnSignal(func(_ context.Context, sig process.Signal) {
		if sig != process.Signal_SIGNAL_SIGTERM {
			return
		}
		// Output until the test ends; a push after the run waits for that.
		go func() {
			for {
				select {
				case <-stop:
					return
				default:
					h.rt.Push(testutil.Run([]byte("still cleaning up"), nil, 0)[1])
				}
			}
		}()
	})
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, cadence)
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	for _, d := range []time.Duration{microvm.KillGrace, microvm.KillConfirm} {
		h.fc.AwaitTimer(t, d)
		time.Sleep(20 * time.Millisecond) // the output is flowing
		h.fc.Advance(d)
	}
	_, err := r.wait(t, h)
	if !errors.As(err, new(*microvm.UnkilledError)) || len(h.rt.Signals()) != 2 {
		t.Fatalf("%T %v, signals %v", err, err, h.rt.Signals())
	}
}

// A write error while a timeout kill runs keeps the kill's outcome, and is
// warned about: the output is cut short.
func TestExec_WriteErrorDuringAKill(t *testing.T) {
	h := newExecHarness(t)
	var calls atomic.Int32
	h.out = failingWriter{syscall.ENOSPC, &calls}
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "the SIGTERM")
	h.rt.Push(testutil.Run([]byte("cleaning up"), nil, 0)[1])
	eventually(t, func() bool { return len(h.warnings()) == 1 }, "the write warning")
	h.rt.Push(end(143, true, "exit status 143"))
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout || errors.As(err, new(*microvm.OutputError)) {
		t.Fatalf("%T %v", err, err)
	}
	if w := h.warnings()[0]; !strings.Contains(w, "could not write the command's output") || !strings.Contains(w, syscall.ENOSPC.Error()) || !strings.Contains(w, "cut short") {
		t.Errorf("warning %q", w)
	}
	if got := h.rt.Signals(); len(got) != 1 {
		t.Errorf("signals %v, want only the SIGTERM", got)
	}
}

// A command that ends by itself after SIGTERM (it handled the signal) is
// still a killed command, with its own exit.
func TestExec_HandledSIGTERMIsKilled(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "SIGTERM")
	h.rt.Push(end(143, true, "exit status 143"))
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Result.ExitCode != 143 || !killed.Result.Exited {
		t.Fatalf("%T %v", err, err)
	}
}

// A command that ends neither on SIGTERM nor SIGKILL may still run.
func TestExec_KillNotConfirmed(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	h.fc.AwaitTimer(t, microvm.KillGrace)
	h.fc.Advance(microvm.KillGrace)
	h.fc.AwaitTimer(t, microvm.KillConfirm)
	h.fc.Advance(microvm.KillConfirm)
	_, err := r.wait(t, h)
	var unkilled *microvm.UnkilledError
	if !errors.As(err, &unkilled) || !unkilled.Signalled || unkilled.Reason != microvm.KilledByTimeout || !strings.Contains(err.Error(), "may still be running") {
		t.Fatalf("%T %v", err, err)
	}
	if got := len(h.rt.Signals()); got != 2 {
		t.Errorf("%d signals", got)
	}
}

// A command that ended by itself just as the signal went out (404: the agent
// has no such process) keeps its own result.
func TestExec_SignalAfterNaturalEnd(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.FailSignals(testutil.ProxyFailure(http.StatusNotFound))
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "SIGTERM")
	h.rt.Push(end(0, true, "exit status 0"))
	res, err := r.wait(t, h)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
}

// A command that ended by a signal while the CLI was ending it was killed by
// the CLI, also when the CLI got no confirmation of its signal. One that exited
// by itself then keeps its own result, and so does one the CLI never signalled
// or whose SIGTERM found no process.
func TestExec_EndAfterAnUnconfirmedSignal(t *testing.T) {
	bySignal, byItself := end(-1, false, "signal: terminated"), end(0, true, "exit status 0")
	badGateway, noProcess := testutil.ProxyFailure(http.StatusBadGateway), testutil.ForwardedRefusal(http.StatusNotFound)
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc // to SIGTERM
		kill   http.HandlerFunc // to SIGKILL, when the end comes only after it
		reason microvm.KillReason
		end    *process.ProcessEvent
		killed bool
	}{
		{"timeout, 502, by signal", badGateway, nil, microvm.KilledByTimeout, bySignal, true},
		{"cancel, 502, by signal", badGateway, nil, microvm.KilledByCancel, bySignal, true},
		{"timeout, connection cut, by signal", testutil.CutConnection, nil, microvm.KilledByTimeout, bySignal, true},
		{"cancel, connection cut, by signal", testutil.CutConnection, nil, microvm.KilledByCancel, bySignal, true},
		{"timeout, 422, by signal", testutil.PausedOrTimeUp, nil, microvm.KilledByTimeout, bySignal, true},
		{"404 to SIGTERM, by signal", noProcess, nil, microvm.KilledByTimeout, bySignal, false},
		{"gateway's own 404 to SIGTERM, SIGKILL cut, by signal", testutil.SandboxNotFound, testutil.CutConnection, microvm.KilledByTimeout, bySignal, true},
		{"502 to SIGTERM, 404 to SIGKILL, by signal", badGateway, noProcess, microvm.KilledByTimeout, bySignal, true},
		{"timeout, 502, by itself", badGateway, nil, microvm.KilledByTimeout, byItself, false},
		{"no kill, by signal", nil, nil, 0, bySignal, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newExecHarness(t)
			h.hold()
			h.rt.FailSignals(tc.answer)
			if tc.kill != nil {
				h.rt.FailSignals(func(w http.ResponseWriter, r *http.Request) {
					if len(h.rt.Signals()) == 1 {
						tc.answer(w, r)
					} else {
						tc.kill(w, r)
					}
				})
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := h.start(ctx, microvm.ExecOptions{Lease: lease, Timeout: time.Second})
			h.fc.AwaitTimer(t, time.Second)
			signals := 1
			switch tc.reason {
			case microvm.KilledByTimeout:
				h.fc.Advance(time.Second)
			case microvm.KilledByCancel:
				cancel()
			default:
				signals = 0
			}
			eventually(t, func() bool { return len(h.rt.Signals()) == signals }, "SIGTERM")
			if tc.kill != nil {
				h.fc.AwaitTimer(t, microvm.KillGrace)
				h.fc.Advance(microvm.KillGrace)
				eventually(t, func() bool { return len(h.rt.Signals()) == 2 }, "SIGKILL")
			}
			h.rt.Push(tc.end)
			res, err := r.wait(t, h)
			var killed *microvm.KilledError
			if errors.As(err, &killed) {
				res = killed.Result
			} else if err != nil {
				t.Fatalf("%T %v", err, err)
			}
			if (killed != nil) != tc.killed || tc.killed && killed.Reason != tc.reason {
				t.Errorf("%T %v, want killed %v for reason %d", err, err, tc.killed, tc.reason)
			}
			if want := tc.end.GetEnd(); res.ExitCode != int(want.GetExitCode()) || res.Exited != want.GetExited() {
				t.Errorf("result %+v, want %v", res, want)
			}
		})
	}
}

// The first reason to kill wins: a cancel during the grace of a timeout
// sends nothing more and keeps the timeout.
func TestExec_FirstKillReasonWins(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := h.start(ctx, microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	h.fc.AwaitTimer(t, microvm.KillGrace)
	cancel()
	time.Sleep(20 * time.Millisecond)
	h.fc.Advance(microvm.KillGrace)
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout {
		t.Fatalf("%T %v", err, err)
	}
	if got := h.rt.Signals(); len(got) != 2 || got[1].Signal != process.Signal_SIGNAL_SIGKILL {
		t.Errorf("signals %v", got)
	}
}

// notRunning lets the lifetime of a held command run out on refreshes refused
// as not runnable, with the last one unanswered: the next kill finds a microVM
// that is not running. It returns the run at the end of the lifetime.
func (h *execHarness) notRunning(t *testing.T, opts microvm.ExecOptions) *execRun {
	t.Helper()
	h.hold()
	h.rt.OnRefresh(func(w http.ResponseWriter, r *http.Request) {
		if len(h.rt.Refreshes()) == 5 {
			<-r.Context().Done()
			return
		}
		testutil.PausedOrTimeUp(w, r)
	})
	r := h.start(context.Background(), opts)
	h.tick(t, 1)
	for n := 2; n <= 5; n++ { // at 75, 90, 105 and 120 s
		h.retryTick(t, n)
	}
	return r
}

// Once the runtime said the microVM is not running, a kill sends no signal:
// the command may still run when the microVM resumes.
func TestExec_NotRunningIsNotSignalled(t *testing.T) {
	h := newExecHarness(t)
	r := h.notRunning(t, microvm.ExecOptions{Lease: lease, Timeout: lease + retry/2})
	h.fc.Advance(retry / 2)
	_, err := r.wait(t, h)
	var unkilled *microvm.UnkilledError
	if !errors.As(err, &unkilled) || unkilled.Signalled || !strings.Contains(err.Error(), "paused") || len(h.rt.Signals()) != 0 {
		t.Fatalf("%T %v, signals %v", err, err, h.rt.Signals())
	}
}

// One refusal does not show that the command stopped: a kill after it is
// signalled.
func TestExec_KillAfterOneRefusalIsSignalled(t *testing.T) {
	for _, refusal := range []http.HandlerFunc{testutil.SandboxNotFound, testutil.PausedOrTimeUp} {
		h := newExecHarness(t)
		h.hold()
		h.rt.OnRefresh(refusal)
		r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: cadence + retry/2})
		h.tick(t, 1)
		eventually(t, func() bool { return len(h.warnings()) == 1 }, "the warning")
		h.fc.Advance(retry / 2)
		_, err := r.wait(t, h)
		if !errors.As(err, new(*microvm.KilledError)) || len(h.rt.Signals()) != 1 {
			t.Fatalf("%T %v, signals %v", err, err, h.rt.Signals())
		}
	}
}

// A cancel (Ctrl-C, SIGTERM) before the agent's first event still signals
// the command by its tag: the start may have run it.
func TestExec_CancelBeforeTheFirstEvent(t *testing.T) {
	h := newExecHarness(t)
	h.rt.Stream(nil, nil)
	started := h.rt.Hold()
	ctx, cancel := context.WithCancel(context.Background())
	r := h.start(ctx, microvm.ExecOptions{Lease: lease})
	<-started
	cancel()
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByCancel {
		t.Fatalf("%T %v", err, err)
	}
	if got := h.rt.Signals(); len(got) != 1 || got[0].Tag != h.tag(t) {
		t.Errorf("signals %v", got)
	}
}

// A cancel of a running command whose end is never seen leaves it running.
func TestExec_CancelNotConfirmed(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
	ctx, cancel := context.WithCancel(context.Background())
	r := h.start(ctx, microvm.ExecOptions{Lease: lease})
	h.fc.AwaitTimer(t, cadence)
	cancel()
	h.fc.AwaitTimer(t, microvm.KillGrace)
	h.fc.Advance(microvm.KillGrace)
	h.fc.AwaitTimer(t, microvm.KillConfirm)
	h.fc.Advance(microvm.KillConfirm)
	_, err := r.wait(t, h)
	var unkilled *microvm.UnkilledError
	if !errors.As(err, &unkilled) || unkilled.Reason != microvm.KilledByCancel || !unkilled.Signalled {
		t.Fatalf("%T %v", err, err)
	}
}

// A stream that breaks during a kill leaves the command's fate unknown.
func TestExec_StreamBrokenDuringKill(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "SIGTERM")
	h.rt.Break(connect.NewError(connect.CodeUnavailable, errors.New("gone")))
	_, err := r.wait(t, h)
	var unkilled *microvm.UnkilledError
	if !errors.As(err, &unkilled) || !unkilled.Signalled || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("%T %v", err, err)
	}
}

// retry is how soon a failed refresh is tried again, and how long one may go
// unanswered: an eighth of the lease, at most 15 s.
const retry = 15 * time.Second

// A refresh that fails is tried again soon, not a half lease later when the
// lifetime it should extend runs out; a granted one goes back to the half
// lease.
func TestExec_FailedRefreshIsRetriedSoon(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	answers := make(chan int, 2)
	answers <- http.StatusInternalServerError
	answers <- http.StatusNoContent
	h.rt.OnRefresh(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(<-answers) })
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.tick(t, 1)
	h.fc.AwaitCreated(t, retry, 2) // the give-up of the first, then its retry
	h.fc.Advance(retry)
	eventually(t, func() bool { return len(h.rt.Refreshes()) == 2 }, "the retry")
	h.fc.AwaitCreated(t, cadence, 2) // granted: a half lease again
	refs := h.rt.Refreshes()
	if got := refs[1].At.Sub(refs[0].At); got != retry {
		t.Errorf("retried %s after the failure, want %s", got, retry)
	}
	h.rt.Push(end(0, true, "exit status 0"))
	if res, err := r.wait(t, h); err != nil || res.ExitCode != 0 || len(h.rt.Signals()) != 0 || len(h.warnings()) != 1 {
		t.Fatalf("res %+v, err %v, signals %v, warnings %q", res, err, h.rt.Signals(), h.warnings())
	}
}

// A refresh that does not answer within the retry interval is given up on
// the CLI's clock and sent again at once, long before the lifetime ends.
func TestExec_HungRefreshIsRetriedBeforeTheDeadline(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	var calls atomic.Int32
	h.rt.OnRefresh(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.tick(t, 1)
	h.fc.AwaitTimer(t, retry)
	h.fc.Advance(retry)
	eventually(t, func() bool { return len(h.rt.Refreshes()) == 2 }, "the second refresh")
	h.fc.AwaitCreated(t, cadence, 2)
	refs := h.rt.Refreshes()
	if got := refs[1].At.Sub(refs[0].At); got != retry {
		t.Errorf("sent again %s after the hung one, want %s", got, retry)
	}
	h.rt.Push(end(0, true, "exit status 0"))
	if _, err := r.wait(t, h); err != nil {
		t.Fatal(err)
	}
	if w := h.warnings(); len(w) != 1 || !strings.Contains(w[0], "no answer within 15s") {
		t.Errorf("warnings %q", w)
	}
}

// Refreshes that keep failing are tried every retry interval until the
// lifetime of the last granted extension (here the admission's, 120 s) ends,
// then every half lease; the warning is given once, not per retry.
func TestExec_RefreshFailuresUntilTheDeadline(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.OnRefresh(status(http.StatusInternalServerError))
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.tick(t, 1)              // at 60 s
	for n := 2; n <= 5; n++ { // at 75, 90, 105 and 120 s
		h.fc.AwaitCreated(t, retry, 2*(n-1))
		h.fc.Advance(retry)
		eventually(t, func() bool { return len(h.rt.Refreshes()) == n }, "a retry")
	}
	h.fc.AwaitCreated(t, cadence, 2) // past the deadline: a half lease again
	h.fc.Advance(cadence - time.Second)
	time.Sleep(20 * time.Millisecond)
	if got := len(h.rt.Refreshes()); got != 5 {
		t.Errorf("%d refreshes, want 5", got)
	}
	refs := h.rt.Refreshes()
	if got := refs[4].At.Sub(refs[0].At); got != lease-cadence {
		t.Errorf("last retry %s after the first refresh, want %s", got, lease-cadence)
	}
	h.rt.Push(end(0, true, "exit status 0"))
	if _, err := r.wait(t, h); err != nil {
		t.Fatal(err)
	}
	if w := h.warnings(); len(w) != 1 || !strings.Contains(w[0], "500") {
		t.Errorf("warnings %q: want one", w)
	}
}

// An agent that does not answer a signal does not stretch the kill: each
// wait starts before its signal is sent and bounds it, so the kill ends
// within --timeout + KillGrace + KillConfirm, inside the agent's deadline. The
// signals may have reached the command.
func TestExec_BlockedSignalFitsTheKillBudget(t *testing.T) {
	grace, confirm := microvm.KillGrace, microvm.KillConfirm
	microvm.KillGrace, microvm.KillConfirm = 300*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { microvm.KillGrace, microvm.KillConfirm = grace, confirm })
	h := newExecHarness(t)
	h.hold()
	type call struct {
		sig    process.Signal
		armed  int
		budget time.Duration
	}
	calls := make(chan call, 2)
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
	h.rt.OnSignal(func(ctx context.Context, sig process.Signal) {
		wait := microvm.KillGrace
		if sig == process.Signal_SIGNAL_SIGKILL {
			wait = microvm.KillConfirm
		}
		budget := time.Hour
		if dl, ok := ctx.Deadline(); ok {
			budget = time.Until(dl)
		}
		calls <- call{sig, h.fc.Created(wait), budget}
		<-ctx.Done() // no answer
	})
	ctx, cancel := context.WithCancel(context.Background())
	r := h.start(ctx, microvm.ExecOptions{Lease: lease})
	h.fc.AwaitTimer(t, cadence)
	cancel()
	for _, want := range []struct {
		sig  process.Signal
		wait time.Duration
	}{{process.Signal_SIGNAL_SIGTERM, microvm.KillGrace}, {process.Signal_SIGNAL_SIGKILL, microvm.KillConfirm}} {
		var c call
		select {
		case c = <-calls:
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s", want.sig)
		}
		if c.sig != want.sig || c.armed != 1 || c.budget > want.wait {
			t.Errorf("%s: %d timers of %s armed before it was sent, %s to answer; want 1 and at most %s", c.sig, c.armed, want.wait, c.budget, want.wait)
		}
		h.fc.AwaitTimer(t, want.wait)
		h.fc.Advance(want.wait)
	}
	_, err := r.wait(t, h)
	var ue *microvm.UnkilledError
	if !errors.As(err, &ue) || !ue.Signalled {
		t.Fatalf("%T %v", err, err)
	}
}

// A signal that got no answer in time may have ended the command: an end
// after it is the kill's, not the command's own.
func TestExec_EndAfterAnUnansweredSignalIsKilled(t *testing.T) {
	grace := microvm.KillGrace
	microvm.KillGrace = 100 * time.Millisecond
	t.Cleanup(func() { microvm.KillGrace = grace })
	h := newExecHarness(t)
	h.hold()
	h.rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	h.rt.OnSignal(func(ctx context.Context, _ process.Signal) {
		<-ctx.Done()
		h.rt.Push(end(143, true, "exit status 143"))
	})
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
	h.fc.AwaitTimer(t, time.Second)
	h.fc.Advance(time.Second)
	_, err := r.wait(t, h)
	var killed *microvm.KilledError
	if !errors.As(err, &killed) || killed.Reason != microvm.KilledByTimeout || killed.Result.ExitCode != 143 {
		t.Fatalf("%T %v", err, err)
	}
}

type failingWriter struct {
	err   error
	calls *atomic.Int32
}

func (w failingWriter) Write([]byte) (int, error) {
	w.calls.Add(1)
	return 0, w.err
}

// An output the CLI cannot write ends the command, as a timeout does: the
// error names the write error and how the kill went. A broken pipe is the
// reader gone, and only returns its error.
func TestExec_WriteErrorKills(t *testing.T) {
	for _, tc := range []struct {
		name string
		// arrange sets up the runtime; then the test moves the clock by advance
		// and pushes push, when set.
		arrange func(rt *testutil.MicroVMRuntime)
		advance []time.Duration
		push    *process.ProcessEvent
		// kill checks the outcome of the kill the error carries.
		kill    func(error) bool
		signals int
	}{
		{"confirmed", func(*testutil.MicroVMRuntime) {}, nil, nil,
			func(err error) bool { return errors.As(err, new(*microvm.KilledError)) }, 1},
		{"not confirmed", func(rt *testutil.MicroVMRuntime) {
			rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
		}, []time.Duration{microvm.KillGrace, microvm.KillConfirm}, nil,
			func(err error) bool { return errors.As(err, new(*microvm.UnkilledError)) }, 2},
		{"ended by itself", func(rt *testutil.MicroVMRuntime) { rt.FailSignals(testutil.ProxyFailure(http.StatusNotFound)) }, nil, end(0, true, "exit status 0"),
			func(err error) bool { return err == nil }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newExecHarness(t)
			var calls atomic.Int32
			h.out = failingWriter{syscall.ENOSPC, &calls}
			// More output follows the one that fails, and is dropped; the end
			// pushed after it comes after it.
			h.rt.Stream(append(testutil.Run([]byte("working"), nil, 0)[:2], testutil.Run([]byte("more"), nil, 0)[1]), nil)
			h.started = h.rt.Hold()
			tc.arrange(h.rt)
			r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
			eventually(t, func() bool { return len(h.rt.Signals()) == 1 }, "the SIGTERM")
			for _, d := range tc.advance {
				h.fc.AwaitTimer(t, d)
				h.fc.Advance(d)
			}
			if tc.push != nil {
				h.rt.Push(tc.push)
			}
			_, err := r.wait(t, h)
			var oe *microvm.OutputError
			if !errors.As(err, &oe) || !errors.Is(err, syscall.ENOSPC) || !tc.kill(oe.Kill) {
				t.Fatalf("%T %v", err, err)
			}
			if errors.As(err, new(*microvm.KilledError)) {
				t.Errorf("%v: unwraps to a KilledError, the CLI would read it as a timeout or a signal", err)
			}
			if s := h.rt.Signals(); len(s) != tc.signals || s[0].Signal != process.Signal_SIGNAL_SIGTERM {
				t.Errorf("signals %v", s)
			}
			if !strings.Contains(err.Error(), "could not write the command's output") || !strings.Contains(err.Error(), syscall.ENOSPC.Error()) {
				t.Errorf("message %q", err)
			}
			if n := calls.Load(); n != 1 {
				t.Errorf("%d writes: the output after a write error is dropped", n)
			}
		})
	}

	h := newExecHarness(t)
	h.out = failingWriter{syscall.EPIPE, new(atomic.Int32)}
	h.rt.Stream(testutil.Run([]byte("working"), nil, 0)[:2], nil)
	h.started = h.rt.Hold()
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	_, err := r.wait(t, h)
	if !errors.Is(err, syscall.EPIPE) || errors.As(err, new(*microvm.OutputError)) || len(h.rt.Signals()) != 0 {
		t.Fatalf("broken pipe: %T %v, signals %v", err, err, h.rt.Signals())
	}
}

// An output write that fails after the runtime said the microVM is not
// running sends no signal, as any kill then: the error keeps the write error
// and says the command may still run.
func TestExec_WriteErrorOnANotRunningVM(t *testing.T) {
	h := newExecHarness(t)
	h.out = failingWriter{syscall.ENOSPC, new(atomic.Int32)}
	r := h.notRunning(t, microvm.ExecOptions{Lease: lease})
	h.rt.Push(testutil.Run([]byte("late"), nil, 0)[1])
	_, err := r.wait(t, h)
	var oe *microvm.OutputError
	var unkilled *microvm.UnkilledError
	if !errors.As(err, &oe) || !errors.Is(err, syscall.ENOSPC) || !errors.As(oe.Kill, &unkilled) || unkilled.Signalled || len(h.rt.Signals()) != 0 {
		t.Fatalf("%T %v, signals %v", err, err, h.rt.Signals())
	}
	if !strings.Contains(err.Error(), "could not write the command's output") || !strings.Contains(err.Error(), "not running") {
		t.Errorf("message %q", err)
	}
}

// A granted refresh moves the deadline of the retries: a failure after it is
// tried again soon, though the lifetime the admission gave has run out.
func TestExec_GrantedRefreshMovesTheRetryDeadline(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	answers := make(chan int, 3)
	answers <- http.StatusNoContent
	answers <- http.StatusInternalServerError
	answers <- http.StatusNoContent
	h.rt.OnRefresh(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(<-answers) })
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
	h.tick(t, 1)
	h.tick(t, 2) // sent a lease after the admission: its lifetime is over
	h.fc.AwaitCreated(t, retry, 3)
	h.fc.Advance(retry)
	eventually(t, func() bool { return len(h.rt.Refreshes()) == 3 }, "the retry")
	refs := h.rt.Refreshes()
	if got := refs[2].At.Sub(refs[1].At); got != retry {
		t.Errorf("retry %s after the failure, want %s", got, retry)
	}
	h.rt.Push(end(0, true, "exit status 0"))
	if _, err := r.wait(t, h); err != nil {
		t.Fatal(err)
	}
}

// The admission is the first extension: the first refresh is due a half lease
// after it, and sent at once when the agent's first event comes later.
func TestExec_FirstRefreshCountsFromTheAdmission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wait, due time.Duration
	}{
		{"event before the half lease", 20 * time.Second, cadence - 20*time.Second},
		{"event after the half lease", cadence + 10*time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newExecHarness(t)
			h.rt.OnAdmission(func(w http.ResponseWriter, _ *http.Request) {
				h.fc.Advance(tc.wait)
				w.WriteHeader(http.StatusNoContent)
			})
			h.hold()
			r := h.start(context.Background(), microvm.ExecOptions{Lease: lease})
			if tc.due == 0 {
				// No clock advance: only a refresh sent at once reaches the runtime.
				eventually(t, func() bool { return len(h.rt.Refreshes()) == 1 }, "the refresh at once")
			} else {
				h.fc.AwaitTimer(t, tc.due)
				if n := len(h.rt.Refreshes()); n != 0 {
					t.Errorf("%d refreshes before the half lease", n)
				}
			}
			h.rt.Push(end(0, true, "exit status 0"))
			if _, err := r.wait(t, h); err != nil {
				t.Fatal(err)
			}
		})
	}
}
