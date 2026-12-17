package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/output"
)

// MicroVMIDAttribute is the attribute of a microVM instance that names its
// microVM in the runtime. The microVM product sets it (the order's
// connector reports the id); it is the one name both sides share.
const MicroVMIDAttribute = "sandboxId"

func (a *App) microVMCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "microvm",
		Short: "Run commands in microVMs",
		Long: `A microVM is made by ordering the product with key micro-vm (emma apply);
it is deleted with emma instance delete. These commands work inside one.

  emma microvm exec ID -- CMD [ARGS...]   run a command and print its output

They need the microVM runtime's domain and your company's microVM API key:
emma config set microvm-domain DOMAIN and, with the key on stdin,
emma config set microvm-api-key -; or EMMA_MICROVM_DOMAIN and
EMMA_MICROVM_API_KEY.`,
	}
	cmd.AddCommand(a.microVMExecCmd())
	return cmd
}

func (a *App) microVMExecCmd() *cobra.Command {
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "exec ID -- CMD [ARGS...]",
		Short: "Run a command in a microVM",
		Long: `Run a command in the microVM of product instance ID and print its stdout and
stderr as it runs. A paused microVM is resumed first. The command runs as
given, without a shell: use -- sh -c '…' for pipes and variables. Stdin is
not passed.

The exit code is 0 when the command exited 0, 7 (COMMAND_FAILED,
details.exitCode) when it exited non-zero or by a signal. -o json prints
{instanceId, sandboxId, exitCode, stdout, stderr} once the command ended; a
document holds at most 16 MiB of stdout and 16 MiB of stderr, and says
"truncated": true when it dropped the rest.

The CLI keeps the microVM alive while the command runs. A refused extension
of its lifetime is a warning (stderr; "warnings" in a -o json document,
details.warnings in an error document), not an error. --timeout D terminates
the command after D (SIGTERM, then SIGKILL 5 s later): exit 4 (TIMEOUT,
details.killed). The timeout plus the kill's reserve (the 5 s kill grace,
the 2 s confirm and the 3 s start slack: 10 s) must fit the agent's
ten-digit deadline (9999999999 ms), or the command exits 1 before
connecting. Ctrl-C or SIGTERM terminates it the same way: exit 130 or
143 (INTERRUPTED, details.killed); a second one ends the CLI at once, with no
document, and the command may still run. Child processes of the command may
still run. When the command's end is not seen after SIGKILL, the exit is 5:
it may still be running. An output write that fails makes the CLI terminate
the command the same way: exit 5, the command may still be running or may
have ended; one that fails while the command is already being terminated
keeps that exit and warns that the output is cut short. A write that fails
on the final -o json or -o yaml document keeps a confirmed exit (4, 130, 143,
7) and adds the write error to the message; a command that succeeded exits 1
with the write error. A closed pipe
(| head) ends the CLI by SIGPIPE: no signal is sent, the command runs on.
Needs READ on the instance and the microVM settings (emma microvm --help).`,
		Example: `  emma microvm exec 5b9c… -- echo ok
  emma microvm exec 5b9c… -o json -- sh -c 'uname -a; ls /'`,
		Args: func(cmd *cobra.Command, args []string) error {
			if cmd.ArgsLenAtDash() != 1 || len(args) < 2 {
				return exitcode.Usagef("want ID -- CMD [ARGS...]")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("instance id", args[0])
			if err != nil {
				return err
			}
			if timeout < 0 {
				return exitcode.Usagef("--timeout %s: want a positive duration, or 0 for none", timeout)
			}
			if !microvm.TimeoutFits(timeout) {
				return exitcode.Usagef("--timeout %s: too long: the timeout plus the kill's reserve (10 s) exceeds the agent's %d ms deadline",
					timeout, microvm.MaxConnectTimeoutMS)
			}
			s, err := a.settings()
			if err != nil {
				return err
			}
			if err := checkMicroVMSettings(s); err != nil {
				return err
			}
			c, err := a.newClient(cmd.Context(), s)
			if err != nil {
				return err
			}
			in, err := c.Instances().Get(cmd.Context(), id)
			if err != nil {
				return err
			}
			microVMID, err := microVMIDOf(in)
			if err != nil {
				return err
			}
			return a.exec(cmd.Context(), s, in, microVMID, args[1], args[2:], timeout)
		},
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "end the command after this long (SIGTERM, then SIGKILL 5 s later); 0 never")
	return cmd
}

func checkMicroVMSettings(s config.Settings) error {
	switch {
	case s.MicroVMDomain == "":
		return exitcode.Usagef("no microVM domain: run `emma config set microvm-domain DOMAIN` or set %s", config.EnvMicroVMDomain)
	case !microvm.ValidDomain(s.MicroVMDomain):
		return exitcode.Usagef("microVM domain %q: want a bare domain such as microvm.example.com", s.MicroVMDomain)
	case s.MicroVMAPIKey == "":
		return &exitcode.AuthError{Err: fmt.Errorf(
			"no microVM API key: run `emma config set microvm-api-key -` or set %s", config.EnvMicroVMAPIKey)}
	}
	return nil
}

func microVMIDOf(in *emma.Instance) (string, error) {
	v, ok := attribute(in, MicroVMIDAttribute)
	if s, isString := v.(string); ok && isString && s != "" {
		return s, nil
	}
	return "", &exitcode.RefusedError{Code: "NOT_A_MICROVM",
		Msg: fmt.Sprintf("instance %s (product %s) has no %s attribute: it is not a microVM, or its order has not finished",
			in.ProductInstanceId, in.ProductKey, MicroVMIDAttribute),
		Details: map[string]any{"instanceId": in.ProductInstanceId, "productKey": in.ProductKey}}
}

