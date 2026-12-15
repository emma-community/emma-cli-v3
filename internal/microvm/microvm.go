// Package microvm runs commands in a microVM: a microVM that a microVM order
// created. It talks to two endpoints of the microVM runtime:
//
//   - the API, https://api.{domain}: POST /v2/sandboxes/{id}/connect with the
//     company's microVM API key (X-API-Key) resumes a paused microVM and
//     returns its access token. The key can connect, but the runtime refuses
//     it to create or delete a microVM: that is done by order only.
//   - the agent in the microVM, https://49983-{id}.{domain}: the Process
//     service of envd (connect protocol, envd/process), with the access token
//     (X-Access-Token), starts the command and streams its output.
package microvm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
)

// envdPort is the port of the agent in every microVM; the runtime's proxy
// routes https://{port}-{microVM id}.{domain} to it.
const envdPort = 49983

// Client calls the microVM runtime of one domain with one API key.
type Client struct {
	// Domain is the runtime's base domain, e.g. microvm.example.com.
	Domain string
	// APIKey is the company's microVM API key; it is never printed.
	APIKey string
	// HTTP sends the requests; nil is a client with the SDK's connect and
	// header timeouts. Redirects are never followed.
	HTTP *http.Client
	// Clock makes the timers of a running command; nil is the wall clock.
	Clock Clock
	// Warn gets the warnings, such as a refused extension of the microVM's
	// lifetime; nil drops them. During Exec it is called from a goroutine of
	// its own, which Exec waits for only briefly: a Warn that blocks may get
	// the last warnings after Exec returned, or never.
	Warn func(msg string)
}

// MicroVM is what a connect returns.
type MicroVM struct {
	// runtime wire name: the e2b runtime still calls it sandboxID; the CLI calls it microVM.
	MicroVMID       string  `json:"sandboxID"`
	EnvdAccessToken *string `json:"envdAccessToken,omitempty"`
	// Domain, when the runtime returns it, is where the microVM's traffic is
	// served; it wins over the client's domain.
	Domain *string `json:"domain,omitempty"`

	// connected is when the connect that returned it was sent: the lease it
	// asked for runs from then.
	connected time.Time
	// lease is the lifetime that connect gave it: the one asked for or, when
	// the runtime refused that, the runtime's default.
	lease time.Duration
}

// leaseOr is the lifetime the connect that returned m gave it; requested
// for one that no connect of this client returned.
func (m *MicroVM) leaseOr(requested time.Duration) time.Duration {
	if m.lease == 0 {
		return requested
	}
	return m.lease
}

// connectedAt is when the connect that returned m was sent; now for one that
// no connect of this client returned.
func (m *MicroVM) connectedAt(c Clock) time.Time {
	if m.connected.IsZero() {
		return c.Now()
	}
	return m.connected
}

// APIError is an answer of the runtime's API that is not a success.
type APIError struct {
	StatusCode int
	Message    string
}

// Error returns the status and the runtime's message.
func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("microVM API answered %d", e.StatusCode)
	}
	return fmt.Sprintf("microVM API answered %d: %s", e.StatusCode, e.Message)
}

// StreamError is a failure after the command was started: it may have run,
// in part or to the end. Lease, when set, is the last refused extension of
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
	return "the command was started, its outcome is unknown: " + e.Err.Error()
}

// Unwrap returns the cause.
func (e *StreamError) Unwrap() error { return e.Err }

// transport bounds connecting and waiting for an answer's headers like the
// SDK's, and leaves a running command's stream unbounded.
var transport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	t.TLSHandshakeTimeout = 10 * time.Second
	t.ResponseHeaderTimeout = 120 * time.Second
	return t
}()

// connectTimeout bounds a connect, which may resume a paused microVM.
const connectTimeout = 2 * time.Minute

// http is the client the requests go with. It follows no redirect: the API
// key and the access token must never reach another host.
func (c *Client) http() *http.Client {
	hc := http.Client{Transport: transport}
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &hc
}

// Connect resumes the microVM if it is paused and returns its access token.
// It asks the runtime to keep the microVM running for the lease (0 is the
// runtime's default, 300 s); a runtime that refuses that lifetime (400) is
// asked once more without one, and the refusal is a warning.
func (c *Client) Connect(ctx context.Context, microVMID string, lease time.Duration) (*MicroVM, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	u := "https://api." + c.Domain + "/v2/sandboxes/" + url.PathEscape(microVMID) + "/connect"
	seconds := int(leaseDuration(lease) / time.Second)
	body := []byte(fmt.Sprintf(`{"timeout":%d}`, seconds))
	sb, err := c.connect(ctx, u, body)
	if err == nil {
		sb.lease = leaseDuration(lease)
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest {
		if sb, err = c.connect(ctx, u, nil); err == nil {
			sb.lease = defaultLease
			c.warn(fmt.Sprintf("the runtime refused a microVM lifetime of %d s (%s); the CLI extends it by the runtime's default lifetime, %d s", seconds, apiErr.Message, int(defaultLease/time.Second)))
		}
	}
	return sb, err
}

// connect sends one connect, with body when it is not nil.
func (c *Client) connect(ctx context.Context, u string, body []byte) (*MicroVM, error) {
	var rd io.Reader = http.NoBody
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-Key", c.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	sent := c.clock().Now()
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		// A cut answer is a network failure, like one with no answer.
		return nil, &url.Error{Op: "read", URL: u, Err: err}
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		return nil, &APIError{StatusCode: resp.StatusCode, Message: e.Message}
	}
	var sb MicroVM
	if err := json.Unmarshal(b, &sb); err != nil || sb.MicroVMID == "" {
		return nil, &APIError{StatusCode: resp.StatusCode, Message: "unreadable connect answer"}
	}
	sb.connected = sent
	return &sb, nil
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
// unless the agent refused it, was never reached, or itself reported that it
// started nothing, the command may have started before the first event.
func failure(ctx context.Context, err error, started bool) error {
	switch {
	case started || ctx.Err() != nil:
		return &StreamError{Err: err}
	case reportsNothingStarted(err):
		return &NotStartedError{Err: err}
	case notStarted(err):
		return err
	}
	return &StreamError{Err: err}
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

// IsAuth reports whether err is the runtime refusing the key or the token.
func IsAuth(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden
	}
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		return cerr.Code() == connect.CodeUnauthenticated || cerr.Code() == connect.CodePermissionDenied
	}
	return false
}

// ValidDomain reports whether d is a bare domain name, without scheme, path
// or port.
func ValidDomain(d string) bool {
	return d != "" && !strings.ContainsAny(d, "/:@ ") && !strings.HasPrefix(d, ".") && !strings.HasSuffix(d, ".")
}
