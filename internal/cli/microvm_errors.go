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

const (
	msgAgentRefused = "the microVM agent refused the platform's access"
	msgNotStarted   = "the runtime reports that nothing was started in the microVM; verify before re-running a command that is not idempotent"
	// What to do about, or what is behind, a refusal of the gateway; added after its own message.
	hintNotPoweredOn = "resume it with `emma instance resume ID --wait`"
	hintOperate      = "exec needs the OPERATE permission on the project: check that you have it"
	hintKilled       = "the microVM is killed: it was deleted or its time ran out"
	// What a broken stream may mean, with and without a refused extension of the microVM's lifetime.
	hintPaused      = "the microVM may have paused"
	hintMaybePaused = "the microVM may have paused, or the connection to it broke; the command may still be running"
)

// microVMError maps a failure of a run in a microVM to the CLI's exit codes. A
// refusal before the command started keeps the API's status, code and message
// and may get a hint. The agent's own "nothing was started" is
// NO_USABLE_ANSWER without saying a retry is safe. A command the CLI meant to
// end but did not see end, one whose output the CLI could not write, and any
// other failure after the request was sent are OUTCOME_UNKNOWN (exit 5): the
// command may still run.
func microVMError(ctx context.Context, err error) error {
	var output *microvm.OutputError
	if errors.As(err, &output) {
		return unknownOutcome(&exitcode.OutcomeUnknownError{Msg: output.Error(), Err: err})
	}
	var unkilled *microvm.UnkilledError
	if errors.As(err, &unkilled) {
		if unkilled.Reason == microvm.KilledByCancel {
			return unknownOutcome(&exitcode.InterruptedError{Signal: signalOf(ctx), Phase: exitcode.Writing, Err: err,
				Msg: fmt.Sprintf("interrupted by %s: %s", signalOf(ctx), unkilled.Error())})
		}
		return unknownOutcome(&exitcode.OutcomeUnknownError{Msg: "--timeout ran out: " + unkilled.Error(), Err: err})
	}
	var started *microvm.StreamError
	if errors.As(err, &started) {
		hint := hintMaybePaused
		if started.Lease != nil {
			hint = fmt.Sprintf("%s, so %s", started.Lease, hintPaused)
		}
		return unknownOutcome(&exitcode.OutcomeUnknownError{Msg: started.Error() + "; " + hint, Err: err})
	}
	var notStarted *microvm.NotStartedError
	if errors.As(err, &notStarted) {
		// Exit 5, and not a NoAnswerError: the runtime says nothing started, but
		// this CLI cannot show it, so it never says that a retry is safe.
		return &exitcode.Annotated{Code: exitcode.CodeNoUsableAnswer,
			Err: &exitcode.OutcomeUnknownError{Err: err, Msg: fmt.Sprintf("%s (agent: %s)", msgNotStarted, notStarted.Err)}}
	}
	var apiErr *emma.APIError
	if errors.As(err, &apiErr) {
		if hint := refusalHint(apiErr); hint != "" {
			return &exitcode.Annotated{Err: err, Note: hint}
		}
		return err
	}
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		// The agent's own refusal inside the stream: the login was fine.
		if c := cerr.Code(); c == connect.CodeUnauthenticated || c == connect.CodePermissionDenied {
			return &exitcode.AuthError{Err: fmt.Errorf("%s: %w", msgAgentRefused, err)}
		}
		switch cerr.Code() {
		case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted:
			return &exitcode.NoAnswerError{Err: fmt.Errorf("microVM agent: %w", err)}
		}
		return &exitcode.RefusedError{Code: "MICROVM_REFUSED", Msg: "microVM agent refused the command: " + err.Error(),
			Details: map[string]any{"code": cerr.Code().String()}}
	}
	return err
}

// unknownOutcome names err OUTCOME_UNKNOWN in the report: an API answer in its
// chain, such as a 502 to the start or a refused signal, has a code of its own.
func unknownOutcome(err error) error {
	return &exitcode.Annotated{Code: exitcode.CodeOutcomeUnknown, Err: err}
}

// refusalHint is what the user can do about, or read from, a refusal that the
// gateway's own message does not say; "" when there is nothing to add.
func refusalHint(e *emma.APIError) string {
	switch e.StatusCode {
	case http.StatusUnprocessableEntity:
		if strings.Contains(e.Message, "not powered on") {
			return hintNotPoweredOn
		}
	case http.StatusForbidden:
		return hintOperate
	case http.StatusNotFound:
		if strings.Contains(e.Message, "Product Instance not found") || strings.Contains(e.Message, "microVM sandbox not found") {
			return hintKilled
		}
	}
	return ""
}
