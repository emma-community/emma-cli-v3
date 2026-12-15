package cli

import (
	"context"
	"fmt"
	"io"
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

// leaseOf is the lifetime the microVM of in was ordered with (its
// timeoutSeconds attribute); 0 when it has none.
func leaseOf(_ *emma.Instance) time.Duration { return 0 }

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
}

// execOutputCap is how much of each of stdout and stderr a json or yaml
// document keeps. A table or name run streams to the terminal and has no cap.
const execOutputCap = 16 << 20

func (a *App) exec(ctx context.Context, s config.Settings, in *emma.Instance, microVMID, cmd string, args []string, timeout time.Duration) error {
	sc := &microvm.Client{Domain: s.MicroVMDomain, APIKey: s.MicroVMAPIKey, HTTP: a.HTTPClient, Clock: a.timers}
	lease := leaseOf(in)
	sb, err := sc.Connect(ctx, microVMID, lease)
	if err != nil {
		return microVMError(ctx, err)
	}
	// A person reads the output as it comes; a document needs all of it.
	stream := a.format == output.Table || a.format == output.Name
	stdout, stderr := newCappedBuffer(execOutputCap), newCappedBuffer(execOutputCap)
	outW, errW := io.Writer(stdout), io.Writer(stderr)
	if stream {
		outW, errW = a.IO.Out, a.IO.Err
	}
	res, err := sc.Exec(ctx, sb, cmd, args, outW, errW, microvm.ExecOptions{Lease: lease, Timeout: timeout})
	if err != nil {
		return microVMError(ctx, err)
	}
	if !stream {
		if err := a.render(output.View{Data: execResult{
			InstanceID: in.ProductInstanceId.String(), MicroVMID: microVMID, ExitCode: res.ExitCode,
			Stdout: string(stdout.Bytes()), Stderr: string(stderr.Bytes()),
			Truncated: stdout.Truncated() || stderr.Truncated(),
		}}); err != nil {
			return err
		}
	}
	if !res.Exited || res.ExitCode != 0 {
		status := res.Status
		if res.Error != "" {
			status = strings.TrimSpace(status + " " + res.Error)
		}
		return &exitcode.CommandError{ExitCode: res.ExitCode, Status: status}
	}
	return nil
}
