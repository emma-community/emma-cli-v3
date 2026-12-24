// Package cli is the emma command tree. [Run] executes one command line and
// returns its exit code (see package exitcode); [Main] is the binary's entry.
package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/buildinfo"
	"github.com/emma-community/emma-cli-v3/internal/cmdutil"
	"github.com/emma-community/emma-cli-v3/internal/completion"
	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/output"
)

// App is one run of the CLI: its streams, environment and global flags.
type App struct {
	IO *cmdutil.IOStreams
	// Getenv reads the environment; tests pass a map.
	Getenv func(string) string
	// HTTPClient, when set, is the SDK's HTTP client (tests).
	HTTPClient *http.Client

	// mintID and randSuffix, when set, replace the random line ids and
	// name suffixes (tests).
	mintID     func() uuid.UUID
	randSuffix func() string
	// waitOptions tunes how an order is polled (tests poll faster).
	waitOptions emma.WaitOptions
	// settleWindow, when set, replaces how long a day-2 operation under
	// --wait gives the instance to reach its target state (tests).
	settleWindow time.Duration
	// now, when set, replaces the clock an age is measured with (tests).
	now func() time.Time
	// timers, when set, makes the timers of emma microvm exec (tests).
	timers microvm.Clock
	// errOut is IO.Err shared by the goroutines of a run and the final error;
	// see errStream.
	errOut *syncWriter

	configFlag  string
	contextFlag string
	outputFlag  string
	yes         bool
	format      output.Format
}

// Main runs the process's command line and returns its exit code.
func Main() int {
	return runWithSignals(os.Args[1:], cmdutil.System(), os.Getenv, signal.Notify, signal.Stop)
}

// signalCause is the cause of the context a signal cancels: it tells the
// exit code which signal ended the command.
type signalCause struct{ sig os.Signal }

func (c *signalCause) Error() string { return "interrupted by " + c.sig.String() }

// runWithSignals runs args with a context that the first SIGINT or SIGTERM
// cancels, recording the signal as the cause. It then gives the signals back
// to the runtime (stop), so that a second one ends the process at once.
// notify and stop are signal.Notify and signal.Stop; tests inject their own.
func runWithSignals(args []string, streams *cmdutil.IOStreams, getenv func(string) string,
	notify func(chan<- os.Signal, ...os.Signal), stop func(chan<- os.Signal),
) int {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ch := make(chan os.Signal, 1)
	notify(ch, os.Interrupt, syscall.SIGTERM)
	defer stop(ch)
	go func() {
		select {
		case sig := <-ch:
			stop(ch)
			cancel(&signalCause{sig: sig})
		case <-ctx.Done():
		}
	}()
	return Run(ctx, args, streams, getenv)
}

// signalOf is the signal that cancelled ctx, SIGINT when it was not one.
func signalOf(ctx context.Context) os.Signal {
	var c *signalCause
	if errors.As(context.Cause(ctx), &c) {
		return c.sig
	}
	return os.Interrupt
}

// cancelled reports whether err is the cancellation of ctx. The HTTP client
// reports a cancelled request with the context's cause, which for a signal is
// not context.Canceled.
func cancelled(ctx context.Context, err error) bool {
	if ctx.Err() == nil {
		return false
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, context.Cause(ctx))
}

// classify turns an interrupt of a command that had written nothing into an
// [exitcode.InterruptedError], and marks an answerless failure of a request
// that wrote nothing as safe to retry. A write that may have been sent keeps
// its placement error (exit 5) and a wait its own interrupt (exit 4).
func classify(ctx context.Context, err error) error {
	var interrupted *exitcode.InterruptedError
	var placement *emma.PlacementError
	var noAnswer *exitcode.NoAnswerError
	switch {
	case errors.As(err, &interrupted), errors.As(err, &placement), errors.As(err, &noAnswer):
		return err
	case cancelled(ctx, err):
		sig := signalOf(ctx)
		return &exitcode.InterruptedError{Signal: sig, Phase: exitcode.BeforeWrite, Err: err,
			Msg: fmt.Sprintf("interrupted by %s before anything was written: nothing was ordered", sig)}
	case exitcode.Of(err) == exitcode.Unknown && exitcode.NoWrite(err):
		return &exitcode.NoAnswerError{Err: err}
	case errors.Is(err, emma.ErrProjectRequired):
		return exitcode.Usagef("%v; a service app without a project of its own needs both "+
			"its project (--project at login, `emma config set project UUID` after it, or %s) and that project's group "+
			"(--project-group at login, `emma config set project-group UUID` after it, or %s)",
			err, emma.EnvProjectID, emma.EnvProjectGroupID)
	}
	return err
}

// Run executes args and returns the exit code. Errors are written to the
// error stream, waited for diagnosticBudget at most: as {error, status, code,
// details} under -o json or yaml, else as one "Error: …" line.
func Run(ctx context.Context, args []string, streams *cmdutil.IOStreams, getenv func(string) string) int {
	return (&App{IO: streams, Getenv: getenv}).Run(ctx, args)
}

