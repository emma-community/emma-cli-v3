package microvm_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// newClient is a client of a microVM behind a fake gateway, logged in as the
// SDK's client is.
func newClient(t *testing.T) (*microvm.Client, *testutil.MicroVMRuntime) {
	t.Helper()
	rt := testutil.NewMicroVMRuntime(t, testutil.NewGateway(t))
	next := rt.Client().Transport
	login := roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer token")
		return next.RoundTrip(r)
	})
	return &microvm.Client{BaseURL: rt.BaseURL(), HTTP: &http.Client{Transport: login}}, rt
}

// exec runs a command on the fake runtime's microVM.
func exec(t *testing.T, c *microvm.Client) error {
	t.Helper()
	_, err := c.Exec(context.Background(), "make", nil, &bytes.Buffer{}, &bytes.Buffer{}, microvm.ExecOptions{})
	return err
}

func TestExec(t *testing.T) {
	c, rt := newClient(t)
	rt.Stream(testutil.Run([]byte("out\n"), []byte("err\n"), 0), nil)
	var out, errBuf bytes.Buffer
	res, err := c.Exec(context.Background(), "ls", []string{"-l", "/"}, &out, &errBuf, microvm.ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !res.Exited || out.String() != "out\n" || errBuf.String() != "err\n" {
		t.Errorf("result %+v, stdout %q, stderr %q", res, out.String(), errBuf.String())
	}
	starts := rt.Starts()
	if len(starts) != 1 || starts[0].GetProcess().GetCmd() != "ls" || strings.Join(starts[0].GetProcess().GetArgs(), " ") != "-l /" ||
		starts[0].Stdin == nil || starts[0].GetStdin() {
		t.Errorf("start %v", starts)
	}
	if got := rt.Admissions(); len(got) != 1 || got[0].Body != "" {
		t.Errorf("admissions %+v, want one without a body", got)
	}
}

func TestExec_NonZeroAndPTY(t *testing.T) {
	c, rt := newClient(t)
	evs := testutil.Run(nil, nil, 3)
	pty := &process.ProcessEvent{Event: &process.ProcessEvent_Data{Data: &process.ProcessEvent_DataEvent{
		Output: &process.ProcessEvent_DataEvent_Pty{Pty: []byte("tty")}}}}
	rt.Stream(append([]*process.ProcessEvent{evs[0], testutil.KeepAlive(), pty}, evs[1:]...), nil)
	var out bytes.Buffer
	res, err := c.Exec(context.Background(), "false", nil, &out, &out, microvm.ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.Status != "exit status 3" || out.String() != "tty" {
		t.Errorf("result %+v, output %q", res, out.String())
	}
}

func TestExec_StreamBrokenAfterStart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []*process.ProcessEvent
		err    error
		out    string
	}{
		{"the agent's error", testutil.Run([]byte("part"), nil, 0)[:2], connect.NewError(connect.CodeUnavailable, errors.New("agent gone")), "part"},
		{"no end event", testutil.Run(nil, nil, 0)[:1], nil, ""},
		// The agent accepted the start and closed the stream.
		{"no event", nil, nil, ""},
	} {
		c, rt := newClient(t)
		rt.Stream(tc.events, tc.err)
		var out bytes.Buffer
		_, err := c.Exec(context.Background(), "sleep", []string{"9"}, &out, &out, microvm.ExecOptions{})
		if !errors.As(err, new(*microvm.StreamError)) || !strings.Contains(err.Error(), "outcome is unknown") || out.String() != tc.out {
			t.Errorf("%s: err %v, output %q", tc.name, err, out.String())
		}
	}
}

func TestExec_RefusedByTheAgent(t *testing.T) {
	c, rt := newClient(t)
	rt.Stream(nil, connect.NewError(connect.CodeNotFound, errors.New("no such command")))
	err := exec(t, c)
	if errors.As(err, new(*microvm.StreamError)) || connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("%T %v", err, err)
	}
}

