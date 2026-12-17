package microvm_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

func newClient(t *testing.T) (*microvm.Client, *testutil.MicroVMRuntime) {
	t.Helper()
	rt := testutil.NewMicroVMRuntime(t)
	gw := testutil.NewGateway(t)
	return &microvm.Client{Domain: testutil.MicroVMDomain, APIKey: testutil.MicroVMAPIKey, HTTP: rt.Client(gw)}, rt
}

func TestConnectThenExec(t *testing.T) {
	c, rt := newClient(t)
	rt.Stream(testutil.Run([]byte("out\n"), []byte("err\n"), 0), nil)
	sb, err := c.Connect(context.Background(), testutil.MicroVMID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	res, err := c.Exec(context.Background(), sb, "ls", []string{"-l", "/"}, &out, &errBuf, microvm.ExecOptions{})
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
	if keys := rt.Keys(); len(keys) != 1 || keys[0] != testutil.MicroVMAPIKey {
		t.Errorf("connect keys %q", keys)
	}
	if tokens := rt.Tokens(); len(tokens) != 1 || tokens[0] != testutil.MicroVMAccessToken {
		t.Errorf("start tokens %q", tokens)
	}
	hosts := rt.Hosts()
	if len(hosts) != 2 || hosts[0] != "api.microvm.test" || hosts[1] != "49983-"+testutil.MicroVMID+".microvm.test" {
		t.Errorf("hosts %q", hosts)
	}
}

func TestExec_NonZeroAndPTY(t *testing.T) {
	c, rt := newClient(t)
	evs := testutil.Run(nil, nil, 3)
	pty := &process.ProcessEvent{Event: &process.ProcessEvent_Data{Data: &process.ProcessEvent_DataEvent{
		Output: &process.ProcessEvent_DataEvent_Pty{Pty: []byte("tty")}}}}
	keepalive := &process.ProcessEvent{Event: &process.ProcessEvent_Keepalive{Keepalive: &process.ProcessEvent_KeepAlive{}}}
	rt.Stream(append([]*process.ProcessEvent{evs[0], keepalive, pty}, evs[1:]...), nil)
	token := testutil.MicroVMAccessToken
	var out bytes.Buffer
	res, err := c.Exec(context.Background(), &microvm.MicroVM{MicroVMID: testutil.MicroVMID, EnvdAccessToken: &token}, "false", nil, &out, &out, microvm.ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.Status != "exit status 3" || out.String() != "tty" {
		t.Errorf("result %+v, output %q", res, out.String())
	}
}

func TestExec_DomainOfTheAnswerWinsForTheAgent(t *testing.T) {
	c, rt := newClient(t)
	token, domain := testutil.MicroVMAccessToken, "edge.microvm.test" //nolint:gosec // the fake runtime's fake token
	if _, err := c.Exec(context.Background(), &microvm.MicroVM{MicroVMID: testutil.MicroVMID, EnvdAccessToken: &token, Domain: &domain},
		"true", nil, &bytes.Buffer{}, &bytes.Buffer{}, microvm.ExecOptions{}); err != nil {
		t.Fatal(err)
	}
	if hosts := rt.Hosts(); len(hosts) != 1 || hosts[0] != "49983-"+testutil.MicroVMID+".edge.microvm.test" {
		t.Errorf("hosts %q", hosts)
	}
}

func TestExec_StreamBrokenAfterStart(t *testing.T) {
	c, rt := newClient(t)
	rt.Stream(testutil.Run([]byte("part"), nil, 0)[:2], connect.NewError(connect.CodeUnavailable, errors.New("agent gone")))
	token := testutil.MicroVMAccessToken
	var out bytes.Buffer
	_, err := c.Exec(context.Background(), &microvm.MicroVM{MicroVMID: testutil.MicroVMID, EnvdAccessToken: &token}, "sleep", []string{"9"}, &out, &out, microvm.ExecOptions{})
	var se *microvm.StreamError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "outcome is unknown") || out.String() != "part" {
		t.Errorf("err %v, output %q", err, out.String())
	}

	// A stream that ends without an end event is broken too.
	rt.Stream(testutil.Run(nil, nil, 0)[:1], nil)
	if _, err := c.Exec(context.Background(), &microvm.MicroVM{MicroVMID: testutil.MicroVMID, EnvdAccessToken: &token}, "x", nil, &out, &out, microvm.ExecOptions{}); !errors.As(err, &se) {
		t.Errorf("no end event: %v", err)
	}

	// The agent accepted the start and closed the stream with no event.
	rt.Stream(nil, nil)
	if _, err := c.Exec(context.Background(), &microvm.MicroVM{MicroVMID: testutil.MicroVMID, EnvdAccessToken: &token}, "x", nil, &out, &out, microvm.ExecOptions{}); !errors.As(err, &se) {
		t.Errorf("no event: %v", err)
	}
}

func TestExec_RefusedBeforeStart(t *testing.T) {
	c, rt := newClient(t)
	_, err := c.Exec(context.Background(), &microvm.MicroVM{MicroVMID: testutil.MicroVMID}, "id", nil, &bytes.Buffer{}, &bytes.Buffer{}, microvm.ExecOptions{})
	if !microvm.IsAuth(err) || errors.As(err, new(*microvm.StreamError)) {
		t.Errorf("no token: %v", err)
	}
	rt.Stream(nil, connect.NewError(connect.CodeNotFound, errors.New("no such microVM")))
	token := testutil.MicroVMAccessToken
	_, err = c.Exec(context.Background(), &microvm.MicroVM{MicroVMID: testutil.MicroVMID, EnvdAccessToken: &token}, "id", nil, &bytes.Buffer{}, &bytes.Buffer{}, microvm.ExecOptions{})
	if microvm.IsAuth(err) || errors.As(err, new(*microvm.StreamError)) || connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("not found: %v", err)
	}
}

