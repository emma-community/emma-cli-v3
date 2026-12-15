package cli

import (
	"bytes"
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

const microVMInstance = "00000000-0000-4000-8000-0000000005b0"

// microVMHarness runs the CLI against the fake gateway, which holds the
// microVM instance, and the fake microVM runtime, with the microVM settings
// in the environment.
func microVMHarness(t *testing.T) (*harness, *testutil.Gateway, *testutil.MicroVMRuntime) {
	t.Helper()
	gw := testutil.NewGateway(t)
	rt := testutil.NewMicroVMRuntime(t)
	gw.On("GET", "{scope}/product-instances/"+microVMInstance, testutil.Reply(http.StatusOK, "instance-microvm.json"))
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, testutil.Reply(http.StatusOK, "instance-vm-on.json"))
	h := newHarness(t)
	h.http = rt.Client(gw)
	h.env[emma.EnvAPIURL] = gw.URL()
	h.env[emma.EnvClientID] = testutil.ClientID
	h.env[emma.EnvClientSecret] = testutil.ClientSecret
	h.env[config.EnvMicroVMDomain] = testutil.MicroVMDomain
	h.env[config.EnvMicroVMAPIKey] = testutil.MicroVMAPIKey
	return h, gw, rt
}

func TestMicroVMExec_StreamsTheOutput(t *testing.T) {
	h, _, rt := microVMHarness(t)
	rt.Stream(testutil.Run([]byte("hello\n"), []byte("warn\n"), 0), nil)
	r := h.run("microvm", "exec", microVMInstance, "--", "sh", "-c", "echo hello; echo warn >&2")
	if r.code != 0 || r.out != "hello\n" || r.err != "warn\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
	starts := rt.Starts()
	if len(starts) != 1 || starts[0].GetProcess().GetCmd() != "sh" ||
		strings.Join(starts[0].GetProcess().GetArgs(), "|") != "-c|echo hello; echo warn >&2" {
		t.Errorf("start %v", starts)
	}
	if keys := rt.Keys(); len(keys) != 1 || keys[0] != testutil.MicroVMAPIKey {
		t.Errorf("connect keys %q", keys)
	}
	if strings.Contains(r.out+r.err, testutil.MicroVMAPIKey) || strings.Contains(strings.ToLower(r.out+r.err), "e2b") {
		t.Errorf("output leaks the key or the runtime's name: %q %q", r.out, r.err)
	}
}

func TestMicroVMExec_JSON(t *testing.T) {
	h, _, rt := microVMHarness(t)
	rt.Stream(testutil.Run([]byte("ok\n"), []byte("w"), 0), nil)
	r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "echo", "ok")
	if r.code != 0 || r.err != "" {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	m := decode(t, r.out)
	if m["instanceId"] != microVMInstance || m["sandboxId"] != testutil.MicroVMID || m["exitCode"] != float64(0) ||
		m["stdout"] != "ok\n" || m["stderr"] != "w" {
		t.Errorf("document %v", m)
	}
}

func TestMicroVMExec_NonZeroExit(t *testing.T) {
	h, _, rt := microVMHarness(t)
	rt.Stream(testutil.Run(nil, []byte("no such file\n"), 2), nil)
	r := h.run("microvm", "exec", microVMInstance, "--", "ls", "/nope")
	if r.code != exitcode.CommandFailed || !strings.Contains(r.err, "no such file\n") || !strings.Contains(r.err, "Error: the command exited with code 2") {
		t.Fatalf("code %d, stderr %q", r.code, r.err)
	}

	r = h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "ls", "/nope")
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

func TestMicroVMExec_KilledBySignal(t *testing.T) {
	h, _, rt := microVMHarness(t)
	evs := testutil.Run(nil, nil, -1)
	end := evs[len(evs)-1].GetEnd()
	end.Exited, end.Status, end.Error = false, "signal: killed", new("out of memory")
	rt.Stream(evs, nil)
	r := h.run("microvm", "exec", microVMInstance, "--", "big")
	if r.code != exitcode.CommandFailed || !strings.Contains(r.err, "did not exit by itself: signal: killed out of memory") {
		t.Errorf("code %d, stderr %q", r.code, r.err)
	}
}

