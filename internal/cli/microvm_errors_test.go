package cli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// report is what an exec that failed must say under -o json.
type report struct {
	exit int
	code string
	// status is the API's answer; 0 when there was none.
	status int
	// want is in the message.
	want []string
}

func (want report) check(t *testing.T, r result) {
	t.Helper()
	e := decode(t, r.err)
	status, _ := e["status"].(float64)
	if r.code != want.exit || e["code"] != want.code || int(status) != want.status {
		t.Errorf("exit %d, report %v: want exit %d, %s, status %d", r.code, e, want.exit, want.code, want.status)
	}
	msg, _ := e["error"].(string)
	for _, w := range want.want {
		if !strings.Contains(msg, w) {
			t.Errorf("message %q lacks %q", msg, w)
		}
	}
	// A hint comes only where it is wanted.
	for _, hint := range []string{hintKilled, hintNotPoweredOn, hintOperate} {
		if strings.Contains(msg, hint) && !slices.Contains(want.want, hint) {
			t.Errorf("message %q has the hint %q", msg, hint)
		}
	}
	if want.code == exitcode.CodeOutcomeUnknown && strings.Contains(msg, "is safe") {
		t.Errorf("message %q calls a retry safe", msg)
	}
}

// answers runs one exec whose admission, then one whose start, is answered by h.
func answers(t *testing.T, h http.HandlerFunc, admission, start report) {
	t.Helper()
	t.Run("admission", func(t *testing.T) {
		cli, _, rt := microVMHarness(t)
		rt.OnAdmission(h)
		admission.check(t, cli.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make"))
		if got := rt.Starts(); len(got) != 0 {
			t.Errorf("started after a failed admission: %v", got)
		}
	})
	t.Run("start", func(t *testing.T) {
		cli, gw, rt := microVMHarness(t)
		rt.OnStart(h)
		start.check(t, cli.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make"))
		// The CLI sends one start; the SDK sends it once more after a 401.
		want := 1
		if start.status == http.StatusUnauthorized {
			want = 2
		}
		if n := len(gw.Requests("POST", testutil.MicroVMStart)); n != want || len(rt.Starts()) != 0 {
			t.Errorf("%d starts: want %d; the agent got %v", n, want, rt.Starts())
		}
	})
}

// An answer that shows the gateway itself refused the call means the same for
// the admission and for the start: nothing was started. The server's message
// comes first, what to do about it after it.
func TestMicroVMExec_Refused(t *testing.T) {
	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
		want report
	}{
		{"token refused", testutil.Reply(http.StatusUnauthorized, `{"code":"UNAUTHORIZED","message":"expired"}`),
			report{exitcode.Auth, "UNAUTHORIZED", 401, []string{"expired"}}},
		{"no OPERATE", testutil.OperateNotAllowed, report{exitcode.Auth, "FORBIDDEN", 403, []string{"Access denied", hintOperate}}},
		{"404, instance deleted", testutil.InstanceNotFound,
			report{exitcode.APIRefusal, "NOT_FOUND", 404, []string{"Product Instance not found", hintKilled}}},
		{"404, sandbox deleted", testutil.SandboxNotFound,
			report{exitcode.APIRefusal, "NOT_FOUND", 404, []string{"microVM sandbox not found", hintKilled}}},
		{"powered off", testutil.NotPoweredOn,
			report{exitcode.APIRefusal, "UNPROCESSABLE_CONTENT", 422, []string{"not powered on", hintNotPoweredOn}}},
		{"paused or at its maximum run time", testutil.PausedOrTimeUp,
			report{exitcode.APIRefusal, "UNPROCESSABLE_CONTENT", 422, []string{"the microVM is paused or has reached its maximum run time"}}},
		{"no sandbox yet", testutil.NoSandboxYet, report{exitcode.APIRefusal, "UNPROCESSABLE_CONTENT", 422, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) { answers(t, tc.h, tc.want, tc.want) })
	}
	// Only the refusals that name one get a hint.
	h, _, rt := microVMHarness(t)
	rt.OnAdmission(testutil.PausedOrTimeUp)
	if r := h.run("microvm", "exec", microVMInstance, "--", "make"); strings.Contains(r.err, "resume") || strings.Contains(r.err, hintKilled) {
		t.Errorf("stderr %q", r.err)
	}
}

// A 4xx that does not show who refused the call may come after the gateway
// forwarded it: to the admission it is a refusal, but to the start it leaves the
// outcome unknown. A 404 of this kind does not say that the microVM is gone.
func TestMicroVMExec_UnprovableRefusal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		h      http.HandlerFunc
		status int
		code   string
		msg    string
	}{
		{"400", testutil.ForwardedRefusal(http.StatusBadRequest), 400, "BAD_REQUEST", "Action rejected: Bad Request"},
		{"404", testutil.ForwardedRefusal(http.StatusNotFound), 404, "NOT_FOUND", "Not Found"},
		{"404 without a code", testutil.ProxyFailure(http.StatusNotFound), 404, "UNKNOWN", "Not Found"},
		{"409", testutil.ForwardedRefusal(http.StatusConflict), 409, "CONFLICT", "Action rejected: Conflict"},
		{"422", testutil.ForwardedRefusal(http.StatusUnprocessableEntity), 422, "UNPROCESSABLE_CONTENT", "Action rejected: Unprocessable Content"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers(t, tc.h,
				report{exitcode.APIRefusal, tc.code, tc.status, []string{tc.msg}},
				report{exitcode.Unknown, exitcode.CodeOutcomeUnknown, tc.status, []string{tc.msg, hintMaybePaused}})
		})
	}
}

