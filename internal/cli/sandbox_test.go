package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"connectrpc.com/connect"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

const sandboxInstance = "00000000-0000-4000-8000-0000000005b0"

// sandboxHarness runs the CLI against the fake gateway, which holds the
// sandbox instance, and the fake sandbox runtime, with the sandbox settings
// in the environment.
func sandboxHarness(t *testing.T) (*harness, *testutil.Gateway, *testutil.SandboxRuntime) {
	t.Helper()
	gw := testutil.NewGateway(t)
	rt := testutil.NewSandboxRuntime(t)
	gw.On("GET", "{scope}/product-instances/"+sandboxInstance, testutil.Reply(http.StatusOK, "instance-sandbox.json"))
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, testutil.Reply(http.StatusOK, "instance-vm-on.json"))
	h := newHarness(t)
	h.http = rt.Client(gw)
	h.env[emma.EnvAPIURL] = gw.URL()
	h.env[emma.EnvClientID] = testutil.ClientID
	h.env[emma.EnvClientSecret] = testutil.ClientSecret
	h.env[config.EnvSandboxDomain] = testutil.SandboxDomain
	h.env[config.EnvSandboxAPIKey] = testutil.SandboxAPIKey
	return h, gw, rt
}

func TestSandboxExec_StreamsTheOutput(t *testing.T) {
	h, _, rt := sandboxHarness(t)
	rt.Stream(testutil.Run([]byte("hello\n"), []byte("warn\n"), 0), nil)
	r := h.run("sandbox", "exec", sandboxInstance, "--", "sh", "-c", "echo hello; echo warn >&2")
	if r.code != 0 || r.out != "hello\n" || r.err != "warn\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
	starts := rt.Starts()
	if len(starts) != 1 || starts[0].GetProcess().GetCmd() != "sh" ||
		strings.Join(starts[0].GetProcess().GetArgs(), "|") != "-c|echo hello; echo warn >&2" {
		t.Errorf("start %v", starts)
	}
	if keys := rt.Keys(); len(keys) != 1 || keys[0] != testutil.SandboxAPIKey {
		t.Errorf("connect keys %q", keys)
	}
	if strings.Contains(r.out+r.err, testutil.SandboxAPIKey) || strings.Contains(strings.ToLower(r.out+r.err), "e2b") {
		t.Errorf("output leaks the key or the runtime's name: %q %q", r.out, r.err)
	}
}