// exec runs a command on the fake runtime's microVM.
func exec(t *testing.T, c *microvm.Client) error {
	t.Helper()
	token := testutil.MicroVMAccessToken
	_, err := c.Exec(context.Background(), &microvm.MicroVM{MicroVMID: testutil.MicroVMID, EnvdAccessToken: &token}, "make", nil, &bytes.Buffer{}, &bytes.Buffer{}, microvm.ExecOptions{})
	return err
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

// What the client makes up for a failure of the transport is never the
// agent's word: a connection cut before any answer and a proxy's plain 502 or
// 503 are both made up by the client (Unavailable for the proxy, Unavailable
// or Canceled for a reset, depending on the platform), and both leave the
// outcome unknown.
func TestExec_NotTheAgentsWordIsUnknown(t *testing.T) {
	cut := func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}
	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
		code connect.Code // 0: any code, the client chooses it
	}{
		{"connection cut", cut, 0},
		{"proxy 502", testutil.Reply(http.StatusBadGateway, "the agent is frozen; Unavailable"), connect.CodeUnavailable},
		{"proxy 503", testutil.Reply(http.StatusServiceUnavailable, "the agent is frozen; Unavailable"), connect.CodeUnavailable},
	} {
		c, rt := newClient(t)
		rt.OnAgent(tc.h)
		err := exec(t, c)
		var se *microvm.StreamError
		if !errors.As(err, &se) || errors.As(err, new(*microvm.NotStartedError)) {
			t.Fatalf("%s: %T %v", tc.name, err, err)
		}
		if connect.IsWireError(err) || (tc.code != 0 && connect.CodeOf(err) != tc.code) {
			t.Errorf("%s: want a client-made error (code %v), got wire=%v code=%v: %v", tc.name, tc.code, connect.IsWireError(err), connect.CodeOf(err), err)
		}
	}
}

// The failure of the start request itself (here a context cancelled before it
// was sent; connect-go reports transport failures at the first Receive) goes
// through the same classification: never "nothing was started".
func TestExec_CancelledBeforeTheStartIsUnknown(t *testing.T) {
	c, rt := newClient(t)
	rt.Stream(nil, connect.NewWireError(connect.CodeUnavailable, errors.New("agent says")))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	token := testutil.MicroVMAccessToken
	_, err := c.Exec(ctx, &microvm.MicroVM{MicroVMID: testutil.MicroVMID, EnvdAccessToken: &token}, "make", nil, &bytes.Buffer{}, &bytes.Buffer{}, microvm.ExecOptions{})
	var se *microvm.StreamError
	if !errors.As(err, &se) || errors.As(err, new(*microvm.NotStartedError)) || !errors.Is(err, context.Canceled) {
		t.Errorf("%T %v", err, err)
	}
}