func TestMicroVMExec_Usage(t *testing.T) {
	h, _, _ := microVMHarness(t)
	for _, args := range [][]string{
		{"microvm", "exec", microVMInstance},
		{"microvm", "exec", microVMInstance, "echo", "ok"},
		{"microvm", "exec", "--", "echo"},
		{"microvm", "exec", microVMInstance, "--"},
	} {
		if r := h.run(args...); r.code != exitcode.Usage || !strings.Contains(r.err, "want ID -- CMD") {
			t.Errorf("%v: %d %s", args, r.code, r.err)
		}
	}
	if r := h.run("microvm", "exec", "not-a-uuid", "--", "echo"); r.code != exitcode.Usage {
		t.Errorf("bad id: %d %s", r.code, r.err)
	}
}

// The feature was never released: the sandbox names are gone with no alias.
func TestMicroVM_OldNamesAreUnknown(t *testing.T) {
	h, gw, _ := microVMHarness(t)
	h.login(gw, "dev")
	if r := h.run("sandbox", "exec", microVMInstance, "--", "id"); r.code != exitcode.Usage || !strings.Contains(r.err, "unknown command") {
		t.Errorf("emma sandbox: %d %s", r.code, r.err)
	}
	for _, key := range []string{"sandbox-domain", "sandbox-api-key"} {
		if r := h.run("config", "set", key, "x"); r.code != exitcode.Usage || !strings.Contains(r.err, "microvm-domain, microvm-api-key") {
			t.Errorf("config set %s: %d %s", key, r.code, r.err)
		}
	}
	// The old environment variables no longer configure anything.
	delete(h.env, config.EnvMicroVMDomain)
	h.env["EMMA_SANDBOX_DOMAIN"] = testutil.MicroVMDomain
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != exitcode.Usage || !strings.Contains(r.err, "emma config set microvm-domain") {
		t.Errorf("EMMA_SANDBOX_DOMAIN: %d %s", r.code, r.err)
	}
}

func TestMicroVMExec_Settings(t *testing.T) {
	h, _, rt := microVMHarness(t)
	delete(h.env, config.EnvMicroVMDomain)
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != exitcode.Usage || !strings.Contains(r.err, "emma config set microvm-domain") {
		t.Errorf("no domain: %d %s", r.code, r.err)
	}
	h.env[config.EnvMicroVMDomain] = "https://microvm.test"
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != exitcode.Usage || !strings.Contains(r.err, "bare domain") {
		t.Errorf("bad domain: %d %s", r.code, r.err)
	}
	h.env[config.EnvMicroVMDomain] = testutil.MicroVMDomain
	delete(h.env, config.EnvMicroVMAPIKey)
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != exitcode.Auth || !strings.Contains(r.err, "no microVM API key") {
		t.Errorf("no key: %d %s", r.code, r.err)
	}
	if len(rt.Hosts()) != 0 {
		t.Errorf("the runtime was called: %q", rt.Hosts())
	}

	// The settings come from the context too; the environment wins.
	h.writeConfig(&config.Config{CurrentContext: "dev", Contexts: []config.Context{{
		Name: "dev", APIURL: h.env[emma.EnvAPIURL], ClientID: testutil.ClientID, ClientSecret: testutil.ClientSecret,
		MicroVMDomain: testutil.MicroVMDomain, MicroVMAPIKey: testutil.MicroVMAPIKey,
	}}})
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != 0 {
		t.Errorf("from the config: %d %s", r.code, r.err)
	}
	h.env[config.EnvMicroVMAPIKey] = "wrong"
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != exitcode.Auth || !strings.Contains(r.err, "the microVM API refused the API key") {
		t.Errorf("env wins: %d %s", r.code, r.err)
	}
	delete(h.env, emma.EnvClientSecret)
	h.writeConfig(&config.Config{})
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != exitcode.Auth || !strings.Contains(r.err, "not logged in") {
		t.Errorf("not logged in: %d %s", r.code, r.err)
	}
}

