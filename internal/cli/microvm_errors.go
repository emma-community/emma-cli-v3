package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"connectrpc.com/connect"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/microvm"
)

const (
	msgAPIKeyRefused = "the microVM API refused the API key"                         //nolint:gosec // an error message, not a credential
	msgTokenRefused  = "the microVM agent refused the access token the API returned" //nolint:gosec // an error message, not a credential
	msgNotStarted    = "the runtime reports that nothing was started in the microVM; verify before re-running a command that is not idempotent"
	// What the runtime's 400 and 409 on a connect usually mean; added after its own message.
	hintLimit      = "the microVM may have reached its maximum lifetime (its own or the team's limit)"
	hintNotRunning = "the microVM is not running"
	// A connect resumes a paused microVM, so a 404 means it no longer exists: killed, or its time (lifetime or paused retention) ran out.
	hintKilled         = "the microVM is killed: it was deleted or its time ran out"
	msgConnectNoAnswer = "the runtime did not answer the connect (it may have resumed the microVM); no command was started"
	// What a broken stream may mean, with and without a refused extension of the microVM's lifetime.
	hintPaused      = "the microVM may have paused"
	hintMaybePaused = "the microVM may have paused, or the connection to it broke; the command may still be running"
)

// microVMError maps a failure of the microVM runtime to the CLI's exit codes:
// a refused key or token is AUTH, another refusal API_REFUSAL, no usable
// answer from the agent before the command started NO_USABLE_ANSWER (safe to
// retry), a connect without an answer and the agent's own "nothing was
// started" NO_USABLE_ANSWER without saying a retry is safe, a command the CLI
// meant to end but did not see end exit 5 (it may still run), a command
// whose output the CLI could not write exit 5 too, and any other failure after
// the request was sent OUTCOME_UNKNOWN.
func microVMError(ctx context.Context, err error) error {
	var output *microvm.OutputError
	if errors.As(err, &output) {
		return &exitcode.OutcomeUnknownError{Msg: output.Error(), Err: err}
	}
	var unkilled *microvm.UnkilledError
	if errors.As(err, &unkilled) {
		if unkilled.Reason == microvm.KilledByCancel {
			return &exitcode.InterruptedError{Signal: signalOf(ctx), Phase: exitcode.Writing, Err: err,
				Msg: fmt.Sprintf("interrupted by %s: %s", signalOf(ctx), unkilled.Error())}
		}
		return &exitcode.OutcomeUnknownError{Msg: "--timeout ran out: " + unkilled.Error(), Err: err}
	}
	var started *microvm.StreamError
	if errors.As(err, &started) {
		if cancelled(ctx, err) {
			return &exitcode.InterruptedError{Signal: signalOf(ctx), Phase: exitcode.Writing, Err: err,
				Msg: fmt.Sprintf("interrupted by %s while the command ran in the microVM: it may still be running", signalOf(ctx))}
		}
		hint := hintMaybePaused
		if started.Lease != nil {
			hint = fmt.Sprintf("%s, so %s", started.Lease, hintPaused)
		}
		return &exitcode.OutcomeUnknownError{Msg: started.Error() + "; " + hint, Err: err}
	}
	var notStarted *microvm.NotStartedError
	if errors.As(err, &notStarted) {
		// Exit 5, and not a NoAnswerError: the runtime says nothing started, but
		// this CLI cannot show it, so it never says that a retry is safe.
		return &exitcode.Annotated{Code: exitcode.CodeNoUsableAnswer,
			Err: &exitcode.OutcomeUnknownError{Err: err, Msg: fmt.Sprintf("%s (agent: %s)", msgNotStarted, notStarted.Err)}}
	}
	if cancelled(ctx, err) {
		return err
	}
	var apiErr *microvm.APIError
	if errors.As(err, &apiErr) {
		// The API refused the key: only the connect call goes to the API.
		if s := apiErr.StatusCode; s == http.StatusUnauthorized || s == http.StatusForbidden {
			return &exitcode.AuthError{Err: fmt.Errorf("%s: %w", msgAPIKeyRefused, err)}
		}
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
		switch apiErr.StatusCode {
		case http.StatusBadRequest:
			msg += "; " + hintLimit
		case http.StatusConflict:
			msg += "; " + hintNotRunning
		case http.StatusNotFound:
			msg += "; " + hintKilled
		}
		return &emma.APIError{StatusCode: apiErr.StatusCode, Code: code,
			Message: "microVM runtime: " + msg, Method: http.MethodPost, Path: "/v2/sandboxes/{id}/connect"}
	}
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		// The agent refused the token the API returned: the key was fine.
		if c := cerr.Code(); c == connect.CodeUnauthenticated || c == connect.CodePermissionDenied {
			return &exitcode.AuthError{Err: fmt.Errorf("%s: %w", msgTokenRefused, err)}
		}
		switch cerr.Code() {
		case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted:
			return &exitcode.NoAnswerError{Err: fmt.Errorf("microVM agent: %w", err)}
		}
		return &exitcode.RefusedError{Code: "MICROVM_REFUSED", Msg: "microVM agent refused the command: " + err.Error(),
			Details: map[string]any{"code": cerr.Code().String()}}
	}
	// What is left of a transport failure is the connect call: the agent's
	// calls fail as connect errors, so no command was started.
	var uerr *url.Error
	if errors.As(err, &uerr) {
		// Exit 5 NO_USABLE_ANSWER, and not a NoAnswerError, which says a retry
		// is safe: a connect that got no answer may still have resumed the
		// microVM and extended its lifetime.
		return &exitcode.Annotated{Code: exitcode.CodeNoUsableAnswer,
			Err: &exitcode.OutcomeUnknownError{Msg: fmt.Sprintf("%s: %v", msgConnectNoAnswer, err), Err: err}}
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
