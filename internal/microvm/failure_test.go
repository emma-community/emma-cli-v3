package microvm

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"connectrpc.com/connect"
	emma "github.com/emma-community/emma-go-sdk-v3"
)

// failure decides, for every failure of the start or the stream, between
// "the agent says nothing was started", "refused or never reached" and "the
// outcome is unknown".
func TestFailure(t *testing.T) {
	wire := func(c connect.Code) error { return connect.NewWireError(c, errors.New("agent says")) }
	client := func(c connect.Code) error { return connect.NewError(c, errors.New("client made it")) }
	dial := connect.NewError(connect.CodeUnavailable, &net.OpError{Op: "dial", Err: errors.New("no route")})
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	live := context.Background()

	type kind int
	const (
		notStarted kind = iota
		refused
		unknown
	)
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		err     error
		started bool
		want    kind
	}{
		{"wire Unavailable, no event", live, wire(connect.CodeUnavailable), false, notStarted},
		{"wire DeadlineExceeded, no event", live, wire(connect.CodeDeadlineExceeded), false, notStarted},
		{"wire Unavailable after an event", live, wire(connect.CodeUnavailable), true, unknown},
		{"wire DeadlineExceeded after an event", live, wire(connect.CodeDeadlineExceeded), true, unknown},
		{"wire Unavailable, context cancelled", cancelled, wire(connect.CodeUnavailable), false, unknown},
		{"client Unavailable (transport break, proxy 502/503)", live, client(connect.CodeUnavailable), false, unknown},
		{"client DeadlineExceeded", live, client(connect.CodeDeadlineExceeded), false, unknown},
		{"wire Internal", live, wire(connect.CodeInternal), false, unknown},
		{"wire Unknown", live, wire(connect.CodeUnknown), false, unknown},
		{"wire Aborted", live, wire(connect.CodeAborted), false, unknown},
		{"wire ResourceExhausted", live, wire(connect.CodeResourceExhausted), false, refused},
		{"wire NotFound", live, wire(connect.CodeNotFound), false, refused},
		{"wire Unauthenticated", live, wire(connect.CodeUnauthenticated), false, refused},
		{"dial failure (client Unavailable)", live, dial, false, refused},
		{"not a connect error", live, errors.New("eof"), false, unknown},
	} {
		got := failure(tc.ctx, tc.err, tc.started)
		var ns *NotStartedError
		var se *StreamError
		switch {
		case errors.As(got, &ns):
			if tc.want != notStarted || !errors.Is(got, tc.err) {
				t.Errorf("%s: NotStartedError %v", tc.name, got)
			}
		case errors.As(got, &se):
			if tc.want != unknown || !errors.Is(got, tc.err) {
				t.Errorf("%s: StreamError %v", tc.name, got)
			}
		default:
			if tc.want != refused || !errors.Is(got, tc.err) {
				t.Errorf("%s: raw error %v", tc.name, got)
			}
		}
	}
}

// An answer that refuses the start is the error itself; any other answer, and
// any after an event, leaves the outcome unknown.
func TestFailure_Answers(t *testing.T) {
	for status, refusal := range map[int]bool{
		307: false, 400: true, 401: true, 403: true, 404: true, 408: false, 409: true, 422: true, 425: false, 429: false,
		500: false, 501: false, 502: false, 503: false, 504: false,
	} {
		answer := &emma.APIError{StatusCode: status}
		err := connect.NewError(connect.CodeUnknown, answer)
		if got := failure(context.Background(), err, false); refusal != (got == error(answer)) || //nolint:errorlint // the bare answer, not a wrapped one
			refusal == errors.As(got, new(*StreamError)) || !errors.Is(got, answer) {
			t.Errorf("%d: %T %v", status, got, got)
		}
		if got := failure(context.Background(), err, true); !errors.As(got, new(*StreamError)) || !errors.Is(got, answer) {
			t.Errorf("%d after an event: %T %v", status, got, got)
		}
	}
}

func TestNotStartedError_MessageAndCause(t *testing.T) {
	cause := errors.New("the microVM is frozen")
	err := &NotStartedError{Err: cause}
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "nothing was started") || !strings.Contains(err.Error(), cause.Error()) {
		t.Errorf("%q", err)
	}
}
