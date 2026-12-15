package sandbox_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/emma-community/emma-cli-v3/internal/sandbox"
	"github.com/emma-community/emma-cli-v3/internal/sandbox/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

func newClient(t *testing.T) (*sandbox.Client, *testutil.SandboxRuntime) {
	t.Helper()
	rt := testutil.NewSandboxRuntime(t)
	gw := testutil.NewGateway(t)
	return &sandbox.Client{Domain: testutil.SandboxDomain, APIKey: testutil.SandboxAPIKey, HTTP: rt.Client(gw)}, rt
}

func TestConnectThenExec(t *testing.T) {
	c, rt := newClient(t)
	rt.Stream(testutil.Run([]byte("out\n"), []byte("err\n"), 0), nil)
	sb, err := c.Connect(context.Background(), testutil.SandboxID)
	if err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	res, err := c.Exec(context.Background(), sb, "ls", []string{"-l", "/"}, &out, &errBuf)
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
	if keys := rt.Keys(); len(keys) != 1 || keys[0] != testutil.SandboxAPIKey {
		t.Errorf("connect keys %q", keys)
	}
	if tokens := rt.Tokens(); len(tokens) != 1 || tokens[0] != testutil.SandboxAccessToken {
		t.Errorf("start tokens %q", tokens)
	}
	hosts := rt.Hosts()
	if len(hosts) != 2 || hosts[0] != "api.sandbox.test" || hosts[1] != "49983-"+testutil.SandboxID+".sandbox.test" {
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
	token := testutil.SandboxAccessToken
	var out bytes.Buffer
	res, err := c.Exec(context.Background(), &sandbox.Sandbox{SandboxID: testutil.SandboxID, EnvdAccessToken: &token}, "false", nil, &out, &out)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.Status != "exit status 3" || out.String() != "tty" {
		t.Errorf("result %+v, output %q", res, out.String())
	}
}

func TestExec_DomainOfTheAnswerWinsForTheAgent(t *testing.T) {
	c, rt := newClient(t)
	token, domain := testutil.SandboxAccessToken, "edge.sandbox.test" //nolint:gosec // the fake runtime's fake token
	if _, err := c.Exec(context.Background(), &sandbox.Sandbox{SandboxID: testutil.SandboxID, EnvdAccessToken: &token, Domain: &domain},
		"true", nil, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if hosts := rt.Hosts(); len(hosts) != 1 || hosts[0] != "49983-"+testutil.SandboxID+".edge.sandbox.test" {
		t.Errorf("hosts %q", hosts)
	}
}

func TestExec_StreamBrokenAfterStart(t *testing.T) {
	c, rt := newClient(t)
	rt.Stream(testutil.Run([]byte("part"), nil, 0)[:2], connect.NewError(connect.CodeUnavailable, errors.New("agent gone")))
	token := testutil.SandboxAccessToken
	var out bytes.Buffer
	_, err := c.Exec(context.Background(), &sandbox.Sandbox{SandboxID: testutil.SandboxID, EnvdAccessToken: &token}, "sleep", []string{"9"}, &out, &out)
	var se *sandbox.StreamError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "outcome is unknown") || out.String() != "part" {
		t.Errorf("err %v, output %q", err, out.String())
	}

	// A stream that ends without an end event is broken too.
	rt.Stream(testutil.Run(nil, nil, 0)[:1], nil)
	if _, err := c.Exec(context.Background(), &sandbox.Sandbox{SandboxID: testutil.SandboxID, EnvdAccessToken: &token}, "x", nil, &out, &out); !errors.As(err, &se) {
		t.Errorf("no end event: %v", err)
	}

	// The agent accepted the start and closed the stream with no event.
	rt.Stream(nil, nil)
	if _, err := c.Exec(context.Background(), &sandbox.Sandbox{SandboxID: testutil.SandboxID, EnvdAccessToken: &token}, "x", nil, &out, &out); !errors.As(err, &se) {
		t.Errorf("no event: %v", err)
	}
}

func TestExec_RefusedBeforeStart(t *testing.T) {
	c, rt := newClient(t)
	_, err := c.Exec(context.Background(), &sandbox.Sandbox{SandboxID: testutil.SandboxID}, "id", nil, &bytes.Buffer{}, &bytes.Buffer{})
	if !sandbox.IsAuth(err) || errors.As(err, new(*sandbox.StreamError)) {
		t.Errorf("no token: %v", err)
	}
	rt.Stream(nil, connect.NewError(connect.CodeNotFound, errors.New("no such sandbox")))
	token := testutil.SandboxAccessToken
	_, err = c.Exec(context.Background(), &sandbox.Sandbox{SandboxID: testutil.SandboxID, EnvdAccessToken: &token}, "id", nil, &bytes.Buffer{}, &bytes.Buffer{})
	if sandbox.IsAuth(err) || errors.As(err, new(*sandbox.StreamError)) || connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("not found: %v", err)
	}
}