func TestSandboxExec_JSON(t *testing.T) {
	h, _, rt := sandboxHarness(t)
	rt.Stream(testutil.Run([]byte("ok\n"), []byte("w"), 0), nil)
	r := h.run("sandbox", "exec", sandboxInstance, "-o", "json", "--", "echo", "ok")
	if r.code != 0 || r.err != "" {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	m := decode(t, r.out)
	if m["instanceId"] != sandboxInstance || m["sandboxId"] != testutil.SandboxID || m["exitCode"] != float64(0) ||
		m["stdout"] != "ok\n" || m["stderr"] != "w" {
		t.Errorf("document %v", m)
	}
}

func TestSandboxExec_NonZeroExit(t *testing.T) {
	h, _, rt := sandboxHarness(t)
	rt.Stream(testutil.Run(nil, []byte("no such file\n"), 2), nil)
	r := h.run("sandbox", "exec", sandboxInstance, "--", "ls", "/nope")
	if r.code != exitcode.CommandFailed || !strings.Contains(r.err, "no such file\n") || !strings.Contains(r.err, "Error: the command exited with code 2") {
		t.Fatalf("code %d, stderr %q", r.code, r.err)
	}

	r = h.run("sandbox", "exec", sandboxInstance, "-o", "json", "--", "ls", "/nope")
	if r.code != exitcode.CommandFailed {
		t.Fatalf("json: code %d", r.code)
	}
	if m := decode(t, r.out); m["exitCode"] != float64(2) || m["stderr"] != "no such file\n" {
		t.Errorf("json stdout %v", m)
	}
	e := decode(t, r.err)
	if e["code"] != "COMMAND_FAILED" || e["details"].(map[string]any)["exitCode"] != float64(2) {
		t.Errorf("json stderr %v", e)
	}
}

func TestSandboxExec_KilledBySignal(t *testing.T) {
	h, _, rt := sandboxHarness(t)
	evs := testutil.Run(nil, nil, -1)
	end := evs[len(evs)-1].GetEnd()
	end.Exited, end.Status, end.Error = false, "signal: killed", new("out of memory")
	rt.Stream(evs, nil)
	r := h.run("sandbox", "exec", sandboxInstance, "--", "big")
	if r.code != exitcode.CommandFailed || !strings.Contains(r.err, "did not exit by itself: signal: killed out of memory") {
		t.Errorf("code %d, stderr %q", r.code, r.err)
	}
}

func TestSandboxExec_Usage(t *testing.T) {
	h, _, _ := sandboxHarness(t)
	for _, args := range [][]string{
		{"sandbox", "exec", sandboxInstance},
		{"sandbox", "exec", sandboxInstance, "echo", "ok"},
		{"sandbox", "exec", "--", "echo"},
		{"sandbox", "exec", sandboxInstance, "--"},
	} {
		if r := h.run(args...); r.code != exitcode.Usage || !strings.Contains(r.err, "want ID -- CMD") {
			t.Errorf("%v: %d %s", args, r.code, r.err)
		}
	}
	if r := h.run("sandbox", "exec", "not-a-uuid", "--", "echo"); r.code != exitcode.Usage {
		t.Errorf("bad id: %d %s", r.code, r.err)
	}
}

func TestSandboxExec_Settings(t *testing.T) {
	h, _, rt := sandboxHarness(t)
	delete(h.env, config.EnvSandboxDomain)
	if r := h.run("sandbox", "exec", sandboxInstance, "--", "id"); r.code != exitcode.Usage || !strings.Contains(r.err, "emma config set sandbox-domain") {
		t.Errorf("no domain: %d %s", r.code, r.err)
	}
	h.env[config.EnvSandboxDomain] = "https://sandbox.test"
	if r := h.run("sandbox", "exec", sandboxInstance, "--", "id"); r.code != exitcode.Usage || !strings.Contains(r.err, "bare domain") {
		t.Errorf("bad domain: %d %s", r.code, r.err)
	}
	h.env[config.EnvSandboxDomain] = testutil.SandboxDomain
	delete(h.env, config.EnvSandboxAPIKey)
	if r := h.run("sandbox", "exec", sandboxInstance, "--", "id"); r.code != exitcode.Auth || !strings.Contains(r.err, "no sandbox API key") {
		t.Errorf("no key: %d %s", r.code, r.err)
	}
	if len(rt.Hosts()) != 0 {
		t.Errorf("the runtime was called: %q", rt.Hosts())
	}

	// The settings come from the context too; the environment wins.
	h.writeConfig(&config.Config{CurrentContext: "dev", Contexts: []config.Context{{
		Name: "dev", APIURL: h.env[emma.EnvAPIURL], ClientID: testutil.ClientID, ClientSecret: testutil.ClientSecret,
		SandboxDomain: testutil.SandboxDomain, SandboxAPIKey: testutil.SandboxAPIKey,
	}}})
	if r := h.run("sandbox", "exec", sandboxInstance, "--", "id"); r.code != 0 {
		t.Errorf("from the config: %d %s", r.code, r.err)
	}
	h.env[config.EnvSandboxAPIKey] = "wrong"
	if r := h.run("sandbox", "exec", sandboxInstance, "--", "id"); r.code != exitcode.Auth || !strings.Contains(r.err, "refused the sandbox API key") {
		t.Errorf("env wins: %d %s", r.code, r.err)
	}
	delete(h.env, emma.EnvClientSecret)
	h.writeConfig(&config.Config{})
	if r := h.run("sandbox", "exec", sandboxInstance, "--", "id"); r.code != exitcode.Auth || !strings.Contains(r.err, "not logged in") {
		t.Errorf("not logged in: %d %s", r.code, r.err)
	}
}

func TestSandboxExec_NotASandbox(t *testing.T) {
	h, _, rt := sandboxHarness(t)
	r := h.run("sandbox", "exec", testutil.VMID, "-o", "json", "--", "id")
	if r.code != exitcode.APIRefusal {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	if e := decode(t, r.err); e["code"] != "NOT_A_SANDBOX" || !strings.Contains(e["error"].(string), "no sandboxId attribute") {
		t.Errorf("stderr %v", e)
	}
	if len(rt.Hosts()) != 0 {
		t.Errorf("the runtime was called: %q", rt.Hosts())
	}
}

func TestSandboxExec_RuntimeRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		connect http.HandlerFunc
		stream  error
		code    int
		report  string
	}{
		{"gone", testutil.Reply(http.StatusNotFound, `{"code":404,"message":"sandbox not found"}`), nil, exitcode.APIRefusal, "NOT_FOUND"},
		{"forbidden", testutil.Reply(http.StatusForbidden, `{"code":403,"message":"no"}`), nil, exitcode.Auth, "AUTH"},
		{"runtime down", testutil.Reply(http.StatusBadGateway, ``), nil, exitcode.Unknown, "NO_USABLE_ANSWER"},
		{"unreadable success", testutil.Reply(http.StatusOK, `<html>`), nil, exitcode.Unknown, "NO_USABLE_ANSWER"},
		{"busy", testutil.Reply(http.StatusTooManyRequests, `{"code":429,"message":"slow down"}`), nil, exitcode.Unknown, "NO_USABLE_ANSWER"},
		{"agent gone before the first event", nil, connect.NewError(connect.CodeUnavailable, errors.New("reset")), exitcode.Unknown, "OUTCOME_UNKNOWN"},
		{"agent refuses", nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad cwd")), exitcode.APIRefusal, "SANDBOX_REFUSED"},
		{"agent token", nil, connect.NewError(connect.CodeUnauthenticated, errors.New("bad token")), exitcode.Auth, "AUTH"},
	} {
		h, _, rt := sandboxHarness(t)
		if tc.connect != nil {
			rt.OnConnect(tc.connect)
		}
		if tc.stream != nil {
			rt.Stream(nil, tc.stream)
		}
		r := h.run("sandbox", "exec", sandboxInstance, "-o", "json", "--", "id")
		if r.code != tc.code {
			t.Errorf("%s: code %d: %s", tc.name, r.code, r.err)
			continue
		}
		e := decode(t, r.err)
		if e["code"] != tc.report || strings.Count(e["error"].(string), "retrying is safe") > 1 {
			t.Errorf("%s: stderr %v", tc.name, e)
		}
	}

	// An agent that cannot be reached never got the command.
	h, _, rt := sandboxHarness(t)
	rt.Unreachable()
	r := h.run("sandbox", "exec", sandboxInstance, "-o", "json", "--", "id")
	if e := decode(t, r.err); r.code != exitcode.Unknown || e["code"] != "NO_USABLE_ANSWER" || !strings.Contains(e["error"].(string), "retrying is safe") {
		t.Errorf("agent unreachable: %d %v", r.code, e)
	}
}

func TestSandboxExec_BrokenAfterStart(t *testing.T) {
	h, _, rt := sandboxHarness(t)
	rt.Stream(testutil.Run([]byte("half"), nil, 0)[:2], connect.NewError(connect.CodeUnavailable, errors.New("agent gone")))
	r := h.run("sandbox", "exec", sandboxInstance, "-o", "json", "--", "make")
	if r.code != exitcode.Unknown {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	if e := decode(t, r.err); e["code"] != exitcode.CodeOutcomeUnknown || strings.Contains(e["error"].(string), "retrying is safe") {
		t.Errorf("stderr %v", e)
	}
}

func TestSandboxExec_Interrupted(t *testing.T) {
	// Ctrl-C while the command runs: it may still be running, exit 5.
	h, _, rt := sandboxHarness(t)
	rt.Stream(testutil.Run([]byte("working"), nil, 0)[:2], nil)
	started := rt.Hold()
	ctx, cancel := context.WithCancelCause(context.Background())
	h.ctx = ctx
	go func() {
		<-started
		cancel(&signalCause{sig: os.Interrupt})
	}()
	r := h.run("sandbox", "exec", sandboxInstance, "-o", "json", "--", "make")
	if r.code != exitcode.Unknown || !strings.Contains(r.err, "may still be running") {
		t.Errorf("after start: code %d, stderr %s", r.code, r.err)
	}

	// Ctrl-C before anything ran: nothing to clean up, exit 130.
	h, _, _ = sandboxHarness(t)
	ctx, cancel = context.WithCancelCause(context.Background())
	cancel(&signalCause{sig: os.Interrupt})
	h.ctx = ctx
	if r := h.run("sandbox", "exec", sandboxInstance, "--", "make"); r.code != exitcode.InterruptedSIGINT {
		t.Errorf("before start: code %d, stderr %s", r.code, r.err)
	}
}

func TestStatusCode(t *testing.T) {
	for status, want := range map[int]string{404: "NOT_FOUND", 409: "CONFLICT", 418: "IM_A_TEAPOT", 599: "UNKNOWN"} {
		if got := statusCode(status); got != want {
			t.Errorf("statusCode(%d) = %q", status, got)
		}
	}
}
