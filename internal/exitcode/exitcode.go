// Package exitcode maps errors to the exit codes of the emma CLI. The codes
// are a contract: scripts and agents branch on them. The CLI is pre-1.0: a
// change of what a code means is listed under "Behaviour changes" in the
// CHANGELOG, and agents should read it on every upgrade.
//
//	0  OK            the command succeeded; an order completed
//	1  Usage         bad flags or arguments, invalid input, a refused prompt
//	                 without a terminal, or a local failure (config file)
//	2  APIRefusal    the API refused the request with a 4xx (not 401/403, nor
//	                 a 404 of the project read)
//	3  OrderFailed   an order ended failed, partial_failure or accept_failed,
//	                 or it completed but its instance is not in the state it
//	                 aimed at
//	4  Timeout       the wait ended while the order (or resource) was still
//	                 running, or the user interrupted a wait, or the order
//	                 stayed accept_failed past the grace period; the order
//	                 was placed and may still finish: do not order again.
//	                 Also a command run in a microVM that ran past its
//	                 --timeout and was terminated (details.killed)
//	5  Unknown       a write may or may not have been placed (OUTCOME_UNKNOWN,
//	                 details.idempotencyKey), or the API gave no usable answer
//	                 and nothing was written (NO_USABLE_ANSWER: 5xx, network,
//	                 408/425/429, an unreadable answer)
//	6  Auth          no or wrong credentials, or the app lacks the permission
//	                 (HTTP 401 or 403, token issue refused, unreadable token),
//	                 or the project read answered 404 or gave no usable
//	                 project group
//	7  CommandFailed a command run in a microVM (emma microvm exec) ended
//	                 with a non-zero exit code or by a signal
//	130, 143         interrupted by SIGINT or SIGTERM before any write was
//	                 sent (code INTERRUPTED): nothing was ordered. After a
//	                 write may have been sent the exit is 5, during a wait 4.
//	                 Also a command run in a microVM that the CLI terminated
//	                 on the signal and saw end (details.killed); one whose
//	                 end it did not see is 5
//
// When one error matches several rows, the first match in this order wins:
// 7, 5 (placement or command outcome), an interrupt by phase, 3, 4, 6, 2, 5
// (no usable answer), 1.
package exitcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// Exit codes of the emma CLI; see the package documentation.
const (
	OK          = 0
	Usage       = 1
	APIRefusal  = 2
	OrderFailed = 3
	Timeout     = 4
	Unknown     = 5
	Auth        = 6
	// CommandFailed is a command in a microVM that ended non-zero.
	CommandFailed = 7
	// InterruptedSIGINT and InterruptedSIGTERM follow the shell's 128+signal
	// convention: the process was interrupted before any write was sent.
	InterruptedSIGINT  = 130
	InterruptedSIGTERM = 143
)

// UsageError is a mistake in how the command was called: a missing or invalid
// flag, a bad argument, or a prompt refused because there is no terminal.
type UsageError struct{ Msg string }

// Error returns the message.
func (e *UsageError) Error() string { return e.Msg }

// Usagef returns a [*UsageError] with a formatted message.
func Usagef(format string, args ...any) error {
	return &UsageError{Msg: fmt.Sprintf(format, args...)}
}

// RefusedError is the CLI refusing to go on because of what the API
// answered, without the API itself refusing a request: for example a plan
// that was saved but cannot be ordered. It exits [APIRefusal] like a 4xx;
// Code names the reason (for example "PLAN_NOT_EXECUTABLE") and Details
// says why.
type RefusedError struct {
	Code    string
	Msg     string
	Details any
}

// Error returns the message.
func (e *RefusedError) Error() string { return e.Msg }

// StateError is an order that completed while the product instance it acted
// on is not in the state the order aimed at, for example a pause that
// completed on a machine that still runs. It exits [OrderFailed]; Code
// names the reason (for example "INSTANCE_NOT_IN_TARGET_STATE") and Details
// carry both states.
type StateError struct {
	Code    string
	Msg     string
	Details any
}

// Error returns the message.
func (e *StateError) Error() string { return e.Msg }

// PendingError is an order that was placed and has not ended, for a reason
// other than the user's --timeout: for example one stuck in accept_failed
// past the grace period. It exits [Timeout]; the order may still start, so
// the message says not to order again. Err, when set, is the cause.
type PendingError struct {
	Code    string
	Msg     string
	Details any
	Err     error
}

// Error returns the message.
func (e *PendingError) Error() string { return e.Msg }

// Unwrap returns the cause.
func (e *PendingError) Unwrap() error { return e.Err }

