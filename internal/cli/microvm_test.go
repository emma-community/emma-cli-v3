package cli

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"connectrpc.com/connect"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

const microVMInstance = testutil.MicroVMInstanceID

// microVMHarness runs the CLI, logged in, against the fake gateway, which
// holds the microVM instance and leads to its fake runtime.
func microVMHarness(t *testing.T) (*harness, *testutil.Gateway, *testutil.MicroVMRuntime) {
	t.Helper()
	gw := testutil.NewGateway(t)
	rt := testutil.NewMicroVMRuntime(t, gw)
	gw.On("GET", "{scope}/product-instances/"+microVMInstance, testutil.Reply(http.StatusOK, "instance-microvm.json"))
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, testutil.Reply(http.StatusOK, "instance-vm-on.json"))
	h := newHarness(t)
	h.http = rt.Client()
	h.env[emma.EnvAPIURL] = gw.URL()
	h.env[emma.EnvClientID] = testutil.ClientID
	h.env[emma.EnvClientSecret] = testutil.ClientSecret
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
}

func TestMicroVMExec_JSON(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		stdout, stderr         []byte
		wantStdout, wantStderr string
	}{
		{"with output", []byte("ok\n"), []byte("w"), "ok\n", "w"},
		{"without output", nil, nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, rt := microVMHarness(t)
			rt.Stream(testutil.Run(tc.stdout, tc.stderr, 0), nil)
			r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "echo", "ok")
			if r.code != 0 || r.err != "" {
				t.Fatalf("code %d: %s", r.code, r.err)
			}
			// A key that is left out is nil here, not "".
			m := decode(t, r.out)
			if m["instanceId"] != microVMInstance || m["sandboxId"] != testutil.MicroVMID || m["exitCode"] != float64(0) ||
				m["stdout"] != tc.wantStdout || m["stderr"] != tc.wantStderr {
				t.Errorf("document %v", m)
			}
		})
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

// The sandbox names were never released, and the microVM runtime needs no
// settings of its own: neither has an alias.
func TestMicroVM_OldNamesAreUnknown(t *testing.T) {
	h, gw, _ := microVMHarness(t)
	h.login(gw, "dev")
	if r := h.run("sandbox", "exec", microVMInstance, "--", "id"); r.code != exitcode.Usage || !strings.Contains(r.err, "unknown command") {
		t.Errorf("emma sandbox: %d %s", r.code, r.err)
	}
	for _, key := range []string{"sandbox-domain", "sandbox-api-key", "microvm-domain", "microvm-api-key"} {
		if r := h.run("config", "set", key, "x"); r.code != exitcode.Usage || !strings.Contains(r.err, "want one of contour, api-url, project-group, project\n") {
			t.Errorf("config set %s: %d %s", key, r.code, r.err)
		}
	}
}

// A context that still holds the removed settings works as one without them.
func TestMicroVMExec_OldContext(t *testing.T) {
	h, gw, _ := microVMHarness(t)
	delete(h.env, emma.EnvClientSecret)
	h.login(gw, "dev")
	old, err := os.ReadFile(h.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	old = bytes.Replace(old, []byte("client-id:"), []byte("microvm-domain: old.example\n      microvm-api-key: old-key\n      client-id:"), 1)
	if err := os.WriteFile(h.cfgPath, old, 0o600); err != nil { //nolint:gosec // the test's own temp file
		t.Fatal(err)
	}
	if !bytes.Contains(old, []byte("microvm-api-key")) {
		t.Fatalf("the old config file: %s", old)
	}
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != 0 || r.out != "ok\n" || r.err != "" {
		t.Errorf("code %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
}

func TestMicroVMExec_NotLoggedIn(t *testing.T) {
	h, _, rt := microVMHarness(t)
	delete(h.env, emma.EnvClientSecret)
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != exitcode.Auth || !strings.Contains(r.err, "not logged in") {
		t.Errorf("%d %s", r.code, r.err)
	}
	if len(rt.Admissions()) != 0 {
		t.Error("the microVM was called")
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
	if len(rt.Admissions()) != 0 || len(rt.Starts()) != 0 {
		t.Error("the microVM was called")
	}
}

func TestMicroVMExec_BrokenAfterStart(t *testing.T) {
	h, _, rt := microVMHarness(t)
	rt.Stream(testutil.Run([]byte("half"), nil, 0)[:2], connect.NewError(connect.CodeUnavailable, errors.New("agent gone")))
	r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make")
	if r.code != exitcode.Unknown {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	if e := decode(t, r.err); e["code"] != exitcode.CodeOutcomeUnknown || strings.Contains(e["error"].(string), "retrying is safe") ||
		!strings.Contains(e["error"].(string), "the microVM may have paused") {
		t.Errorf("stderr %v", e)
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
