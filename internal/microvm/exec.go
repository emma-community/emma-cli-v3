package microvm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"connectrpc.com/connect"

	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process/processconnect"
)

// KillGrace is how long a command has to end after SIGTERM before SIGKILL;
// KillConfirm how long the CLI then waits for its end before it gives up.
var (
	KillGrace   = 5 * time.Second
	KillConfirm = 2 * time.Second
)

// ExecOptions are the options of [Client.Exec].
type ExecOptions struct {
	// Lease is the microVM's lifetime that the CLI keeps extending while the
	// command runs; 0 is the runtime's default, 300 s.
	Lease time.Duration
	// Timeout, when positive, ends the command after it: SIGTERM, then
	// SIGKILL. 0 lets it run as long as it does.
	Timeout time.Duration
}

// KillReason is why the CLI ended a command.
type KillReason int

// The reasons to end a command.
const (
	KilledByTimeout KillReason = iota + 1
	KilledByCancel
)

// KilledError is a command that ended after the CLI signalled it. Result is
// how it ended.
type KilledError struct {
	Reason KillReason
	Result *Result
}

// Error says the command was terminated.
func (e *KilledError) Error() string {
	return "the command was terminated; child processes may still run"
}

// UnkilledError is a command the CLI meant to end whose end it did not see:
// it may still be running. Signalled reports whether the agent took a signal.
type UnkilledError struct {
	Reason    KillReason
	Signalled bool
	Err       error
}

// Error says the command may still be running, and why.
func (e *UnkilledError) Error() string {
	if e.Signalled {
		return "the command was signalled but did not end; it may still be running: " + e.Err.Error()
	}
	return "the command was not signalled (" + e.Err.Error() + "); it may still be running"
}

// Unwrap returns the cause.
func (e *UnkilledError) Unwrap() error { return e.Err }

// leaseDuration is the lifetime a connect and a refresh ask for.
func leaseDuration(l time.Duration) time.Duration { return l }

// Exec runs cmd with args in sb, writing its stdout and stderr to the
// writers as it runs. Stdin is closed. The command runs as it is, without a
// shell: pass "sh", "-c", "…" for one.
func (c *Client) Exec(ctx context.Context, sb *MicroVM, cmd string, args []string, stdout, stderr io.Writer, _ ExecOptions) (*Result, error) {
	domain := c.Domain
	if sb.Domain != nil && *sb.Domain != "" {
		domain = *sb.Domain
	}
	base := fmt.Sprintf("https://%d-%s.%s", envdPort, sb.MicroVMID, domain)
	client := processconnect.NewProcessClient(c.http(), base)
	noStdin := false
	req := connect.NewRequest(&process.StartRequest{
		Process: &process.ProcessConfig{Cmd: cmd, Args: args},
		Stdin:   &noStdin,
	})
	if sb.EnvdAccessToken != nil {
		req.Header().Set("X-Access-Token", *sb.EnvdAccessToken)
	}
	stream, err := client.Start(ctx, req)
	if err != nil {
		return nil, failure(ctx, err, false)
	}
	defer func() { _ = stream.Close() }()
	// Any message of the agent, a keepalive included, shows it took the request.
	started := false
	for stream.Receive() {
		started = true
		ev := stream.Msg().GetEvent()
		switch {
		case ev.GetData() != nil:
			if err := write(ev.GetData(), stdout, stderr); err != nil {
				return nil, err
			}
		case ev.GetEnd() != nil:
			end := ev.GetEnd()
			return &Result{ExitCode: int(end.GetExitCode()), Exited: end.GetExited(), Status: end.GetStatus(), Error: end.GetError()}, nil
		}
	}
	err = stream.Err()
	if err == nil {
		err = errors.New("the agent closed the stream before the command ended")
	}
	return nil, failure(ctx, err, started)
}
