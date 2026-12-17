package cli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

const (
	apiKeyRefused  = "the microVM API refused the API key"                         //nolint:gosec // an error message, not a credential
	tokenRefused   = "the microVM agent refused the access token the API returned" //nolint:gosec // an error message, not a credential
	connectNoReply = "the runtime did not answer the connect (it may have resumed the microVM); no command was started"
)

// F6: a refusal of the API key and a refusal of the access token are both
// AUTH (exit 6), and the message says which of the two it was.
func TestMicroVMError_AuthNamesTheSource(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		want    string
		notWant string
	}{
		{"API 401", &microvm.APIError{StatusCode: http.StatusUnauthorized, Message: "bad key"}, apiKeyRefused, "agent"},
		{"API 403", &microvm.APIError{StatusCode: http.StatusForbidden}, apiKeyRefused, "agent"},
		{"agent unauthenticated", connect.NewError(connect.CodeUnauthenticated, errors.New("bad token")), tokenRefused, "API key"},
		{"agent permission denied", connect.NewError(connect.CodePermissionDenied, errors.New("no")), tokenRefused, "API key"},
	} {
		err := microVMError(context.Background(), tc.err)
		if exitcode.Of(err) != exitcode.Auth {
			t.Errorf("%s: exit %d: %v", tc.name, exitcode.Of(err), err)
			continue
		}
		if msg := err.Error(); !strings.Contains(msg, tc.want) || strings.Contains(msg, tc.notWant) {
			t.Errorf("%s: message %q", tc.name, msg)
		}
	}
}

// F8: a connect that got no answer says that no command was started; the
// same words are never used for a failed start.
func TestMicroVMError_ConnectNoAnswer(t *testing.T) {
	timeout := &url.Error{Op: "Post", URL: "https://api.microvm.test/v2/sandboxes/x/connect", Err: context.DeadlineExceeded}
	dial := &url.Error{Op: "Post", URL: "https://api.microvm.test", Err: &net.OpError{Op: "dial", Err: errors.New("refused")}}
	cut := &url.Error{Op: "read", URL: "https://api.microvm.test", Err: errors.New("unexpected EOF")}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"connect timeout", timeout, true},
		{"connect dial failure", dial, true},
		{"connect answer cut", cut, true},
		{"start unavailable", connect.NewError(connect.CodeUnavailable, errors.New("reset")), false},
		{"start deadline", connect.NewError(connect.CodeDeadlineExceeded, errors.New("slow")), false},
		{"started stream broke", &microvm.StreamError{Err: errors.New("eof")}, false},
	} {
		err := microVMError(context.Background(), tc.err)
		// The connect may have resumed the microVM: that is a write, so the
		// CLI never says a retry is safe.
		if tc.want && (exitcode.Of(err) != exitcode.Unknown || exitcode.Describe(err).Code != exitcode.CodeNoUsableAnswer ||
			strings.Contains(err.Error(), "safe")) {
			t.Errorf("%s: %T %v", tc.name, err, err)
		}
		if got := strings.Contains(err.Error(), connectNoReply); got != tc.want {
			t.Errorf("%s: connect message %v, want %v: %q", tc.name, got, tc.want, err)
		}
	}
}

// timeoutRT fails every call to the runtime API as a timeout, as a network
// that never answers would.
type timeoutRT struct{ next http.RoundTripper }

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func (r timeoutRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasPrefix(req.URL.Hostname(), "api."+testutil.MicroVMDomain) {
		return nil, timeoutErr{}
	}
	return r.next.RoundTrip(req)
}

func TestMicroVMExec_ConnectNoAnswerEndToEnd(t *testing.T) {
	h, _, rt := microVMHarness(t)
	h.http.Transport = timeoutRT{next: h.http.Transport}
	r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "id")
	e := decode(t, r.err)
	if r.code != exitcode.Unknown || e["code"] != exitcode.CodeNoUsableAnswer || !strings.Contains(e["error"].(string), connectNoReply) {
		t.Fatalf("code %d, stderr %v", r.code, e)
	}
	if len(rt.Starts()) != 0 {
		t.Errorf("a command was started: %v", rt.Starts())
	}
}

