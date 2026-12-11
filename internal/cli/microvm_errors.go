package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"connectrpc.com/connect"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/microvm"
)

// microVMError maps a failure of the microVM runtime to the CLI's exit codes:
// a refused key or token is AUTH, another refusal API_REFUSAL, no usable
// answer before the command started NO_USABLE_ANSWER (safe to retry), and a
// failure after it started OUTCOME_UNKNOWN.
func microVMError(ctx context.Context, err error) error {
	var started *microvm.StreamError
	if errors.As(err, &started) {
		if cancelled(ctx, err) {
			return &exitcode.InterruptedError{Signal: signalOf(ctx), Phase: exitcode.Writing, Err: err,
				Msg: fmt.Sprintf("interrupted by %s while the command ran in the microVM: it may still be running", signalOf(ctx))}
		}
		return &exitcode.OutcomeUnknownError{Msg: started.Error(), Err: err}
	}
	if cancelled(ctx, err) {
		return err
	}
	if microvm.IsAuth(err) {
		return &exitcode.AuthError{Err: fmt.Errorf("the microVM runtime refused the microVM API key: %w", err)}
	}
	var apiErr *microvm.APIError
	if errors.As(err, &apiErr) {
		// A refusal is named after its status (NOT_FOUND); an unreadable
		// success, "try again later" answers and 5xx are UNKNOWN, which the
		// report turns into NO_USABLE_ANSWER.
		code := statusCode(apiErr.StatusCode)
		if s := apiErr.StatusCode; s < 400 || s >= 500 || s == http.StatusRequestTimeout || s == http.StatusTooEarly || s == http.StatusTooManyRequests {
			code = "UNKNOWN"
		}
		msg := apiErr.Message
		if msg == "" {
			msg = http.StatusText(apiErr.StatusCode)
		}
		return &emma.APIError{StatusCode: apiErr.StatusCode, Code: code,
			Message: "microVM runtime: " + msg, Method: http.MethodPost, Path: "/v2/sandboxes/{id}/connect"}
	}
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		switch cerr.Code() {
		case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted,
			connect.CodeInternal, connect.CodeUnknown, connect.CodeAborted:
			return &exitcode.NoAnswerError{Err: fmt.Errorf("microVM agent: %w", err)}
		}
		return &exitcode.RefusedError{Code: "MICROVM_REFUSED", Msg: "microVM agent refused the command: " + err.Error(),
			Details: map[string]any{"code": cerr.Code().String()}}
	}
	return err
}

// statusCode names an HTTP status in the API's style: 404 → NOT_FOUND.
func statusCode(status int) string {
	t := http.StatusText(status)
	if t == "" {
		return "UNKNOWN"
	}
	return strings.ToUpper(strings.NewReplacer(" ", "_", "-", "_", "'", "").Replace(t))
}
