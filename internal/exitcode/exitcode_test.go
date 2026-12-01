package exitcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"syscall"
	"testing"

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
		{"auth error", &AuthError{Err: errors.New("not logged in")}, Auth},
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