func TestMicroVMExec_NotAMicroVM(t *testing.T) {
	h, _, rt := microVMHarness(t)
	r := h.run("microvm", "exec", testutil.VMID, "-o", "json", "--", "id")
	if r.code != exitcode.APIRefusal {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	if e := decode(t, r.err); e["code"] != "NOT_A_MICROVM" || !strings.Contains(e["error"].(string), "no sandboxId attribute") {
		t.Errorf("stderr %v", e)
	}
	if len(rt.Hosts()) != 0 {
		t.Errorf("the runtime was called: %q", rt.Hosts())
	}
}

func TestMicroVMExec_RuntimeRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		connect http.HandlerFunc
		stream  error
		code    int
		report  string
	}{
		{"gone", testutil.Reply(http.StatusNotFound, `{"code":404,"message":"microVM not found"}`), nil, exitcode.APIRefusal, "NOT_FOUND"},
		{"forbidden", testutil.Reply(http.StatusForbidden, `{"code":403,"message":"no"}`), nil, exitcode.Auth, "AUTH"},
		{"runtime down", testutil.Reply(http.StatusBadGateway, ``), nil, exitcode.Unknown, "NO_USABLE_ANSWER"},
		{"unreadable success", testutil.Reply(http.StatusOK, `<html>`), nil, exitcode.Unknown, "NO_USABLE_ANSWER"},
		{"busy", testutil.Reply(http.StatusTooManyRequests, `{"code":429,"message":"slow down"}`), nil, exitcode.Unknown, "NO_USABLE_ANSWER"},
		// The agent's own word that nothing was started; the other codes before an event stay unknown.
		{"agent says nothing started", nil, connect.NewError(connect.CodeUnavailable, errors.New("reset")), exitcode.Unknown, "NO_USABLE_ANSWER"},
		{"agent fails before the first event", nil, connect.NewError(connect.CodeInternal, errors.New("oops")), exitcode.Unknown, "OUTCOME_UNKNOWN"},
		{"agent refuses", nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad cwd")), exitcode.APIRefusal, "MICROVM_REFUSED"},
		{"agent token", nil, connect.NewError(connect.CodeUnauthenticated, errors.New("bad token")), exitcode.Auth, "AUTH"},
	} {
		h, _, rt := microVMHarness(t)
		if tc.connect != nil {
			rt.OnConnect(tc.connect)
		}
		if tc.stream != nil {
			rt.Stream(nil, tc.stream)
		}
		r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "id")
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
	h, _, rt := microVMHarness(t)
	rt.Unreachable()
	r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "id")
	if e := decode(t, r.err); r.code != exitcode.Unknown || e["code"] != "NO_USABLE_ANSWER" || !strings.Contains(e["error"].(string), "retrying is safe") {
		t.Errorf("agent unreachable: %d %v", r.code, e)
	}
}