// Run executes args with a's streams and environment.
func (a *App) Run(ctx context.Context, args []string) int {
	root := a.Root()
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return exitcode.OK
	}
	err = classify(ctx, err)
	// A failure before PersistentPreRunE (a bad flag) still honours a
	// valid -o seen so far.
	f, perr := output.ParseFormat(a.outputFlag)
	if perr != nil {
		f = output.Table
	}
	var doc bytes.Buffer
	_ = output.RenderError(&doc, f, err)
	a.errStream().writeDiagnostic(doc.Bytes())
	return exitcode.Of(err)
}

// errStream is the error stream that a run's goroutines and the final error
// share.
func (a *App) errStream() *syncWriter {
	if a.errOut == nil {
		a.errOut = &syncWriter{w: a.IO.Err}
	}
	return a.errOut
}

// Root returns the command tree bound to a.
func (a *App) Root() *cobra.Command {
	root := &cobra.Command{
		Use:   "emma",
		Short: "emma command-line interface for the new-architecture API",
		Long: `emma manages emma cloud resources through the new-architecture customer API.

Every command takes -o json for programs; exit codes are a contract
(0 ok, 1 usage, 2 API refusal, 3 order failed, 4 timeout, 5 outcome unknown,
6 auth, 7 command in a microVM failed). The CLI never prompts without a
terminal.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(*cobra.Command, []string) error {
			f, err := output.ParseFormat(a.outputFlag)
			if err != nil {
				return exitcode.Usagef("--output: %v", err)
			}
			a.format = f
			return nil
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetIn(a.IO.In)
	root.SetOut(a.IO.Out)
	root.SetErr(a.IO.Err)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return exitcode.Usagef("%v", err) })

	pf := root.PersistentFlags()
	pf.StringVarP(&a.outputFlag, "output", "o", string(output.Table), "output format: table, json, yaml or name")
	pf.StringVar(&a.contextFlag, "context", "", "config context to use (default: the current context)")
	pf.BoolVarP(&a.yes, "yes", "y", false, "answer yes to every confirmation; required without a terminal")
	pf.StringVar(&a.configFlag, "config", "", "config file (default: $"+config.EnvConfig+" or ~/.emma/v3/config.yaml)")
	_ = root.RegisterFlagCompletionFunc("output", completion.Formats)
	_ = root.RegisterFlagCompletionFunc("context", completion.ContextNames(a.loadConfig, -1))

	root.AddCommand(a.authCmd(), a.configCmd(), a.whoamiCmd(), a.versionCmd(), a.completionCmd(),
		a.productCmd(), a.providerCmd(), a.planCmd(), a.applyCmd(), a.orderCmd(), a.instanceCmd(), a.presetCmd(), a.microVMCmd())
	return root
}

func (a *App) configPath() string { return config.Path(a.configFlag, a.Getenv) }

func (a *App) loadConfig() (*config.Config, error) { return config.Load(a.configPath()) }

func (a *App) render(v output.View) error { return output.Render(a.IO.Out, a.format, v) }

// settings resolves the context and environment the API is called with.
func (a *App) settings() (config.Settings, error) {
	cfg, err := a.loadConfig()
	if err != nil {
		return config.Settings{}, err
	}
	s, err := config.Resolve(cfg, a.contextFlag, a.Getenv)
	if errors.Is(err, config.ErrNoContext) {
		return s, exitcode.Usagef("%v: see `emma config get-contexts`", err)
	}
	return s, err
}

// client returns an SDK client for the resolved settings.
func (a *App) client(ctx context.Context) (*emma.Client, config.Settings, error) {
	s, err := a.settings()
	if err != nil {
		return nil, s, err
	}
	c, err := a.newClient(ctx, s)
	return c, s, err
}

// newClient builds an SDK client from s. Every setting s holds is passed as an
// explicit option, so the SDK's own reading of the environment never overrides
// what the CLI resolved; one s leaves empty the SDK may still read from there.
// The caller's extra options come on top.
func (a *App) newClient(ctx context.Context, s config.Settings, extra ...emma.Option) (*emma.Client, error) {
	if s.ClientID == "" || s.ClientSecret == "" {
		return nil, &exitcode.AuthError{Err: fmt.Errorf(
			"not logged in: run `emma auth login` or set %s and %s",
			emma.EnvClientID, emma.EnvClientSecret)}
	}
	opts := []emma.Option{
		emma.WithCredentials(s.ClientID, s.ClientSecret),
		emma.WithUserAgent(buildinfo.UserAgent()),
	}
	switch {
	case s.APIURL != "":
		opts = append(opts, emma.WithBaseURL(s.APIURL))
	case s.Contour != "":
		opts = append(opts, emma.WithContour(s.Contour))
	}
	if s.ProjectGroup != uuid.Nil {
		opts = append(opts, emma.WithProjectGroup(s.ProjectGroup))
	}
	if s.Project != uuid.Nil {
		opts = append(opts, emma.WithProject(s.Project))
	}
	if a.HTTPClient != nil {
		opts = append(opts, emma.WithHTTPClient(a.HTTPClient))
	}
	c, err := emma.New(ctx, append(opts, extra...)...)
	if err != nil {
		return nil, exitcode.Usagef("%v", err)
	}
	return c, nil
}
