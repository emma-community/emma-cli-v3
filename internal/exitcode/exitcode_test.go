package exitcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

func apiErr(status int, path string) *emma.APIError {
	return &emma.APIError{StatusCode: status, Code: "CODE", Message: "m", Method: "GET", Path: path}
}

func TestOf(t *testing.T) {
	reason := "WAIT_TIMEOUT"
	failed := &emma.OrderFailedError{Order: &emma.OrderProgress{Status: "failed", StatusReason: &reason}}
	placement := func(outcome error) error {
		return &emma.PlacementError{Outcome: outcome, IdempotencyKey: uuid.New(), Err: context.DeadlineExceeded}
	}
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, OK},
		{"usage", Usagef("bad %s", "flag"), Usage},
		{"plain error", errors.New("cobra: unknown flag"), Usage},
		{"api 400", apiErr(400, "/v2/products"), APIRefusal},
		{"api 404 wrapped", fmt.Errorf("%w: %w", emma.ErrPlanGone, apiErr(404, "/v2/plans/x")), APIRefusal},
		{"api 409", apiErr(409, "/v2/orders"), APIRefusal},
		{"api 422", apiErr(422, "/v2/orders"), APIRefusal},
		{"refused", fmt.Errorf("apply: %w", &RefusedError{Code: "PLAN_NOT_EXECUTABLE", Msg: "m"}), APIRefusal},
		{"state", fmt.Errorf("pause: %w", &StateError{Code: "INSTANCE_NOT_IN_TARGET_STATE", Msg: "m"}), OrderFailed},
		{"order failed", failed, OrderFailed},
		{"order failed sentinel", fmt.Errorf("x: %w", emma.ErrOrderFailed), OrderFailed},
		{"partial failure", &emma.OrderFailedError{Order: &emma.OrderProgress{Status: "PARTIAL_FAILURE"}}, OrderFailed},
		{"deadline", fmt.Errorf("emma: waiting for order: %w", context.DeadlineExceeded), Timeout},
		{"outcome unknown", placement(emma.ErrOutcomeUnknown), Unknown},
		{"possibly placed", placement(emma.ErrPossiblyPlaced), Unknown},
		{"replay conflict", placement(emma.ErrReplayConflict), Unknown},
		{"bare sentinel", emma.ErrOutcomeUnknown, Unknown},
		{"api 500", apiErr(500, "/v2/products"), Unknown},
		{"api 502", apiErr(502, "/v2/products"), Unknown},
		{"transport", &url.Error{Op: "Get", URL: "https://x", Err: errors.New("connection refused")}, Unknown},
		{"net error", &net.OpError{Op: "dial", Err: errors.New("refused")}, Unknown},
		{"local file error", &fs.PathError{Op: "open", Path: "/x", Err: syscall.EACCES}, Usage},
		{"api 401", apiErr(401, "/v2/products"), Auth},
		{"api 403", apiErr(403, "/v2/products"), Auth},
		{"issue token 400", apiErr(400, "/external/v1/issue-token"), Auth},
		{"refresh token 404", apiErr(404, "/external/v1/refresh-token"), Auth},
		{"issue token 503", apiErr(503, "/external/v1/issue-token"), Unknown},
		{"no credentials", emma.ErrNoCredentials, Auth},
		{"token claims", fmt.Errorf("%w: not a JWT", emma.ErrTokenClaims), Auth},
		{"project not listed", fmt.Errorf("%w: p", emma.ErrProjectNotListed), Auth},
		{"project not found", fmt.Errorf("%w: p: %w", emma.ErrProjectNotListed, apiErr(404, "/v2/companies/c/projects/p")), Auth},
		{"project required", fmt.Errorf("%w: set a project", emma.ErrProjectRequired), Usage},
		{"auth error", &AuthError{Err: errors.New("not logged in")}, Auth},
		{"command failed", fmt.Errorf("exec: %w", &CommandError{ExitCode: 2}), CommandFailed},
		{"command outcome unknown", &OutcomeUnknownError{Msg: "m", Err: errors.New("stream broke")}, Unknown},
		{"no answer of another service", &NoAnswerError{Err: errors.New("microVM agent: unavailable")}, Unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Of(tt.err); got != tt.want {
				t.Errorf("Of(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}

func TestDescribe_APIError(t *testing.T) {
	e := apiErr(403, "/v2/products")
	e.Code, e.Details = "FORBIDDEN", json.RawMessage(`{"reason":"ERR_X"}`)
	r := Describe(fmt.Errorf("listing: %w", e))
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"error":"listing: emma: GET /v2/products: HTTP 403 FORBIDDEN: m","status":403,"code":"FORBIDDEN","details":{"reason":"ERR_X"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestDescribe_NoAPIAnswer(t *testing.T) {
	b, _ := json.Marshal(Describe(Usagef("--output: unknown format %q", "xml")))
	want := `{"error":"--output: unknown format \"xml\"","status":null,"code":"USAGE","details":null}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	if got := Describe(&AuthError{Err: errors.New("x")}).Code; got != "AUTH" {
		t.Errorf("code %q", got)
	}
	if got := Describe(context.DeadlineExceeded).Code; got != "TIMEOUT" {
		t.Errorf("code %q", got)
	}
}

func TestDescribe_Command(t *testing.T) {
	b, _ := json.Marshal(Describe(&CommandError{ExitCode: 3, Status: "exit status 3"}))
	want := `{"error":"the command exited with code 3","status":null,"code":"COMMAND_FAILED","details":{"exitCode":3,"status":"exit status 3"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	if got := (&CommandError{ExitCode: -1, Status: "signal: killed"}).Error(); got != "the command did not exit by itself: signal: killed" {
		t.Errorf("signal: %q", got)
	}
	// A command that may have run is not "nothing was written".
	r := Describe(&OutcomeUnknownError{Msg: "the command was started, its outcome is unknown: x", Err: errors.New("x")})
	if r.Code != CodeOutcomeUnknown || NoWrite(&OutcomeUnknownError{}) {
		t.Errorf("outcome unknown: %+v", r)
	}
	if !errors.Is(&OutcomeUnknownError{Err: context.Canceled}, context.Canceled) {
		t.Error("OutcomeUnknownError does not unwrap")
	}
	if got := Describe(&NoAnswerError{Err: errors.New("x")}).Code; got != CodeNoUsableAnswer {
		t.Errorf("no answer: %q", got)
	}
}

func TestDescribe_Refused(t *testing.T) {
	err := fmt.Errorf("apply: %w", &RefusedError{Code: "PLAN_NOT_EXECUTABLE", Msg: "cannot be ordered", Details: map[string]any{"planId": "p"}})
	b, _ := json.Marshal(Describe(err))
	want := `{"error":"apply: cannot be ordered","status":null,"code":"PLAN_NOT_EXECUTABLE","details":{"planId":"p"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestDescribe_State(t *testing.T) {
	err := fmt.Errorf("pause: %w", &StateError{Code: "INSTANCE_NOT_IN_TARGET_STATE", Msg: "still running", Details: map[string]any{"state": "POWERED_ON"}})
	b, _ := json.Marshal(Describe(err))
	want := `{"error":"pause: still running","status":null,"code":"INSTANCE_NOT_IN_TARGET_STATE","details":{"state":"POWERED_ON"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestDescribe_Placement(t *testing.T) {
	key := uuid.New()
	cause := apiErr(503, "/v2/orders")
	r := Describe(&emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: key, Err: cause})
	d, ok := r.Details.(map[string]any)
	if !ok || d["idempotencyKey"] != key.String() || d["outcome"] != emma.ErrOutcomeUnknown.Error() {
		t.Errorf("details %v", r.Details)
	}
	if r.Status == nil || *r.Status != 503 {
		t.Errorf("status %v", r.Status)
	}
	r = Describe(&emma.PlacementError{IdempotencyKey: key})
	if d := r.Details.(map[string]any); d["outcome"] != nil {
		t.Errorf("outcome without sentinel: %v", d)
	}
}

func TestDescribe_OrderFailed(t *testing.T) {
	reason := "WAIT_TIMEOUT"
	id := uuid.New()
	r := Describe(&emma.OrderFailedError{Order: &emma.OrderProgress{OrderId: id, Status: "failed", StatusReason: &reason}})
	d := r.Details.(map[string]any)
	if r.Code != "ORDER_FAILED" || d["status"] != "failed" || d["statusReason"] != reason || d["orderId"] != id {
		t.Errorf("report %+v", r)
	}
	r = Describe(&emma.OrderFailedError{Order: &emma.OrderProgress{OrderId: id, Status: "PARTIAL_FAILURE"}})
	if _, ok := r.Details.(map[string]any)["statusReason"]; ok {
		t.Error("statusReason without a reason")
	}
}

// TestOf_InterruptByPhase (CLI-1 AC1, D2): what an interrupt exits with
// depends on how far the command got, not only on the signal.
func TestOf_InterruptByPhase(t *testing.T) {
	id := uuid.New()
	for _, tt := range []struct {
		name  string
		phase Phase
		sig   os.Signal
		want  int
	}{
		{"before write SIGINT", BeforeWrite, os.Interrupt, InterruptedSIGINT},
		{"before write SIGTERM", BeforeWrite, syscall.SIGTERM, InterruptedSIGTERM},
		{"writing SIGINT", Writing, os.Interrupt, Unknown},
		{"writing SIGTERM", Writing, syscall.SIGTERM, Unknown},
		{"waiting SIGINT", Waiting, os.Interrupt, Timeout},
		{"waiting SIGTERM", Waiting, syscall.SIGTERM, Timeout},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := fmt.Errorf("cmd: %w", &InterruptedError{Signal: tt.sig, Phase: tt.phase, OrderID: id, Msg: "interrupted", Err: context.Canceled})
			if got := Of(err); got != tt.want {
				t.Errorf("Of = %d, want %d", got, tt.want)
			}
		})
	}
	if InterruptedSIGINT != 130 || InterruptedSIGTERM != 143 {
		t.Errorf("signal exits are %d and %d, want 130 and 143", InterruptedSIGINT, InterruptedSIGTERM)
	}
	// A placement error outranks an interrupt: the write may be in flight.
	placed := errors.Join(&InterruptedError{Phase: BeforeWrite, Err: context.Canceled},
		&emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: uuid.New(), Err: context.Canceled})
	if got := Of(placed); got != Unknown {
		t.Errorf("placement under an interrupt exits %d, want %d", got, Unknown)
	}
	if got := Of(fmt.Errorf("x: %w", context.Canceled)); got != InterruptedSIGINT {
		t.Errorf("a bare cancellation exits %d, want %d", got, InterruptedSIGINT)
	}
}

func TestDescribe_Interrupted(t *testing.T) {
	id := uuid.New()
	r := Describe(&InterruptedError{Phase: BeforeWrite, Signal: syscall.SIGTERM, Msg: "nothing was ordered", Err: context.Canceled})
	if r.Code != "INTERRUPTED" || r.Details != nil {
		t.Errorf("before a write: %+v", r)
	}
	r = Describe(&InterruptedError{Phase: Waiting, OrderID: id, Msg: "m", Err: context.Canceled})
	d, _ := r.Details.(map[string]any)
	if d["orderId"] != id {
		t.Errorf("a wait interrupt must report the order: %+v", r)
	}
}

// TestOf_AcceptStalled (CLI-2, D3): accept_failed past the grace is exit 4
// with its own code and the order, never exit 3.
func TestOf_AcceptStalled(t *testing.T) {
	id := uuid.New()
	err := fmt.Errorf("wait: %w", &PendingError{Code: CodeAcceptStalled, Msg: "stalled",
		Details: map[string]any{"orderId": id, "status": "accept_failed"}, Err: emma.ErrAcceptStalled})
	if got := Of(err); got != Timeout {
		t.Fatalf("Of = %d, want %d", got, Timeout)
	}
	r := Describe(err)
	d, _ := r.Details.(map[string]any)
	if r.Code != "ORDER_ACCEPT_STALLED" || d["orderId"] != id || d["status"] != "accept_failed" {
		t.Errorf("report %+v", r)
	}
	if got := Of(fmt.Errorf("x: %w", emma.ErrAcceptStalled)); got != Timeout {
		t.Errorf("the bare sentinel exits %d, want %d", got, Timeout)
	}
}

// TestOf_UndecodableReadIsNoAnswer (CLI-1 AC2): an answer that cannot be
// read from a read is exit 5, "retrying is safe", not a usage error.
func TestOf_UndecodableReadIsNoAnswer(t *testing.T) {
	err := fmt.Errorf("list: %w", &emma.DecodeError{Source: "api", Op: "GET /v2/products", Err: errors.New("invalid character '<'")})
	if got := Of(err); got != Unknown {
		t.Fatalf("Of = %d, want %d", got, Unknown)
	}
	if !NoWrite(err) {
		t.Error("a read wrote nothing")
	}
	if r := Describe(err); r.Code != CodeNoUsableAnswer {
		t.Errorf("code %q, want %s", r.Code, CodeNoUsableAnswer)
	}
	if msg := (&NoAnswerError{Err: err}).Error(); !strings.Contains(msg, "retrying is safe") {
		t.Errorf("message %q", msg)
	}
	html := &emma.APIError{StatusCode: 502, Code: "UNKNOWN", Message: "bad gateway", BodyPreview: "<html>502</html>"}
	if got := Of(html); got != Unknown || Describe(html).Code != CodeNoUsableAnswer {
		t.Errorf("an HTML 502 exits %d with code %q", got, Describe(html).Code)
	}
}

func TestOf_UndecodableTokenIsAuth(t *testing.T) {
	err := fmt.Errorf("login: %w", &emma.DecodeError{Source: "token", Op: "POST /v1/issue-token", Err: errors.New("eof")})
	if got := Of(err); got != Auth {
		t.Errorf("Of = %d, want %d", got, Auth)
	}
}

// TestOf_UndecodableWriteIsUnknownWithKey: a write whose answer cannot be
// read may have happened, so it keeps its key and is not "retrying is safe".
func TestOf_UndecodableWriteIsUnknownWithKey(t *testing.T) {
	key := uuid.New()
	err := &emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: key,
		Err: &emma.DecodeError{Source: "api", Op: "POST orders", Err: errors.New("eof")}}
	if Of(err) != Unknown || NoWrite(err) {
		t.Fatalf("Of = %d, NoWrite = %v", Of(err), NoWrite(err))
	}
	r := Describe(err)
	d, _ := r.Details.(map[string]any)
	if r.Code == CodeNoUsableAnswer || d["idempotencyKey"] != key.String() {
		t.Errorf("report %+v", r)
	}
}

// TestOf_PlanFileSyntaxStaysUsage [guard]: a local parse error is still the
// user's to fix, not an unreadable API answer.
func TestOf_PlanFileSyntaxStaysUsage(t *testing.T) {
	var v any
	err := json.Unmarshal([]byte("{nope"), &v)
	if got := Of(fmt.Errorf("plan file: %w", err)); got != Usage {
		t.Errorf("Of = %d, want %d", got, Usage)
	}
}

func TestOf_RetryableStatuses(t *testing.T) {
	for _, status := range []int{408, 425, 429} {
		if got := Of(apiErr(status, "/v2/orders")); got != Unknown {
			t.Errorf("api %d exits %d, want %d", status, got, Unknown)
		}
		if got := Of(apiErr(status, "/external/v1/issue-token")); got != Unknown {
			t.Errorf("issue-token %d exits %d, want %d", status, got, Unknown)
		}
	}
	if got := Of(apiErr(400, "/external/v1/issue-token")); got != Auth {
		t.Errorf("issue-token 400 exits %d, want %d", got, Auth)
	}
	if got := Of(apiErr(404, "/v2/products")); got != APIRefusal {
		t.Errorf("api 404 exits %d, want %d", got, APIRefusal)
	}
}

// TestOf_TokenDeadlineIsNoAnswer: the HTTP client's deadline on the token
// call is no answer (exit 5); a wait's own deadline stays exit 4.
func TestOf_TokenDeadlineIsNoAnswer(t *testing.T) {
	tokenErr := &url.Error{Op: "Post", URL: "https://x/v1/issue-token", Err: context.DeadlineExceeded}
	if got := Of(fmt.Errorf("emma: POST: %w", tokenErr)); got != Unknown {
		t.Errorf("token deadline exits %d, want %d", got, Unknown)
	}
	if got := Of(fmt.Errorf("waiting: %w", context.DeadlineExceeded)); got != Timeout {
		t.Errorf("wait deadline exits %d, want %d", got, Timeout)
	}
}

func TestOf_RetryAfterSeconds(t *testing.T) {
	e := apiErr(429, "/v2/orders")
	e.RetryAfter = 7 * time.Second
	d, _ := Describe(e).Details.(map[string]any)
	if d["retryAfterSeconds"] != 7 {
		t.Errorf("details %v", d)
	}
	if d, _ := Describe(apiErr(429, "/v2/orders")).Details.(map[string]any); d != nil {
		t.Errorf("no Retry-After, no key: %v", d)
	}
	// With an envelope the API's own details are kept next to it.
	e.Details = json.RawMessage(`{"reason":"R"}`)
	d, _ = Describe(e).Details.(map[string]any)
	if d["reason"] != "R" || d["retryAfterSeconds"] != 7 {
		t.Errorf("details %v", d)
	}
}

func TestDescribe_BodyPreviewBounded(t *testing.T) {
	e := &emma.APIError{StatusCode: 502, Code: "UNKNOWN", BodyPreview: strings.Repeat("é", 500)}
	d, _ := Describe(e).Details.(map[string]any)
	if p, _ := d["bodyPreview"].(string); len([]rune(p)) > 201 || len(p) == 0 {
		t.Errorf("preview has %d runes", len([]rune(p)))
	}
	env := &emma.APIError{StatusCode: 400, Code: "BAD", BodyPreview: "x"}
	if d, _ := Describe(env).Details.(map[string]any); d != nil {
		t.Errorf("an envelope answer needs no preview: %v", d)
	}
}

func TestDescribe_AnnotatedExtra(t *testing.T) {
	err := &Annotated{Err: &emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: uuid.New()},
		Extra: map[string]any{"planId": "p"}, Note: "check"}
	r := Describe(fmt.Errorf("wrap: %w", err))
	d, _ := r.Details.(map[string]any)
	if d["planId"] != "p" || d["idempotencyKey"] == nil || !strings.HasSuffix(r.Error, ": check") {
		t.Errorf("report %+v", r)
	}
	placed := &Annotated{Err: apiErr(503, "/v2/orders/x"), Placed: true}
	if NoWrite(placed) {
		t.Error("an annotated placed order is not a no-write error")
	}
	if !NoWrite(apiErr(503, "/v2/orders/x")) {
		t.Error("a bare 503 read is a no-write error")
	}
}

func TestOf_CommandTimeout(t *testing.T) {
	err := fmt.Errorf("exec: %w", &CommandTimeoutError{Msg: "the command ran past --timeout 1s and was terminated", Status: "signal: terminated"})
	if got := Of(err); got != Timeout {
		t.Fatalf("Of = %d, want %d", got, Timeout)
	}
	if NoWrite(err) {
		t.Error("a terminated command is no 'nothing written'")
	}
	r := Describe(err)
	want := map[string]any{"killed": true, "status": "signal: terminated"}
	if r.Code != "TIMEOUT" || !reflect.DeepEqual(r.Details, want) {
		t.Errorf("report %+v", r)
	}
}

func TestOf_KilledPhase(t *testing.T) {
	for sig, want := range map[os.Signal]int{os.Interrupt: InterruptedSIGINT, syscall.SIGTERM: InterruptedSIGTERM} {
		err := &InterruptedError{Signal: sig, Phase: Killed, Msg: "interrupted", Err: context.Canceled}
		if got := Of(err); got != want {
			t.Errorf("%v: Of = %d, want %d", sig, got, want)
		}
		r := Describe(err)
		if r.Code != "INTERRUPTED" || !reflect.DeepEqual(r.Details, map[string]any{"killed": true}) {
			t.Errorf("%v: report %+v", sig, r)
		}
	}
	if r := Describe(&InterruptedError{Phase: BeforeWrite, Err: context.Canceled}); r.Details != nil {
		t.Errorf("an interrupt before any write has no details: %+v", r.Details)
	}
}