// The agent's own end-stream error before any event, with a code that means
// nothing was forked, is a NotStartedError; the same codes after an event, or
// any other code, keep the command's outcome unknown. A message of any kind,
// a keepalive included, proves the agent took the request.
func TestExec_ServerSentNotStarted(t *testing.T) {
	start := testutil.Run(nil, nil, 0)[:1]
	keepalive := []*process.ProcessEvent{{Event: &process.ProcessEvent_Keepalive{Keepalive: &process.ProcessEvent_KeepAlive{}}}}
	withData := testutil.Run([]byte("part"), nil, 0)[:2]
	for _, tc := range []struct {
		name       string
		events     []*process.ProcessEvent
		code       connect.Code
		notStarted bool
	}{
		{"Unavailable, no event", nil, connect.CodeUnavailable, true},
		{"DeadlineExceeded, no event", nil, connect.CodeDeadlineExceeded, true},
		{"Unavailable after the start event", start, connect.CodeUnavailable, false},
		{"DeadlineExceeded after output", withData, connect.CodeDeadlineExceeded, false},
		{"Unavailable after a keepalive", keepalive, connect.CodeUnavailable, false},
		{"Internal, no event", nil, connect.CodeInternal, false},
		{"Unknown, no event", nil, connect.CodeUnknown, false},
		{"Aborted, no event", nil, connect.CodeAborted, false},
	} {
		c, rt := newClient(t)
		rt.Stream(tc.events, connect.NewError(tc.code, errors.New("agent says")))
		for range 2 { // no state is kept between runs
			err := exec(t, c)
			var ns *microvm.NotStartedError
			var se *microvm.StreamError
			if got := errors.As(err, &ns); got != tc.notStarted || errors.As(err, &se) == tc.notStarted {
				t.Errorf("%s: %T %v", tc.name, err, err)
				continue
			}
			if !connect.IsWireError(err) || connect.CodeOf(err) != tc.code {
				t.Errorf("%s: cause is not the agent's %v: %v", tc.name, tc.code, err)
			}
		}
	}
}

// What is not the agent's own frame is never its word that nothing was
// started: a cut connection and a failure of the gateway or the runtime's
// proxy leave the outcome unknown.
func TestExec_NotTheAgentsWordIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		h      http.HandlerFunc
		status int // 0: no answer
	}{
		{"connection cut", testutil.CutConnection, 0},
		{"502", testutil.ProxyFailure(http.StatusBadGateway), http.StatusBadGateway},
		{"503", testutil.ProxyFailure(http.StatusServiceUnavailable), http.StatusServiceUnavailable},
		{"redirect", status(http.StatusPermanentRedirect), http.StatusPermanentRedirect},
	} {
		c, rt := newClient(t)
		rt.OnStart(tc.h)
		err := exec(t, c)
		if !errors.As(err, new(*microvm.StreamError)) || errors.As(err, new(*microvm.NotStartedError)) || connect.IsWireError(err) {
			t.Fatalf("%s: %T %v", tc.name, err, err)
		}
		var apiErr *emma.APIError
		if got := errors.As(err, &apiErr); got != (tc.status != 0) || got && apiErr.StatusCode != tc.status {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// An admission that fails is the error itself, and nothing is started.
func TestExec_AdmissionFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		h      http.HandlerFunc
		status int // 0: no answer
	}{
		{"refused", testutil.NotPoweredOn, http.StatusUnprocessableEntity},
		{"failed", testutil.ProxyFailure(http.StatusServiceUnavailable), http.StatusServiceUnavailable},
		{"no answer", testutil.CutConnection, 0},
	} {
		c, rt := newClient(t)
		rt.OnAdmission(tc.h)
		err := exec(t, c)
		var apiErr *emma.APIError
		if got := errors.As(err, &apiErr); err == nil || got != (tc.status != 0) || got && apiErr.StatusCode != tc.status {
			t.Errorf("%s: %T %v", tc.name, err, err)
		}
		if errors.As(err, new(*microvm.StreamError)) || len(rt.Starts()) != 0 || len(rt.Admissions()) != 1 {
			t.Errorf("%s: %T %v, %d starts, %d admissions", tc.name, err, err, len(rt.Starts()), len(rt.Admissions()))
		}
	}
	if err := exec(t, &microvm.Client{BaseURL: "http://bad host"}); err == nil {
		t.Error("no error for a bad URL")
	}
}

// A cancel before the start, also one that comes with the admission's answer,
// starts nothing. The admission is bounded.
func TestExec_CancelledBeforeTheStart(t *testing.T) {
	for _, during := range []bool{false, true} {
		c, rt := newClient(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		next := c.HTTP.Transport
		c.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			if dl, ok := r.Context().Deadline(); !ok || time.Until(dl) > 2*time.Minute {
				t.Errorf("admission deadline %v, %v", dl, ok)
			}
			resp, err := next.RoundTrip(r)
			cancel()
			return resp, err
		})
		if !during {
			cancel()
		}
		_, err := c.Exec(ctx, "make", nil, &bytes.Buffer{}, &bytes.Buffer{}, microvm.ExecOptions{})
		if !errors.Is(err, context.Canceled) || errors.As(err, new(*microvm.StreamError)) || len(rt.Starts()) != 0 {
			t.Errorf("during the admission %v: %T %v, %d starts", during, err, err, len(rt.Starts()))
		}
	}
}
