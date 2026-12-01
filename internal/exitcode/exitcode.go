// Package exitcode maps errors to the exit codes of the emma CLI. The codes
// are a contract: scripts and agents branch on them, so a code never changes
// meaning.
//
//	0  OK            the command succeeded; an order completed
//	1  Usage         bad flags or arguments, invalid input, a refused prompt
//	                 without a terminal, or a local failure (config file)
//	2  APIRefusal    the API refused the request with a 4xx (not 401/403)
//	3  OrderFailed   an order ended failed, partial_failure or accept_failed,
//	                 or it completed but its instance is not in the state it
//	                 aimed at
//	4  Timeout       the wait ended while the order (or resource) was still
//	                 running; it may still finish
//	5  Unknown       the outcome is unknown: an order may or may not have been
//	                 placed, or the API gave no usable answer (5xx, network)
//	6  Auth          no or wrong credentials, or the app lacks the permission
//	                 (HTTP 401 or 403, token issue refused, unreadable token)
//
// When one error matches several rows, the first match in this order wins:
// 5 (placement outcome), 3, 4, 6, 2, 5 (no usable answer), 1.
package exitcode

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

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

// AuthError is a local authentication failure, such as no credentials at all.
type AuthError struct{ Err error }

// Error returns the cause's message.
func (e *AuthError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *AuthError) Unwrap() error { return e.Err }

// Of returns the exit code for err: [OK] for nil.
func Of(err error) int {
	if err == nil {
		return OK
	}
	var placement *emma.PlacementError
	switch {
	case errors.As(err, &placement),
		errors.Is(err, emma.ErrOutcomeUnknown),
		errors.Is(err, emma.ErrPossiblyPlaced),
		errors.Is(err, emma.ErrReplayConflict):
		return Unknown
	case errors.Is(err, emma.ErrOrderFailed), errors.As(err, new(*StateError)):
		return OrderFailed
	case errors.Is(err, context.DeadlineExceeded):
		return Timeout
	case isAuth(err):
		return Auth
	}
	var refused *RefusedError
	if errors.As(err, &refused) {
		return APIRefusal
	}
	var apiErr *emma.APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 {
			return APIRefusal
		}
		return Unknown
	}
	if noAnswer(err) {
		return Unknown
	}
	return Usage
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
	// The token endpoints refuse bad credentials with a 4xx of their own.
	return apiErr.StatusCode < 500 &&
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
	Usage:       "USAGE",
	APIRefusal:  "API_REFUSAL",
	OrderFailed: "ORDER_FAILED",
	Timeout:     "TIMEOUT",
	Unknown:     "OUTCOME_UNKNOWN",
	Auth:        "AUTH",
}

// Describe returns the [Report] of a non-nil err.
func Describe(err error) Report {
	r := Report{Error: err.Error(), Code: names[Of(err)]}
	var placement *emma.PlacementError
	var failed *emma.OrderFailedError
	var apiErr *emma.APIError
	var refused *RefusedError
	var state *StateError
	switch {
	case errors.As(err, &refused):
		r.Code, r.Details = refused.Code, refused.Details
	case errors.As(err, &state):
		r.Code, r.Details = state.Code, state.Details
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
	if errors.As(err, &apiErr) {
		status := apiErr.StatusCode
		r.Status, r.Code = &status, apiErr.Code
		if r.Details == nil && len(apiErr.Details) > 0 {
			r.Details = apiErr.Details
		}
	}
	return r
}