func TestConnect_Refusals(t *testing.T) {
	c, rt := newClient(t)
	_, err := c.Connect(context.Background(), "gone", 0)
	var apiErr *microvm.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound || !strings.Contains(err.Error(), "doesn't exist") || microvm.IsAuth(err) {
		t.Errorf("unknown microVM: %v", err)
	}

	c.APIKey = "wrong"
	if _, err := c.Connect(context.Background(), testutil.MicroVMID, 0); !microvm.IsAuth(err) {
		t.Errorf("wrong key: %v", err)
	}

	rt.OnConnect(testutil.Reply(http.StatusCreated, `{"sandboxID":"`+testutil.MicroVMID+`"}`))
	if sb, err := c.Connect(context.Background(), testutil.MicroVMID, 0); err != nil || sb.MicroVMID != testutil.MicroVMID || sb.EnvdAccessToken != nil {
		t.Errorf("resumed: %+v %v", sb, err)
	}

	rt.OnConnect(testutil.Reply(http.StatusOK, `<html>`))
	if _, err := c.Connect(context.Background(), testutil.MicroVMID, 0); !errors.As(err, &apiErr) || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("unreadable: %v", err)
	}

	rt.OnConnect(testutil.Reply(http.StatusOK, `{}`))
	if _, err := c.Connect(context.Background(), testutil.MicroVMID, 0); !errors.As(err, &apiErr) || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("no microVM id: %v", err)
	}

	// A redirect is not followed: the key would go to another host.
	rt.OnConnect(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/steal", http.StatusTemporaryRedirect)
	})
	if _, err := c.Connect(context.Background(), testutil.MicroVMID, 0); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTemporaryRedirect {
		t.Errorf("redirect: %v", err)
	}
	if hosts := rt.Hosts(); hosts[len(hosts)-1] != "api.microvm.test" {
		t.Errorf("followed the redirect: %q", hosts)
	}

	rt.OnConnect(testutil.Reply(http.StatusBadGateway, ``))
	if _, err := c.Connect(context.Background(), testutil.MicroVMID, 0); err == nil || err.Error() != "microVM API answered 502" {
		t.Errorf("bare 502: %v", err)
	}
}

type failing struct{}

func (failing) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

func TestConnect_NoAnswer(t *testing.T) {
	c := &microvm.Client{Domain: testutil.MicroVMDomain, APIKey: "k", HTTP: &http.Client{Transport: failing{}}}
	if _, err := c.Connect(context.Background(), "x", 0); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("no answer: %v", err)
	}
	if _, err := (&microvm.Client{Domain: "bad domain"}).Connect(context.Background(), "x", 0); err == nil {
		t.Error("no error for a bad URL")
	}
}

func TestValidDomain(t *testing.T) {
	for d, want := range map[string]bool{
		"microvm.example.com": true, "localhost": true,
		"": false, "https://microvm.example.com": false, "microvm.example.com/x": false,
		"microvm.example.com:443": false, ".example.com": false, "example.com.": false, "a b": false,
	} {
		if got := microvm.ValidDomain(d); got != want {
			t.Errorf("ValidDomain(%q) = %v", d, got)
		}
	}
}

func TestIsAuth(t *testing.T) {
	if microvm.IsAuth(errors.New("x")) || !microvm.IsAuth(&microvm.APIError{StatusCode: 403}) ||
		!microvm.IsAuth(connect.NewError(connect.CodePermissionDenied, nil)) {
		t.Error("IsAuth")
	}
}

// TestConnectDecodesRuntimeWireBody pins the runtime's own key names: the
// e2b runtime answers a connect with api.Sandbox, whose ID is "sandboxID".
func TestConnectDecodesRuntimeWireBody(t *testing.T) {
	const golden = `{"sandboxID":"isb7x2k9q0abc","templateID":"base","clientID":"00000000",` +
		`"envdVersion":"0.2.0","envdAccessToken":"envd-token-456","domain":"edge.microvm.test"}`
	c, rt := newClient(t)
	rt.OnConnect(testutil.Reply(http.StatusOK, golden))
	vm, err := c.Connect(context.Background(), "isb7x2k9q0abc", 0)
	if err != nil {
		t.Fatal(err)
	}
	if vm.MicroVMID != "isb7x2k9q0abc" {
		t.Errorf("id %q", vm.MicroVMID)
	}
	if vm.EnvdAccessToken == nil || *vm.EnvdAccessToken != "envd-token-456" {
		t.Errorf("token %v", vm.EnvdAccessToken)
	}
	if vm.Domain == nil || *vm.Domain != "edge.microvm.test" {
		t.Errorf("domain %v", vm.Domain)
	}
}
