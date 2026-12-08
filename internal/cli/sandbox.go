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
	"github.com/emma-community/emma-cli-v3/internal/output"
	"github.com/emma-community/emma-cli-v3/internal/sandbox"
)

// SandboxIDAttribute is the attribute of a sandbox instance that names its
// sandbox in the runtime. The sandbox product sets it (the order's
// connector reports the id); it is the one name both sides share.
const SandboxIDAttribute = "sandboxId"

func (a *App) sandboxCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sandbox",
		Short: "Run commands in sandboxes",
		Long: `A sandbox is a microVM made by ordering the product sandbox (emma apply);
it is deleted with emma instance delete. These commands work inside one.

  emma sandbox exec ID -- CMD [ARGS...]   run a command and print its output

They need the sandbox runtime's domain and your company's sandbox API key:
emma config set sandbox-domain DOMAIN and, with the key on stdin,
emma config set sandbox-api-key -; or EMMA_SANDBOX_DOMAIN and
EMMA_SANDBOX_API_KEY.`,
	}
	cmd.AddCommand(a.sandboxExecCmd())
	return cmd
}

func (a *App) sandboxExecCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "exec ID -- CMD [ARGS...]",
		Short: "Run a command in a sandbox",
		Long: `Run a command in the sandbox of product instance ID and print its stdout and
stderr as it runs. A paused sandbox is resumed first. The command runs as
given, without a shell: use -- sh -c '…' for pipes and variables. Stdin is
not passed.

The exit code is 0 when the command exited 0, 7 (COMMAND_FAILED,
details.exitCode) when it exited non-zero or by a signal. -o json prints
{instanceId, sandboxId, exitCode, stdout, stderr} once the command ended.
Needs READ on the instance and the sandbox settings (emma sandbox --help).`,
		Example: `  emma sandbox exec 5b9c… -- echo ok
  emma sandbox exec 5b9c… -o json -- sh -c 'uname -a; ls /'`,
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
			if err := checkSandboxSettings(s); err != nil {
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
			sandboxID, err := sandboxIDOf(in)
			if err != nil {
				return err
			}
			return a.exec(cmd.Context(), s, in, sandboxID, args[1], args[2:])
		},
	}
}

func checkSandboxSettings(s config.Settings) error {
	switch {
	case s.SandboxDomain == "":
		return exitcode.Usagef("no sandbox domain: run `emma config set sandbox-domain DOMAIN` or set %s", config.EnvSandboxDomain)
	case !sandbox.ValidDomain(s.SandboxDomain):
		return exitcode.Usagef("sandbox domain %q: want a bare domain such as sandbox.example.com", s.SandboxDomain)
	case s.SandboxAPIKey == "":
		return &exitcode.AuthError{Err: fmt.Errorf(
			"no sandbox API key: run `emma config set sandbox-api-key -` or set %s", config.EnvSandboxAPIKey)}
	}
	return nil
}

func sandboxIDOf(in *emma.Instance) (string, error) {
	v, ok := attribute(in, SandboxIDAttribute)
	if s, isString := v.(string); ok && isString && s != "" {
		return s, nil
	}
	return "", &exitcode.RefusedError{Code: "NOT_A_SANDBOX",
		Msg: fmt.Sprintf("instance %s (product %s) has no %s attribute: it is not a sandbox, or its order has not finished",
			in.ProductInstanceId, in.ProductKey, SandboxIDAttribute),
		Details: map[string]any{"instanceId": in.ProductInstanceId, "productKey": in.ProductKey}}
}

// execResult is what -o json prints for emma sandbox exec.
type execResult struct {
	InstanceID string `json:"instanceId" yaml:"instanceId"`
	SandboxID  string `json:"sandboxId" yaml:"sandboxId"`
	ExitCode   int    `json:"exitCode" yaml:"exitCode"`
	Stdout     string `json:"stdout" yaml:"stdout"`
	Stderr     string `json:"stderr" yaml:"stderr"`
}

func (a *App) exec(ctx context.Context, s config.Settings, in *emma.Instance, sandboxID, cmd string, args []string) error {
	sc := &sandbox.Client{Domain: s.SandboxDomain, APIKey: s.SandboxAPIKey, HTTP: a.HTTPClient}
	sb, err := sc.Connect(ctx, sandboxID)
	if err != nil {
		return sandboxError(ctx, err)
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
		return sandboxError(ctx, err)
	}
	if !stream {
		if err := a.render(output.View{Data: execResult{
			InstanceID: in.ProductInstanceId.String(), SandboxID: sandboxID, ExitCode: res.ExitCode,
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

// sandboxError maps a failure of the sandbox runtime to the CLI's exit codes:
// a refused key or token is AUTH, another refusal API_REFUSAL, no usable
// answer before the command started NO_USABLE_ANSWER (safe to retry), and a
// failure after it started OUTCOME_UNKNOWN.
func sandboxError(ctx context.Context, err error) error {
	var started *sandbox.StreamError
	if errors.As(err, &started) {
		if cancelled(ctx, err) {
			return &exitcode.InterruptedError{Signal: signalOf(ctx), Phase: exitcode.Writing, Err: err,
				Msg: fmt.Sprintf("interrupted by %s while the command ran in the sandbox: it may still be running", signalOf(ctx))}
		}
		return &exitcode.OutcomeUnknownError{Msg: started.Error(), Err: err}
	}
	if cancelled(ctx, err) {
		return err
	}
	if sandbox.IsAuth(err) {
		return &exitcode.AuthError{Err: fmt.Errorf("the sandbox runtime refused the sandbox API key: %w", err)}
	}
	var apiErr *sandbox.APIError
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
			Message: "sandbox runtime: " + msg, Method: http.MethodPost, Path: "/v2/sandboxes/{id}/connect"}
	}
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		switch cerr.Code() {
		case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted,
			connect.CodeInternal, connect.CodeUnknown, connect.CodeAborted:
			return &exitcode.NoAnswerError{Err: fmt.Errorf("sandbox agent: %w", err)}
		}
		return &exitcode.RefusedError{Code: "SANDBOX_REFUSED", Msg: "sandbox agent refused the command: " + err.Error(),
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