func TestMicroVMExec_BrokenAfterStart(t *testing.T) {
	h, _, rt := microVMHarness(t)
	rt.Stream(testutil.Run([]byte("half"), nil, 0)[:2], connect.NewError(connect.CodeUnavailable, errors.New("agent gone")))
	r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make")
	if r.code != exitcode.Unknown {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	if e := decode(t, r.err); e["code"] != exitcode.CodeOutcomeUnknown || strings.Contains(e["error"].(string), "retrying is safe") {
		t.Errorf("stderr %v", e)
	}
}

func TestMicroVMExec_Interrupted(t *testing.T) {
	// Ctrl-C while the command runs: it may still be running, exit 5.
	h, _, rt := microVMHarness(t)
	rt.Stream(testutil.Run([]byte("working"), nil, 0)[:2], nil)
	started := rt.Hold()
	ctx, cancel := context.WithCancelCause(context.Background())
	h.ctx = ctx
	go func() {
		<-started
		cancel(&signalCause{sig: os.Interrupt})
	}()
	r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make")
	if r.code != exitcode.Unknown || !strings.Contains(r.err, "may still be running") {
		t.Errorf("after start: code %d, stderr %s", r.code, r.err)
	}

	// Ctrl-C before anything ran: nothing to clean up, exit 130.
	h, _, _ = microVMHarness(t)
	ctx, cancel = context.WithCancelCause(context.Background())
	cancel(&signalCause{sig: os.Interrupt})
	h.ctx = ctx
	if r := h.run("microvm", "exec", microVMInstance, "--", "make"); r.code != exitcode.InterruptedSIGINT {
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

// The cap of the json and yaml documents: what a command writes past 16 MiB
// of stdout or of stderr is dropped, and the document says so.
const wantCap = 16 << 20

func TestMicroVMExec_OutputCap(t *testing.T) {
	big := func(n int) []byte { return bytes.Repeat([]byte("x"), n) }
	for _, tc := range []struct {
		name      string
		stdout    []byte
		stderr    []byte
		wantOut   int
		wantErr   int
		truncated bool
	}{
		{"under the cap", big(1 << 10), nil, 1 << 10, 0, false},
		{"exactly the cap", big(wantCap), nil, wantCap, 0, false},
		{"stdout one byte over", big(wantCap + 1), nil, wantCap, 0, true},
		{"stderr one byte over, stdout whole", big(5), big(wantCap + 1), 5, wantCap, true},
		{"both exactly at the cap", big(wantCap), big(wantCap), wantCap, wantCap, false},
	} {
		h, _, rt := microVMHarness(t)
		rt.Stream(testutil.Run(tc.stdout, tc.stderr, 0), nil)
		r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "cat")
		if r.code != 0 || r.err != "" {
			t.Errorf("%s: code %d: %.200s", tc.name, r.code, r.err)
			continue
		}
		m := decode(t, r.out)
		out, _ := m["stdout"].(string)
		errs, _ := m["stderr"].(string)
		if len(out) != tc.wantOut || len(errs) != tc.wantErr {
			t.Errorf("%s: kept %d stdout and %d stderr bytes, want %d and %d", tc.name, len(out), len(errs), tc.wantOut, tc.wantErr)
		}
		got, present := m["truncated"]
		if tc.truncated && got != true || !tc.truncated && present {
			t.Errorf("%s: truncated = %v (present %v), want %v", tc.name, got, present, tc.truncated)
		}
	}
}

func TestMicroVMExec_OutputCapYAMLAndExit(t *testing.T) {
	h, _, rt := microVMHarness(t)
	rt.Stream(testutil.Run(bytes.Repeat([]byte("x"), wantCap+1), nil, 3), nil)
	r := h.run("microvm", "exec", microVMInstance, "-o", "yaml", "--", "cat")
	// The command's own failure is still its exit code; the document is the same.
	if r.code != exitcode.CommandFailed || !strings.Contains(r.out, "truncated: true") || !strings.Contains(r.out, "exitCode: 3") {
		t.Errorf("code %d, document tail %q", r.code, r.out[max(0, len(r.out)-120):])
	}
	h, _, rt = microVMHarness(t)
	rt.Stream(testutil.Run([]byte("ok"), nil, 0), nil)
	if r := h.run("microvm", "exec", microVMInstance, "-o", "yaml", "--", "echo"); strings.Contains(r.out, "truncated") {
		t.Errorf("a whole yaml document says it is truncated: %q", r.out)
	}
}

// The table output is a stream to the terminal, not a document: no cap.
func TestMicroVMExec_StreamIsNotCapped(t *testing.T) {
	h, _, rt := microVMHarness(t)
	rt.Stream(testutil.Run(bytes.Repeat([]byte("x"), wantCap+1), nil, 0), nil)
	r := h.run("microvm", "exec", microVMInstance, "--", "cat")
	if r.code != 0 || len(r.out) != wantCap+1 {
		t.Errorf("code %d, %d bytes reached the terminal", r.code, len(r.out))
	}
}

// What the runtime says about a connect it refuses for the microVM's lifetime
// or state is kept, with what it means for the person.
func TestMicroVMExec_ConnectRefusalHints(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		report string
		want   []string
		not    string
	}{
		{"limit", 400, `{"code":400,"message":"timeout is longer than the maximum instance length"}`, "BAD_REQUEST",
			[]string{"timeout is longer than the maximum instance length", "maximum lifetime"}, "not running"},
		{"limit without a message", 400, ``, "BAD_REQUEST", []string{"Bad Request", "maximum lifetime"}, "not running"},
		{"not running", 409, `{"code":409,"message":"sandbox is not running"}`, "CONFLICT",
			[]string{"sandbox is not running", "the microVM is not running"}, "maximum lifetime"},
		{"not running without a message", 409, ``, "CONFLICT", []string{"Conflict", "the microVM is not running"}, "maximum lifetime"},
		{"not found has no hint", 404, `{"code":404,"message":"microVM not found"}`, "NOT_FOUND",
			[]string{"microVM not found"}, "maximum lifetime"},
	} {
		h, _, rt := microVMHarness(t)
		rt.OnConnect(testutil.Reply(tc.status, tc.body))
		r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "id")
		if r.code != exitcode.APIRefusal {
			t.Errorf("%s: code %d: %s", tc.name, r.code, r.err)
			continue
		}
		e := decode(t, r.err)
		msg, _ := e["error"].(string)
		if e["code"] != tc.report || strings.Contains(msg, tc.not) || strings.Contains(msg, testutil.MicroVMAPIKey) {
			t.Errorf("%s: %v", tc.name, e)
		}
		for _, w := range tc.want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: message %q lacks %q", tc.name, msg, w)
			}
		}
	}
}
