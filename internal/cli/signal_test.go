package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/emma-community/emma-cli-v3/internal/cmdutil"
	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// thenCancel serves with h, then cancels: the user presses Ctrl-C right
// after the CLI has read this answer.
func thenCancel(cancel context.CancelFunc, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r)
		cancel()
	}
}

// waitInterrupt runs args with a Ctrl-C that lands while the CLI waits for
// the order its first call placed.
func waitInterrupt(t *testing.T, args ...string) result {
	t.Helper()
	h, gw := commerce(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gw.On("GET", "{scope}/orders/"+testutil.OrderID, thenCancel(cancel, testutil.Reply(200, "order-status-accepted.json")))
	return h.runCtx(ctx, args...)
}

func checkWaitInterrupt(t *testing.T, r result) {
	t.Helper()
	if r.code != exitcode.Timeout {
		t.Fatalf("exit %d, want %d: %s", r.code, exitcode.Timeout, r.err)
	}
	for _, want := range []string{testutil.OrderID, "do not order again", "interrupted"} {
		if !strings.Contains(r.err, want) {
			t.Errorf("stderr lacks %q: %s", want, r.err)
		}
	}
	// The order was placed: its result is still printed.
	if !strings.Contains(r.out, testutil.OrderID) {
		t.Errorf("stdout lacks the order: %s", r.out)
	}
}

// TestInterrupt_OrderWaitExits4 (CLI-1 AC1, D2): Ctrl-C while plan order
// waits for a placed order exits 4 with the order id, not 130.
func TestInterrupt_OrderWaitExits4(t *testing.T) {
	checkWaitInterrupt(t, waitInterrupt(t, "plan", "order", testutil.PlanID, "--yes", "--wait"))
	// Under -o json the order id is in details, and the code is machine-readable.
	r := waitInterrupt(t, "plan", "order", testutil.PlanID, "--yes", "--wait", "-o", "json")
	var rep struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal([]byte(r.err), &rep); err != nil {
		t.Fatalf("%v: %s", err, r.err)
	}
	if r.code != exitcode.Timeout || rep.Details["orderId"] != testutil.OrderID {
		t.Errorf("exit %d, report %+v", r.code, rep)
	}
}

func TestInterrupt_ApplyWaitExits4(t *testing.T) {
	checkWaitInterrupt(t, waitInterrupt(t, "apply", "-f", netFile, "--yes", "--wait"))
}

// TestInterrupt_BeforeWriteExits130 (CLI-1 AC1, D2): an interrupt before
// anything was written says so, and exits with the signal's code.
func TestInterrupt_BeforeWriteExits130(t *testing.T) {
	h, gw := commerce(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gw.On("GET", "/v2/products", func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	})
	r := h.runCtx(ctx, "product", "list", "-o", "json")
	if r.code != exitcode.InterruptedSIGINT {
		t.Fatalf("exit %d, want 130: %s", r.code, r.err)
	}
	var rep struct{ Code, Error string }
	if err := json.Unmarshal([]byte(r.err), &rep); err != nil {
		t.Fatalf("%v: %s", err, r.err)
	}
	if rep.Code != "INTERRUPTED" || !strings.Contains(rep.Error, "nothing was ordered") {
		t.Errorf("report %+v", rep)
	}
	if len(gw.Requests("POST", "{scope}/orders")) != 0 {
		t.Error("nothing may be ordered")
	}
}

// TestInterrupt_DuringPlacementExits5 (D2): an interrupt while the order
// request is in flight may have placed it: exit 5 with the key, never 130.
func TestInterrupt_DuringPlacementExits5(t *testing.T) {
	h, gw := commerce(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gw.On("POST", "{scope}/orders", func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	})
	r := h.runCtx(ctx, "plan", "order", testutil.PlanID, "--yes", "-o", "json")
	if r.code != exitcode.Unknown {
		t.Fatalf("exit %d, want 5: %s", r.code, r.err)
	}
	if !strings.Contains(r.err, "idempotencyKey") || strings.Contains(r.err, "nothing was ordered") {
		t.Errorf("stderr: %s", r.err)
	}
}

// TestRunWithSignals_ExitByPhase drives the real signal plumbing with an
// injected notify: the signal that arrives picks 130 or 143.
func TestRunWithSignals_ExitByPhase(t *testing.T) {
	for _, tc := range []struct {
		sig  os.Signal
		want int
	}{{os.Interrupt, 130}, {syscall.SIGTERM, 143}} {
		h, gw := commerce(t)
		got := make(chan chan<- os.Signal, 1)
		notify := func(c chan<- os.Signal, _ ...os.Signal) { got <- c }
		var stopped, stoppedAtCancel atomic.Int32
		sawCancel := make(chan struct{})
		stop := func(chan<- os.Signal) { stopped.Add(1) }
		gw.On("GET", "/v2/products", func(_ http.ResponseWriter, r *http.Request) {
			(<-got) <- tc.sig
			<-r.Context().Done()
			stoppedAtCancel.Store(stopped.Load())
			close(sawCancel)
		})
		var out, errBuf bytes.Buffer
		streams := &cmdutil.IOStreams{In: strings.NewReader(""), Out: &out, Err: &errBuf, InTTY: func() bool { return false }}
		env := map[string]string{config.EnvConfig: h.cfgPath}
		for k, v := range h.env {
			env[k] = v
		}
		code := runWithSignals([]string{"product", "list"}, streams, func(k string) string { return env[k] }, notify, stop)
		if code != tc.want {
			t.Errorf("%v: exit %d, want %d: %s", tc.sig, code, tc.want, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), tc.sig.String()) || !strings.Contains(errBuf.String(), "nothing was ordered") {
			t.Errorf("%v: stderr %s", tc.sig, errBuf.String())
		}
		// The first signal gives the handler back before it cancels, so that a
		// second Ctrl-C ends the process at once; the deferred stop is too late.
		select {
		case <-sawCancel:
		case <-time.After(10 * time.Second):
			t.Fatalf("%v: the gateway never saw the request end", tc.sig)
		}
		if stoppedAtCancel.Load() == 0 {
			t.Errorf("%v: the signal handler was not given back when the command was cancelled", tc.sig)
		}
	}
}

// TestSignal_SIGTERMDuringWaitExits4 (CLI-1 AC1): a real SIGTERM while the
// CLI polls a placed order exits 4 with the order id. The CLI is signalled
// only after the gateway has seen its status request, so it is waiting.
func TestSignal_SIGTERMDuringWaitExits4(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX only: Windows cannot deliver SIGTERM to a child process")
	}
	h, gw := commerce(t)
	polling := make(chan struct{}, 1)
	gw.On("GET", "{scope}/orders/"+testutil.OrderID, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case polling <- struct{}{}:
		default:
		}
		<-r.Context().Done() // the status read hangs until the CLI goes away
	})
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSignalHelperProcess$") //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), signalHelper+"=plan order "+testutil.PlanID+" --yes --wait", config.EnvConfig+"="+h.cfgPath)
	for k, v := range h.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var out, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-polling:
	case err := <-done:
		t.Fatalf("the CLI ended before it waited: %v\n%s", err, errBuf.String())
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the CLI never reached the wait:\n%s", errBuf.String())
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the CLI did not end after SIGTERM:\n%s", errBuf.String())
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != exitcode.Timeout {
		t.Fatalf("exit: %v, want %d\n%s", err, exitcode.Timeout, errBuf.String())
	}
	for _, want := range []string{testutil.OrderID, "do not order again"} {
		if !strings.Contains(errBuf.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, errBuf.String())
		}
	}
}
