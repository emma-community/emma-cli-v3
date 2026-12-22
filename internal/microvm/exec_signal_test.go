package microvm_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// A signal that is refused, or fails before its time to answer is over, is not
// a confirmed one: after both fail, the command may still run.
func TestExec_SignalSendFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc // of the gateway
		fail   error            // of the client, before the gateway
		cause  string
	}{
		{"422", testutil.PausedOrTimeUp, nil, "reached its maximum run time"},
		{"502", testutil.ProxyFailure(http.StatusBadGateway), nil, "Bad Gateway"},
		{"503", testutil.ProxyFailure(http.StatusServiceUnavailable), nil, "Service Unavailable"},
		{"504", testutil.ProxyFailure(http.StatusGatewayTimeout), nil, "Gateway Timeout"},
		{"connection cut", testutil.CutConnection, nil, "EOF"},
		{"dial error", nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to host")}, "no route to host"},
		{"token failure", nil, &emma.APIError{StatusCode: http.StatusUnauthorized, Message: "invalid credentials"}, "invalid credentials"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newExecHarness(t)
			h.hold()
			h.rt.FailSignals(tc.answer)
			var sent atomic.Int32
			next := h.c.HTTP.Transport
			h.c.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/SendSignal") {
					sent.Add(1)
					if tc.fail != nil {
						return nil, tc.fail
					}
				}
				return next.RoundTrip(r)
			})
			r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: time.Second})
			h.fc.AwaitTimer(t, time.Second)
			h.fc.Advance(time.Second)
			h.fc.AwaitTimer(t, microvm.KillGrace)
			h.fc.Advance(microvm.KillGrace)
			h.fc.AwaitTimer(t, microvm.KillConfirm)
			h.fc.Advance(microvm.KillConfirm)
			_, err := r.wait(t, h)
			var unkilled *microvm.UnkilledError
			if !errors.As(err, &unkilled) || unkilled.Signalled || unkilled.Reason != microvm.KilledByTimeout {
				t.Fatalf("%T %v", err, err)
			}
			if msg := err.Error(); !strings.HasPrefix(msg, "no signal to the command was confirmed (") || !strings.Contains(msg, tc.cause) ||
				!strings.HasSuffix(msg, "it may still be running") {
				t.Errorf("message %q, want the cause %q", msg, tc.cause)
			}
			if got := sent.Load(); got != 2 {
				t.Errorf("%d signals sent, want SIGTERM and SIGKILL", got)
			}
		})
	}
}

// A command that ends by itself after the answer to its signal was lost keeps
// its own result: nothing shows that the signal reached it.
func TestExec_EndAfterALostSignalAnswer(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.FailSignals(testutil.CutConnection)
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

// Refreshes refused as not runnable do not show that the command stopped while
// the lifetime lasts, however many: a kill after two of them is signalled.
func TestExec_KillAfterTwoRefusalsBeforeTheExpiryIsSignalled(t *testing.T) {
	h := newExecHarness(t)
	h.hold()
	h.rt.OnRefresh(testutil.PausedOrTimeUp)
	r := h.start(context.Background(), microvm.ExecOptions{Lease: lease, Timeout: cadence + retry + retry/2})
	h.tick(t, 1)
	h.retryTick(t, 2)
	// Each refresh makes two timers, the second once its answer is taken.
	eventually(t, func() bool { return h.fc.Created(retry) == 4 || r.returned() }, "the second refusal taken")
	h.fc.Advance(retry / 2)
	_, err := r.wait(t, h)
	if got := h.rt.Signals(); !errors.As(err, new(*microvm.KilledError)) || len(got) != 1 || got[0].Signal != process.Signal_SIGNAL_SIGTERM {
		t.Fatalf("%T %v, signals %v", err, err, got)
	}
}