// CommandError is a command run in a microVM that ended with a non-zero exit
// code, or by a signal (ExitCode -1). It exits [CommandFailed]; Details carry
// exitCode and the agent's status.
type CommandError struct {
	ExitCode int
	Status   string
}

// Error names the exit code, or the status when the command did not exit.
func (e *CommandError) Error() string {
	if e.ExitCode < 0 {
		return "the command did not exit by itself: " + e.Status
	}
	return fmt.Sprintf("the command exited with code %d", e.ExitCode)
}

// OutcomeUnknownError is a failure after a write was sent, whose outcome the
// CLI cannot know: for example a command started in a microVM whose output
// stream broke. It exits [Unknown] with code OUTCOME_UNKNOWN.
type OutcomeUnknownError struct {
	Msg string
	Err error
}

// Error returns the message.
func (e *OutcomeUnknownError) Error() string { return e.Msg }

// Unwrap returns the cause.
func (e *OutcomeUnknownError) Unwrap() error { return e.Err }

// CommandTimeoutError is a command run in a microVM that the CLI terminated
// when its --timeout ran out. It exits [Timeout] with code TIMEOUT; Details
// carry killed and the agent's status.
type CommandTimeoutError struct {
	Msg    string
	Status string
	Err    error
}

// Error returns the message.
func (e *CommandTimeoutError) Error() string { return e.Msg }

// Unwrap returns the cause.
func (e *CommandTimeoutError) Unwrap() error { return e.Err }

// AuthError is a local authentication failure, such as no credentials at all.
type AuthError struct{ Err error }

// Error returns the cause's message.
func (e *AuthError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *AuthError) Unwrap() error { return e.Err }

// Phase is how far a command had got when it was interrupted.
type Phase int

// The phases of an interrupted command.
const (
	// BeforeWrite is before any write was sent: reads, prompts, a dry run.
	BeforeWrite Phase = iota
	// Writing is while a write (an order, a plan, a preset) may be in flight.
	Writing
	// Waiting is after an order was placed, while waiting for it.
	Waiting
	// Killed is after the command a microVM ran was terminated on the
	// user's signal: the CLI saw it end.
	Killed
)

// InterruptedError is a command ended by the user (SIGINT, SIGTERM). Its
// exit code depends on the Phase: [InterruptedSIGINT] or
// [InterruptedSIGTERM] before any write, [Unknown] while a write may be in
// flight, [Timeout] while waiting for a placed order (OrderID).
type InterruptedError struct {
	// Signal is the signal received; nil counts as SIGINT.
	Signal os.Signal
	Phase  Phase
	// OrderID is the order placed, in the Waiting phase.
	OrderID uuid.UUID
	Msg     string
	Err     error
}

// Error returns the message.
func (e *InterruptedError) Error() string { return e.Msg }

// Unwrap returns the cause.
func (e *InterruptedError) Unwrap() error { return e.Err }

// Annotated adds details to the report of Err without changing its exit
// code: for example the plan id and projection token of an apply whose
// outcome is unknown, so that the order can be replayed. Note, when set, is
// appended to the message. Placed marks that an order exists, so that the
// error is not presented as "nothing was written".
type Annotated struct {
	Err    error
	Extra  map[string]any
	Note   string
	Placed bool
	// Code, when set, replaces the code of the report (for example
	// OUTCOME_UNKNOWN over the HTTP status's code).
	Code string
}

// Error returns the message of Err, then Note.
func (e *Annotated) Error() string {
	if e.Note == "" {
		return e.Err.Error()
	}
	return e.Err.Error() + ": " + e.Note
}

// Unwrap returns the cause.
func (e *Annotated) Unwrap() error { return e.Err }

// NoAnswerError is a request that got no usable answer and wrote nothing: the
// message says that retrying is safe.
type NoAnswerError struct{ Err error }

// Error returns the cause's message and that retrying is safe.
func (e *NoAnswerError) Error() string {
	return e.Err.Error() + " (the API gave no usable answer; nothing was written, so retrying is safe)"
}

// Unwrap returns the cause.
func (e *NoAnswerError) Unwrap() error { return e.Err }