// The two refusals stay distinguishable on the real path too.
func TestMicroVMExec_AuthSourcesEndToEnd(t *testing.T) {
	h, _, rt := microVMHarness(t)
	rt.OnConnect(testutil.Reply(http.StatusUnauthorized, `{"code":401,"message":"bad key"}`))
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != exitcode.Auth || !strings.Contains(r.err, apiKeyRefused) {
		t.Errorf("API key: %d %s", r.code, r.err)
	}
	h, _, rt = microVMHarness(t)
	rt.Stream(nil, connect.NewError(connect.CodeUnauthenticated, errors.New("bad token")))
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != exitcode.Auth || !strings.Contains(r.err, tokenRefused) {
		t.Errorf("token: %d %s", r.code, r.err)
	}
	// A failed start keeps its own words.
	h, _, rt = microVMHarness(t)
	rt.Stream(nil, connect.NewError(connect.CodeUnavailable, errors.New("reset")))
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); strings.Contains(r.err, connectNoReply) {
		t.Errorf("start failure used the connect message: %s", r.err)
	}
}

const notStartedMsg = "the runtime reports that nothing was started in the microVM; verify before re-running a command that is not idempotent"

// F2: the agent's own "nothing was started" before any event is exit 5 with
// the report code NO_USABLE_ANSWER, and the message tells the user to verify;
// the CLI never says that running it again is safe.
func TestMicroVMExec_NotStartedEndToEnd(t *testing.T) {
	for _, code := range []connect.Code{connect.CodeUnavailable, connect.CodeDeadlineExceeded} {
		h, _, rt := microVMHarness(t)
		rt.Stream(nil, connect.NewError(code, errors.New("the microVM is frozen")))
		r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make")
		e := decode(t, r.err)
		msg, _ := e["error"].(string)
		if r.code != exitcode.Unknown || e["code"] != exitcode.CodeNoUsableAnswer || !strings.Contains(msg, notStartedMsg) ||
			strings.Contains(msg, "retrying is safe") || strings.Contains(msg, "running it again is safe") {
			t.Errorf("%v: exit %d, stderr %v", code, r.code, e)
		}
	}
	// Plain text output too.
	h, _, rt := microVMHarness(t)
	rt.Stream(nil, connect.NewError(connect.CodeUnavailable, errors.New("the microVM is frozen")))
	if r := h.run("microvm", "exec", microVMInstance, "--", "make"); r.code != exitcode.Unknown || !strings.Contains(r.err, notStartedMsg) {
		t.Errorf("text: exit %d: %s", r.code, r.err)
	}
}

// The same codes made up by the client or sent by a proxy, or sent after the
// first event, keep the outcome unknown (OUTCOME_UNKNOWN).
func TestMicroVMExec_NotTheAgentsWordEndToEnd(t *testing.T) {
	h, _, rt := microVMHarness(t)
	rt.OnAgent(testutil.Reply(http.StatusServiceUnavailable, "unavailable"))
	r := h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make")
	if e := decode(t, r.err); r.code != exitcode.Unknown || e["code"] != exitcode.CodeOutcomeUnknown || strings.Contains(e["error"].(string), "is safe") {
		t.Errorf("proxy 503: exit %d, stderr %v", r.code, e)
	}
	h, _, rt = microVMHarness(t)
	rt.Stream(testutil.Run(nil, nil, 0)[:1], connect.NewError(connect.CodeUnavailable, errors.New("the microVM is frozen")))
	r = h.run("microvm", "exec", microVMInstance, "-o", "json", "--", "make")
	if e := decode(t, r.err); r.code != exitcode.Unknown || e["code"] != exitcode.CodeOutcomeUnknown {
		t.Errorf("after the start event: exit %d, stderr %v", r.code, e)
	}
}