// Any other answer to the admission left nothing started; to the start it
// leaves the outcome unknown, whatever code the body carries.
func TestMicroVMExec_NoUsableAnswer(t *testing.T) {
	for _, status := range []int{308, 408, 425, 429, 500, 502, 503, 504} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			answers(t, testutil.ProxyFailure(status),
				report{exitcode.Unknown, exitcode.CodeNoUsableAnswer, status, nil},
				report{exitcode.Unknown, exitcode.CodeOutcomeUnknown, status, []string{hintMaybePaused}})
		})
	}
	t.Run("a body with a code", func(t *testing.T) {
		answers(t, testutil.Reply(http.StatusServiceUnavailable, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`),
			report{exitcode.Unknown, "SERVICE_UNAVAILABLE", 503, []string{"down"}},
			report{exitcode.Unknown, exitcode.CodeOutcomeUnknown, 503, []string{"down"}})
	})
	t.Run("connection cut", func(t *testing.T) {
		answers(t, testutil.CutConnection,
			report{exitcode.Unknown, exitcode.CodeNoUsableAnswer, 0, []string{"nothing was written"}},
			report{exitcode.Unknown, exitcode.CodeOutcomeUnknown, 0, nil})
	})
	t.Run("a start that cannot connect sent nothing", func(t *testing.T) {
		h, _, rt := microVMHarness(t)
		rt.Unreachable()
		report{exitcode.Unknown, exitcode.CodeNoUsableAnswer, 0, []string{"retrying is safe"}}.
			check(t, h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make"))
	})
}

// routeFunc is a transport in front of the runtime's, to fail chosen calls.
type routeFunc func(*http.Request) (*http.Response, error)

func (f routeFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An admission that could not be sent, or got no token, starts nothing.
func TestMicroVMExec_AdmissionNotSent(t *testing.T) {
	for _, tc := range []struct {
		name string
		// sending, when set, is how sending the admission fails.
		sending error
		// token, when set, is the token endpoint's answer after the
		// admission's 401 made the SDK ask for a new token.
		token http.HandlerFunc
		want  report
	}{
		{"deadline expired", context.DeadlineExceeded, nil,
			report{exitcode.Unknown, exitcode.CodeNoUsableAnswer, 0, []string{"context deadline exceeded"}}},
		{"cannot connect", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to host")}, nil,
			report{exitcode.Unknown, exitcode.CodeNoUsableAnswer, 0, []string{"no route to host"}}},
		{"token refused", nil, testutil.Reply(http.StatusUnauthorized, `{"code":"UNAUTHORIZED","message":"app disabled"}`),
			report{exitcode.Auth, "UNAUTHORIZED", http.StatusUnauthorized, []string{"app disabled"}}},
		{"token endpoint down", nil, testutil.Reply(http.StatusServiceUnavailable, `{"code":"SERVICE_UNAVAILABLE","message":"no tokens"}`),
			report{exitcode.Unknown, "SERVICE_UNAVAILABLE", http.StatusServiceUnavailable, []string{"no tokens"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gw, rt := microVMHarness(t)
			rt.OnAdmission(testutil.Reply(http.StatusUnauthorized, `{"code":"UNAUTHORIZED","message":"expired"}`))
			next := h.http.Transport
			h.http = &http.Client{Transport: routeFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case tc.sending != nil && strings.HasSuffix(r.URL.Path, "/microvm/refreshes"):
					if _, ok := r.Context().Deadline(); !ok {
						t.Error("the admission has no deadline")
					}
					return nil, tc.sending
				case tc.token != nil && strings.HasSuffix(r.URL.Path, "/v1/issue-token") && len(rt.Admissions()) > 0:
					w := httptest.NewRecorder()
					tc.token(w, r)
					resp := w.Result()
					resp.Request = r
					return resp, nil
				}
				return next.RoundTrip(r)
			})}
			r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make")
			if n := len(gw.Requests("POST", testutil.MicroVMStart)); n != 0 {
				t.Errorf("%d starts after a failed admission", n)
			}
			tc.want.check(t, r)
		})
	}
}

// A redirect is an answer like any other: the token never follows it.
func TestMicroVMExec_NoRedirect(t *testing.T) {
	h, gw, rt := microVMHarness(t)
	gw.On("POST", "{scope}/elsewhere", testutil.Reply(http.StatusNoContent, ""))
	rt.OnAdmission(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, gw.Scope()+"/elsewhere", http.StatusTemporaryRedirect)
	})
	report{exitcode.Unknown, exitcode.CodeNoUsableAnswer, http.StatusTemporaryRedirect, nil}.
		check(t, h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make"))
	if n := len(gw.Requests("POST", "{scope}/elsewhere")); n != 0 || len(rt.Starts()) != 0 {
		t.Errorf("%d redirects followed, starts %v", n, rt.Starts())
	}
}

const notStartedMsg = "the runtime reports that nothing was started in the microVM; verify before re-running a command that is not idempotent"

// The agent's own errors come inside a stream the gateway answered with 200.
// Its "nothing was started" before any event is NO_USABLE_ANSWER, and the
// message tells the user to verify; after an event the outcome is unknown.
func TestMicroVMExec_AgentErrors(t *testing.T) {
	started := testutil.Run([]byte("half"), nil, 0)[:2]
	for _, tc := range []struct {
		name   string
		events int
		code   connect.Code
		want   report
	}{
		{"nothing started", 0, connect.CodeUnavailable, report{exitcode.Unknown, exitcode.CodeNoUsableAnswer, 0, []string{notStartedMsg}}},
		{"nothing started in time", 0, connect.CodeDeadlineExceeded, report{exitcode.Unknown, exitcode.CodeNoUsableAnswer, 0, []string{notStartedMsg}}},
		{"fails before the first event", 0, connect.CodeInternal, report{exitcode.Unknown, exitcode.CodeOutcomeUnknown, 0, nil}},
		{"refuses the command", 0, connect.CodeInvalidArgument, report{exitcode.APIRefusal, "MICROVM_REFUSED", 0, []string{"oops"}}},
		{"refuses the platform", 0, connect.CodeUnauthenticated, report{exitcode.Auth, "AUTH", 0, []string{msgAgentRefused}}},
		{"denies the platform", 0, connect.CodePermissionDenied, report{exitcode.Auth, "AUTH", 0, []string{msgAgentRefused}}},
		{"breaks after an event", 2, connect.CodeUnavailable, report{exitcode.Unknown, exitcode.CodeOutcomeUnknown, 0, []string{hintMaybePaused}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, rt := microVMHarness(t)
			rt.Stream(started[:tc.events], connect.NewError(tc.code, errors.New("oops")))
			r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make")
			tc.want.check(t, r)
			if strings.Contains(r.err, "is safe") {
				t.Errorf("stderr %q calls a retry safe", r.err)
			}
		})
	}
}

// The connection of a running command is really cut, as the gateway does
// after an hour: the outcome is unknown.
func TestMicroVMExec_ConnectionCutMidRun(t *testing.T) {
	h, _, rt, fc := clockedHarness(t)
	ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", "json", "--", "make")
	fc.AwaitTimer(t, fixtureCadence)
	rt.Break(http.ErrAbortHandler)
	report{exitcode.Unknown, exitcode.CodeOutcomeUnknown, 0, []string{hintMaybePaused}}.check(t, awaitRun(t, ch))
}

// A kill whose signals the platform refuses is not confirmed: the command may
// still run, and the refusal's code does not replace OUTCOME_UNKNOWN.
func TestMicroVMExec_SignalRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		end  func(fc *testutil.FakeClock, cancel context.CancelCauseFunc)
		want string
	}{
		{"timeout", []string{"--timeout", "2s"}, func(fc *testutil.FakeClock, _ context.CancelCauseFunc) { fc.Advance(2 * time.Second) },
			"--timeout ran out"},
		{"interrupt", nil, func(_ *testutil.FakeClock, cancel context.CancelCauseFunc) { cancel(&signalCause{sig: os.Interrupt}) },
			"interrupted by"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, rt, fc := clockedHarness(t)
			rt.FailSignals(testutil.PausedOrTimeUp)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			h.ctx = ctx
			args := append([]string{"microvm", "exec", microVMInstance, "-o", "json"}, tc.args...)
			ch := runAsync(h, append(args, "--", "make")...)
			fc.AwaitTimer(t, fixtureCadence)
			tc.end(fc, cancel)
			for _, d := range []time.Duration{microvm.KillGrace, microvm.KillConfirm} {
				fc.AwaitTimer(t, d)
				fc.Advance(d)
			}
			report{exitcode.Unknown, exitcode.CodeOutcomeUnknown, http.StatusUnprocessableEntity,
				[]string{tc.want, "may still be running", "the microVM is paused or has reached its maximum run time"}}.check(t, awaitRun(t, ch))
		})
	}
}

// The login's token is in no error and no warning.
func TestMicroVMExec_NoTokenInTheOutput(t *testing.T) {
	h, _, rt, fc := clockedHarness(t)
	var token string
	rt.OnRefresh(func(w http.ResponseWriter, r *http.Request) {
		token = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		testutil.PausedOrTimeUp(w, r)
	})
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--", "make")
	fc.AwaitTimer(t, fixtureCadence)
	fc.Advance(fixtureCadence)
	fc.AwaitCreated(t, fixtureRetry, 2)
	rt.Break(http.ErrAbortHandler)
	r := awaitRun(t, ch)
	if r.code != exitcode.Unknown || !strings.Contains(r.err, "Warning: ") || !strings.Contains(r.err, "Error: ") ||
		token == "" || strings.Contains(r.out+r.err, token) {
		t.Errorf("code %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
}

func sdkClient(t *testing.T, gw *testutil.Gateway, opts ...emma.Option) *emma.Client {
	t.Helper()
	c, err := emma.New(context.Background(), append(opts, emma.WithCredentials(testutil.ClientID, testutil.ClientSecret), emma.WithBaseURL(gw.URL()))...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The client the CLI really uses, the SDK's default, gives up after five
// minutes in all: a command may run longer. Its other limits, its login and
// its refusal of redirects stay.
func TestStreamingHTTP(t *testing.T) {
	c := sdkClient(t, testutil.NewGateway(t))
	sdk := c.Gen().Broker().ClientInterface.(*broker.Client).Client.(*http.Client)
	if sdk.Timeout == 0 {
		t.Fatal("the SDK's client has no overall timeout: the copy is not needed")
	}
	before := sdk.Timeout
	hc, err := streamingHTTP(c.Gen().Broker().ClientInterface)
	if err != nil {
		t.Fatal(err)
	}
	if hc.Timeout != 0 || hc.Transport != sdk.Transport || hc.CheckRedirect == nil || sdk.Timeout != before {
		t.Errorf("copy %+v of %+v", hc, sdk)
	}
	// The client the command really calls the microVM with.
	mv, err := microVMClient(context.Background(), c, &emma.Instance{})
	if err != nil {
		t.Fatal(err)
	}
	if mv.HTTP.Timeout != 0 {
		t.Errorf("the microVM client gives up after %s", mv.HTTP.Timeout)
	}
}

// What exec cannot get from the SDK's client fails the command before
// anything is sent.
func TestMicroVMExec_NoRuntimeClient(t *testing.T) {
	gw := testutil.NewGateway(t)
	in := &emma.Instance{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := sdkClient(t, gw, emma.WithHTTPClient(gw.Client()))
	a := &App{}
	if err := a.exec(ctx, c, in, "sb-1", "true", nil, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("no scope: %v", err)
	}
	for _, ci := range []broker.ClientInterface{nil, &broker.Client{}} {
		c.Gen().Broker().ClientInterface = ci
		if err := a.exec(context.Background(), c, in, "sb-1", "true", nil, 0); err == nil || !strings.Contains(err.Error(), "does not give its HTTP client") {
			t.Errorf("%T: %v", ci, err)
		}
	}
}