// Of returns the exit code for err: [OK] for nil.
func Of(err error) int {
	if err == nil {
		return OK
	}
	if errors.As(err, new(*CommandError)) {
		return CommandFailed
	}
	var placement *emma.PlacementError
	switch {
	case errors.As(err, new(*OutcomeUnknownError)),
		errors.As(err, new(*NoAnswerError)),
		errors.As(err, &placement),
		errors.Is(err, emma.ErrOutcomeUnknown),
		errors.Is(err, emma.ErrPossiblyPlaced),
		errors.Is(err, emma.ErrReplayConflict):
		return Unknown
	}
	var interrupted *InterruptedError
	switch {
	case errors.As(err, &interrupted):
		return interrupted.exit()
	case errors.Is(err, context.Canceled):
		return InterruptedSIGINT
	case errors.Is(err, emma.ErrAcceptStalled), errors.As(err, new(*PendingError)), errors.As(err, new(*CommandTimeoutError)):
		return Timeout
	case errors.Is(err, emma.ErrOrderFailed), errors.As(err, new(*StateError)):
		return OrderFailed
	case errors.Is(err, context.DeadlineExceeded):
		// A deadline of the HTTP client (a token or API read) is no answer, not a wait.
		if noAnswer(err) {
			return Unknown
		}
		return Timeout
	}
	var decode *emma.DecodeError
	if errors.As(err, &decode) {
		if decode.Source == "token" {
			return Auth
		}
		return Unknown
	}
	if isAuth(err) {
		return Auth
	}
	var refused *RefusedError
	if errors.As(err, &refused) {
		return APIRefusal
	}
	var apiErr *emma.APIError
	if errors.As(err, &apiErr) {
		if retryable(apiErr.StatusCode) || apiErr.StatusCode < 400 || apiErr.StatusCode >= 500 {
			return Unknown
		}
		return APIRefusal
	}
	if noAnswer(err) {
		return Unknown
	}
	return Usage
}

func (e *InterruptedError) exit() int {
	switch e.Phase {
	case Waiting:
		return Timeout
	case Writing:
		return Unknown
	}
	if e.Signal == syscall.SIGTERM {
		return InterruptedSIGTERM
	}
	return InterruptedSIGINT
}

// retryable reports whether an HTTP status says "try again later" rather than
// "this request is wrong".
func retryable(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooEarly || status == http.StatusTooManyRequests
}

func isAuth(err error) bool {
	var authErr *AuthError
	if errors.As(err, &authErr) ||
		errors.Is(err, emma.ErrNoCredentials) ||
		errors.Is(err, emma.ErrTokenClaims) ||
		errors.Is(err, emma.ErrProjectNotListed) {
		return true
	}
	var apiErr *emma.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden {
		return true
	}
	// The token endpoints refuse bad credentials with a 4xx of their own;
	// "try again later" answers are no verdict on the credentials.
	return apiErr.StatusCode < 500 && !retryable(apiErr.StatusCode) &&
		(strings.HasSuffix(apiErr.Path, "/v1/issue-token") || strings.HasSuffix(apiErr.Path, "/v1/refresh-token"))
}

// noAnswer reports whether err is a request that got no HTTP answer. It
// matches the HTTP client's *url.Error and *net.OpError, not net.Error: a
// syscall.Errno satisfies that interface, so a local file error would match.
func noAnswer(err error) bool {
	var urlErr *url.Error
	var opErr *net.OpError
	return errors.As(err, &urlErr) || errors.As(err, &opErr)
}

// NoWrite reports whether err is an exit-5 error of a request that wrote
// nothing: a read, or a write refused before it was processed. A placement
// error, or an error that carries a placed order, is not.
func NoWrite(err error) bool {
	if Of(err) != Unknown {
		return false
	}
	var placement *emma.PlacementError
	var ann *Annotated
	if errors.As(err, new(*InterruptedError)) || errors.As(err, new(*OutcomeUnknownError)) || errors.As(err, &placement) || errors.Is(err, emma.ErrOutcomeUnknown) || errors.Is(err, emma.ErrPossiblyPlaced) ||
		errors.Is(err, emma.ErrReplayConflict) {
		return false
	}
	return !errors.As(err, &ann) || !ann.Placed
}

// Report is the machine-readable form of an error, written to stderr as
// {error, status, code, details} under -o json.
type Report struct {
	// Error is the full error message.
	Error string `json:"error"`
	// Status is the HTTP status of the API answer, or null when there was none.
	Status *int `json:"status"`
	// Code is the API envelope's code (for example "FORBIDDEN") when the API
	// answered, else the CLI's name for the exit code (for example "USAGE").
	Code string `json:"code"`
	// Details is the API envelope's details verbatim, or what the CLI knows
	// about an order outcome; null when there is nothing more.
	Details any `json:"details"`
}

// names are the Code of a [Report] without an API answer, by exit code.
var names = map[int]string{
	Usage:              "USAGE",
	APIRefusal:         "API_REFUSAL",
	OrderFailed:        "ORDER_FAILED",
	Timeout:            "TIMEOUT",
	OK:                 "OK",
	Unknown:            CodeOutcomeUnknown,
	Auth:               "AUTH",
	CommandFailed:      "COMMAND_FAILED",
	InterruptedSIGINT:  "INTERRUPTED",
	InterruptedSIGTERM: "INTERRUPTED",
}

