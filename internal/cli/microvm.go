package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"connectrpc.com/connect"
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
	return &cobra.Command{
		Use:   "exec ID -- CMD [ARGS...]",
		Short: "Run a command in a microVM",
		Long: `Run a command in the microVM of product instance ID and print its stdout and
stderr as it runs. A paused microVM is resumed first. The command runs as
given, without a shell: use -- sh -c '…' for pipes and variables. Stdin is
not passed.

The exit code is 0 when the command exited 0, 7 (COMMAND_FAILED,
details.exitCode) when it exited non-zero or by a signal. -o json prints
{instanceId, sandboxId, exitCode, stdout, stderr} once the command ended.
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
			return a.exec(cmd.Context(), s, in, microVMID, args[1], args[2:])
		},
	}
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

// execResult is what -o json prints for emma microvm exec.
type execResult struct {
	InstanceID string `json:"instanceId" yaml:"instanceId"`
	MicroVMID  string `json:"sandboxId" yaml:"sandboxId"`
	ExitCode   int    `json:"exitCode" yaml:"exitCode"`
	Stdout     string `json:"stdout" yaml:"stdout"`
	Stderr     string `json:"stderr" yaml:"stderr"`
}

func (a *App) exec(ctx context.Context, s config.Settings, in *emma.Instance, microVMID, cmd string, args []string) error {
	sc := &microvm.Client{Domain: s.MicroVMDomain, APIKey: s.MicroVMAPIKey, HTTP: a.HTTPClient}
	sb, err := sc.Connect(ctx, microVMID)
	if err != nil {
		return microVMError(ctx, err)
	}
	// A person reads the output as it comes; a document needs all of it.
	stream := a.format == output.Table || a.format == output.Name
	var stdout, stderr bytes.Buffer
	outW, errW := io.Writer(&stdout), io.Writer(&stderr)
	if stream {
		outW, errW = a.IO.Out, a.IO.Err
	}
	res, err := sc.Exec(ctx, sb, cmd, args, outW, errW)
	if err != nil {
		return microVMError(ctx, err)
	}
	if !stream {
		if err := a.render(output.View{Data: execResult{
			InstanceID: in.ProductInstanceId.String(), MicroVMID: microVMID, ExitCode: res.ExitCode,
			Stdout: stdout.String(), Stderr: stderr.String(),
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
