// Package microvm runs commands in a microVM: a microVM that a microVM order
// created. It talks to the emma API only, with the login's token, under
// …/product-instances/{id}/microvm:
//
//   - POST refreshes keeps the microVM running for its lease. The first one
//     admits the command: nothing is started when it is refused.
//   - process.Process, the Process service of envd in the microVM (connect
//     protocol, envd/process), starts the command, streams its output and
//     signals it.
package microvm

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
)

// Client runs commands in one microVM.
type Client struct {
	// BaseURL is the URL of the microVM's calls,
	// …/product-instances/{id}/microvm.
	BaseURL string
	// HTTP sends the requests with the login's token. It must have no overall
	// timeout, which would cut a running command's stream.
	HTTP *http.Client
	// Clock makes the timers of a running command; nil is the wall clock.
	Clock Clock
	// Warn gets the warnings, such as a refused extension of the microVM's
	// lifetime; nil drops them. During Exec it is called from a goroutine of
	// its own, which Exec waits for only briefly: a Warn that blocks may get
	// the last warnings after Exec returned, or never.
	Warn func(msg string)
}

// StreamError is a failure after the command was sent: it may have run, in
// part or to the end. Lease, when set, is the last refused extension of
// the microVM's lifetime: the runtime may have paused the microVM.
type StreamError struct {
	Err   error
	Lease error
}

// NotStartedError is a failure before the agent sent any message that the
// agent itself reported (a connect end-stream error frame) with a code that
// says it started nothing: the microVM was frozen, or the start timed out,
// before the fork. A failure the client made up for a broken connection or a
// proxy's HTTP status is never one: whether the agent got the request is
// then unknown.
type NotStartedError struct{ Err error }

// Error returns the cause's message.
func (e *NotStartedError) Error() string {
	return "the runtime reports that nothing was started: " + e.Err.Error()
}

// Unwrap returns the cause.
func (e *NotStartedError) Unwrap() error { return e.Err }

// Error returns the cause's message.
func (e *StreamError) Error() string {
	return "the command was sent, its outcome is unknown: " + e.Err.Error()
}

// Unwrap returns the cause.
func (e *StreamError) Unwrap() error { return e.Err }

// admissionTimeout bounds the admission.
const admissionTimeout = 2 * time.Minute

// admit asks for the microVM's lifetime before the command is started: an
// error means that nothing was started.
func (c *Client) admit(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, admissionTimeout)
	defer cancel()
	return c.refresh(ctx)
}

// refresh asks to keep the microVM running for its lease from now.
func (c *Client) refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/refreshes", http.NoBody)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// Do sends req; every answer that is not a success is an [emma.APIError].
// Client is the connect client's HTTP client too, so that a refusal keeps its
// status, code and message there.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.HTTP.Do(req)
	if err != nil || resp.StatusCode/100 == 2 {
		return resp, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return nil, emma.NewAPIError(resp, body)
}

// Result is how a command ended.
type Result struct {
	// ExitCode is the command's exit code; -1 when it did not exit by
	// itself (a signal).
	ExitCode int
	// Exited reports whether the command exited by itself.
	Exited bool
	// Status is the agent's description of the end, e.g. "exit status 1".
	Status string
	// Error is what the agent reports went wrong, if anything.
	Error string
}

// failure classifies a failed start or stream. The start request was sent:
// unless the gateway shows that it refused it, it never reached the gateway, or
// the agent itself reported that it started nothing, the command may have
// started before the first event.
func failure(ctx context.Context, err error, started bool) error {
	var apiErr *emma.APIError
	switch {
	case started || ctx.Err() != nil:
		return &StreamError{Err: err}
	case errors.As(err, &apiErr) && refused(apiErr):
		return apiErr
	case reportsNothingStarted(err):
		return &NotStartedError{Err: err}
	case notStarted(err):
		return err
	}
	return &StreamError{Err: err}
}

// refused reports whether e shows that the gateway did not forward the start.
// A 401 or 403 is always the gateway's own. The other statuses may also come from
// behind the gateway, after it forwarded the start, so they count only with what
// the gateway's own refusals carry: a reason, or a 404 that names what is gone.
func refused(e *emma.APIError) bool {
	switch e.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return true
	case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity:
		return e.Reason() != "" || Gone(e)
	}
	return false
}

// Gone reports whether e is the gateway's own 404 for an instance or a microVM
// that does not exist.
func Gone(e *emma.APIError) bool {
	return e.StatusCode == http.StatusNotFound &&
		(strings.Contains(e.Message, "Product Instance not found") || strings.Contains(e.Message, "microVM sandbox not found"))
}

// reportsNothingStarted reports whether err is the agent's own error frame
// with a code that is only sent before the process is forked (envd: a frozen
// cgroup, a deadline before the fork). connect.IsWireError tells the agent's
// frame from an error the client made for a cut connection or a proxy's HTTP
// status, which carry the same codes.
func reportsNothingStarted(err error) bool {
	if !connect.IsWireError(err) {
		return false
	}
	c := connect.CodeOf(err)
	return c == connect.CodeUnavailable || c == connect.CodeDeadlineExceeded
}

// notStarted reports whether err shows the agent did not take the start
// request: it refused it, or no connection was made.
func notStarted(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodeUnauthenticated, connect.CodePermissionDenied, connect.CodeNotFound, connect.CodeInvalidArgument,
		connect.CodeFailedPrecondition, connect.CodeUnimplemented, connect.CodeResourceExhausted:
		return true
	}
	var dns *net.DNSError
	var op *net.OpError
	return errors.As(err, &dns) || errors.As(err, &op) && op.Op == "dial"
}

func write(d *process.ProcessEvent_DataEvent, stdout, stderr io.Writer) error {
	var err error
	switch {
	case d.GetStdout() != nil:
		_, err = stdout.Write(d.GetStdout())
	case d.GetStderr() != nil:
		_, err = stderr.Write(d.GetStderr())
	case d.GetPty() != nil:
		_, err = stdout.Write(d.GetPty())
	}
	return err
}