// Codes of a [Report] that are not the name of an exit code.
const (
	// CodeOutcomeUnknown is exit 5 of a write that may have been processed.
	CodeOutcomeUnknown = "OUTCOME_UNKNOWN"
	// CodeNoUsableAnswer is exit 5 without a write: the API gave no usable
	// answer, nothing was ordered, and retrying is safe.
	CodeNoUsableAnswer = "NO_USABLE_ANSWER"
	// CodeAcceptStalled is exit 4: the order stayed accept_failed past the
	// grace period; it may still start.
	CodeAcceptStalled = "ORDER_ACCEPT_STALLED"
)

// bodyPreviewRunes bounds the body of a non-envelope answer in a report.
const bodyPreviewRunes = 200

// Describe returns the [Report] of a non-nil err.
func Describe(err error) Report {
	code := Of(err)
	r := Report{Error: err.Error(), Code: names[code]}
	var placement *emma.PlacementError
	var failed *emma.OrderFailedError
	var apiErr *emma.APIError
	var refused *RefusedError
	var state *StateError
	var pending *PendingError
	var command *CommandError
	var commandTimeout *CommandTimeoutError
	switch {
	case errors.As(err, &command):
		r.Details = map[string]any{"exitCode": command.ExitCode, "status": command.Status}
	case errors.As(err, &commandTimeout):
		r.Details = map[string]any{"killed": true, "status": commandTimeout.Status}
	case errors.As(err, &refused):
		r.Code, r.Details = refused.Code, refused.Details
	case errors.As(err, &state):
		r.Code, r.Details = state.Code, state.Details
	case errors.As(err, &pending):
		r.Code, r.Details = pending.Code, pending.Details
	case errors.As(err, &placement):
		d := map[string]any{"idempotencyKey": placement.IdempotencyKey.String()}
		if placement.Outcome != nil {
			d["outcome"] = placement.Outcome.Error()
		}
		r.Details = d
	case errors.As(err, &failed) && failed.Order != nil:
		d := map[string]any{"orderId": failed.Order.OrderId, "status": failed.Order.Status}
		if failed.Order.StatusReason != nil {
			d["statusReason"] = *failed.Order.StatusReason
		}
		r.Details = d
	}
	var interrupted *InterruptedError
	if errors.As(err, &interrupted) && interrupted.OrderID != uuid.Nil {
		addDetails(&r, map[string]any{"orderId": interrupted.OrderID})
	}
	if interrupted != nil && interrupted.Phase == Killed {
		addDetails(&r, map[string]any{"killed": true})
	}
	if errors.As(err, &apiErr) {
		status := apiErr.StatusCode
		r.Status, r.Code = &status, apiErr.Code
		if r.Details == nil && len(apiErr.Details) > 0 {
			r.Details = apiErr.Details
		}
		extra := map[string]any{}
		if apiErr.RetryAfter > 0 {
			extra["retryAfterSeconds"] = int(apiErr.RetryAfter.Seconds())
		}
		if apiErr.Code == "UNKNOWN" && apiErr.BodyPreview != "" {
			extra["bodyPreview"] = truncateRunes(apiErr.BodyPreview, bodyPreviewRunes)
		}
		addDetails(&r, extra)
	}
	if code == Unknown && (r.Code == "" || r.Code == "UNKNOWN" || r.Code == names[Unknown]) {
		r.Code = names[Unknown]
		if NoWrite(err) {
			r.Code = CodeNoUsableAnswer
		}
	}
	var ann *Annotated
	for e := err; e != nil; {
		if !errors.As(e, &ann) {
			break
		}
		addDetails(&r, ann.Extra)
		if ann.Code != "" {
			r.Code = ann.Code
		}
		e = ann.Err
	}
	return r
}

// addDetails merges extra into the details of r: details that are a JSON
// object (the API's) or absent take the keys; any other details are kept as
// they are.
func addDetails(r *Report, extra map[string]any) {
	if len(extra) == 0 {
		return
	}
	switch d := r.Details.(type) {
	case nil:
		r.Details = copyMap(nil, extra)
	case map[string]any:
		copyMap(d, extra)
	case json.RawMessage:
		var m map[string]any
		if json.Unmarshal(d, &m) == nil && m != nil {
			r.Details = copyMap(m, extra)
		}
	}
}

// copyMap sets the keys of src in dst (made when nil) unless dst has them.
func copyMap(dst, src map[string]any) map[string]any {
	if dst == nil {
		dst = make(map[string]any, len(src))
	}
	for k, v := range src {
		if _, ok := dst[k]; !ok {
			dst[k] = v
		}
	}
	return dst
}

// truncateRunes returns the first n runes of s.
func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