// LeaseAttribute is the attribute of a microVM instance with the lifetime,
// in seconds, the microVM was ordered with.
const LeaseAttribute = "timeoutSeconds"

// leaseOf is the lifetime the microVM of in was ordered with: its
// timeoutSeconds attribute when that is a positive whole number of seconds;
// 0, the runtime's default, otherwise.
func leaseOf(in *emma.Instance) time.Duration {
	v, _ := attribute(in, LeaseAttribute)
	var seconds float64
	switch n := v.(type) {
	case float64:
		seconds = n
	case int:
		seconds = float64(n)
	case string:
		seconds, _ = strconv.ParseFloat(n, 64)
	}
	if seconds <= 0 || seconds != math.Trunc(seconds) || seconds > math.MaxInt32 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// execResult is what -o json prints for emma microvm exec.
type execResult struct {
	InstanceID string `json:"instanceId" yaml:"instanceId"`
	MicroVMID  string `json:"sandboxId" yaml:"sandboxId"`
	ExitCode   int    `json:"exitCode" yaml:"exitCode"`
	Stdout     string `json:"stdout" yaml:"stdout"`
	Stderr     string `json:"stderr" yaml:"stderr"`
	// Truncated is set when stdout or stderr went past execOutputCap and the
	// rest was dropped; it is left out of a whole document.
	Truncated bool `json:"truncated,omitempty" yaml:"truncated,omitempty"`
	// Warnings are what a person would read on stderr, such as a refused
	// extension of the microVM's lifetime; left out when there are none.
	Warnings []string `json:"warnings,omitempty" yaml:"warnings,omitempty"`
}

// execOutputCap is how much of each of stdout and stderr a json or yaml
// document keeps. A table or name run streams to the terminal and has no cap.
const execOutputCap = 16 << 20

func (a *App) exec(ctx context.Context, s config.Settings, in *emma.Instance, microVMID, cmd string, args []string, timeout time.Duration) error {
	// A person reads the output as it comes; a document needs all of it, and
	// the warnings go into it: stderr holds one document under -o json.
	stream := a.format == output.Table || a.format == output.Name
	// The warnings come from a goroutine of the run's own, beside the writes
	// of the command's output.
	warnings := &warningLog{}
	warn := warnings.add
	errOut := a.errStream()
	if stream {
		// The connect's warning too: a stderr that stopped reading holds off
		// neither --timeout nor the exit code.
		warn = func(msg string) { errOut.writeDiagnostic([]byte("Warning: " + msg + "\n")) }
	}
	sc := &microvm.Client{Domain: s.MicroVMDomain, APIKey: s.MicroVMAPIKey, HTTP: a.HTTPClient, Clock: a.timers, Warn: warn}
	lease := leaseOf(in)
	sb, err := sc.Connect(ctx, microVMID, lease)
	if err != nil {
		return microVMError(ctx, err)
	}
	stdout, stderr := newCappedBuffer(execOutputCap), newCappedBuffer(execOutputCap)
	outW, errW := io.Writer(stdout), io.Writer(stderr)
	if stream {
		outW, errW = a.IO.Out, errOut
	}
	res, err := sc.Exec(ctx, sb, cmd, args, outW, errW, microvm.ExecOptions{Lease: lease, Timeout: timeout})
	var killed *microvm.KilledError
	if errors.As(err, &killed) {
		res = killed.Result
	} else if err != nil {
		return withWarnings(microVMError(ctx, err), warnings.all())
	}
	var outcome error
	switch {
	case killed != nil:
		outcome = killedError(ctx, killed, timeout)
	case !res.Exited || res.ExitCode != 0:
		outcome = &exitcode.CommandError{ExitCode: res.ExitCode, Status: statusOf(res)}
	}
	if stream {
		return outcome
	}
	rerr := a.render(output.View{Data: execResult{
		InstanceID: in.ProductInstanceId.String(), MicroVMID: microVMID, ExitCode: res.ExitCode,
		Stdout: string(stdout.Bytes()), Stderr: string(stderr.Bytes()),
		Truncated: stdout.Truncated() || stderr.Truncated(), Warnings: warnings.all(),
	}})
	if rerr == nil {
		return outcome
	}
	if outcome == nil {
		return withWarnings(rerr, warnings.all())
	}
	// A write failure of the final document keeps the confirmed outcome
	// (exit 4/130/143/7, details.killed) and adds the write error to it; the
	// warnings collected during the run stay in details.warnings.
	return withWarnings(errors.Join(outcome, rerr), warnings.all())
}

// withWarnings adds the warnings collected under -o json and -o yaml to the
// details of err: stderr then holds one document, and they are not lost.
func withWarnings(err error, warnings []string) error {
	if len(warnings) == 0 {
		return err
	}
	return &exitcode.Annotated{Err: err, Extra: map[string]any{"warnings": warnings}}
}

// statusOf is how the agent describes the end of a command.
func statusOf(res *microvm.Result) string {
	if res.Error == "" {
		return res.Status
	}
	return strings.TrimSpace(res.Status + " " + res.Error)
}

// killedError is a command the CLI terminated and saw end: exit 4 for
// --timeout, 130 or 143 for the user's signal.
func killedError(ctx context.Context, killed *microvm.KilledError, timeout time.Duration) error {
	status := statusOf(killed.Result)
	if killed.Reason == microvm.KilledByTimeout {
		return &exitcode.CommandTimeoutError{Status: status, Err: killed,
			Msg: fmt.Sprintf("the command ran past --timeout %s and was terminated (%s); child processes may still run", timeout, status)}
	}
	return &exitcode.InterruptedError{Signal: signalOf(ctx), Phase: exitcode.Killed, Err: killed,
		Msg: fmt.Sprintf("interrupted by %s: the command was terminated in the microVM (%s); child processes may still run", signalOf(ctx), status)}
}