func TestConnect_Refusals(t *testing.T) {
	c, rt := newClient(t)
	_, err := c.Connect(context.Background(), "gone")
	var apiErr *sandbox.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound || !strings.Contains(err.Error(), "doesn't exist") || sandbox.IsAuth(err) {
		t.Errorf("unknown sandbox: %v", err)
	}

	c.APIKey = "wrong"
	if _, err := c.Connect(context.Background(), testutil.SandboxID); !sandbox.IsAuth(err) {
		t.Errorf("wrong key: %v", err)
	}

	rt.OnConnect(testutil.Reply(http.StatusCreated, `{"sandboxID":"`+testutil.SandboxID+`"}`))
	if sb, err := c.Connect(context.Background(), testutil.SandboxID); err != nil || sb.SandboxID != testutil.SandboxID || sb.EnvdAccessToken != nil {
		t.Errorf("resumed: %+v %v", sb, err)
	}

	rt.OnConnect(testutil.Reply(http.StatusOK, `<html>`))
	if _, err := c.Connect(context.Background(), testutil.SandboxID); !errors.As(err, &apiErr) || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("unreadable: %v", err)
	}

	rt.OnConnect(testutil.Reply(http.StatusOK, `{}`))
	if _, err := c.Connect(context.Background(), testutil.SandboxID); !errors.As(err, &apiErr) || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("no sandbox id: %v", err)
	}

	// A redirect is not followed: the key would go to another host.
	rt.OnConnect(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/steal", http.StatusTemporaryRedirect)
	})
	if _, err := c.Connect(context.Background(), testutil.SandboxID); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTemporaryRedirect {
		t.Errorf("redirect: %v", err)
	}
	if hosts := rt.Hosts(); hosts[len(hosts)-1] != "api.sandbox.test" {
		t.Errorf("followed the redirect: %q", hosts)
	}

	rt.OnConnect(testutil.Reply(http.StatusBadGateway, ``))
	if _, err := c.Connect(context.Background(), testutil.SandboxID); err == nil || err.Error() != "sandbox API answered 502" {
		t.Errorf("bare 502: %v", err)
	}
}

type failing struct{}

func (failing) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

func TestConnect_NoAnswer(t *testing.T) {
	c := &sandbox.Client{Domain: testutil.SandboxDomain, APIKey: "k", HTTP: &http.Client{Transport: failing{}}}
	if _, err := c.Connect(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("no answer: %v", err)
	}
	if _, err := (&sandbox.Client{Domain: "bad domain"}).Connect(context.Background(), "x"); err == nil {
		t.Error("no error for a bad URL")
	}
}

func TestValidDomain(t *testing.T) {
	for d, want := range map[string]bool{
		"sandbox.example.com": true, "localhost": true,
		"": false, "https://sandbox.example.com": false, "sandbox.example.com/x": false,
		"sandbox.example.com:443": false, ".example.com": false, "example.com.": false, "a b": false,
	} {
		if got := sandbox.ValidDomain(d); got != want {
			t.Errorf("ValidDomain(%q) = %v", d, got)
		}
	}
}

func TestIsAuth(t *testing.T) {
	if sandbox.IsAuth(errors.New("x")) || !sandbox.IsAuth(&sandbox.APIError{StatusCode: 403}) ||
		!sandbox.IsAuth(connect.NewError(connect.CodePermissionDenied, nil)) {
		t.Error("IsAuth")
	}
}
