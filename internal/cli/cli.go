// Package cli is the emma command tree. [Run] executes one command line and
// returns its exit code (see package exitcode); [Main] is the binary's entry.
package cli

import (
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

	configFlag  string
	contextFlag string
	outputFlag  string
	yes         bool
	format      output.Format
}

// Main runs the process's command line and returns its exit code.
func Main() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return Run(ctx, os.Args[1:], cmdutil.System(), os.Getenv)
}

// Run executes args and returns the exit code. Errors are written to the
// error stream: as {error, status, code, details} under -o json or yaml,
// else as one "Error: …" line.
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
	// A failure before PersistentPreRunE (a bad flag) still honours a
	// valid -o seen so far.
	f, perr := output.ParseFormat(a.outputFlag)
	if perr != nil {
		f = output.Table
	}
	_ = output.RenderError(a.IO.Err, f, err)
	return exitcode.Of(err)
}

// Root returns the command tree bound to a.
func (a *App) Root() *cobra.Command {
	root := &cobra.Command{
		Use:   "emma",
		Short: "emma command-line interface for the new-architecture API",
		Long: `emma manages emma cloud resources through the new-architecture customer API.

Every command takes -o json for programs; exit codes are a contract
(0 ok, 1 usage, 2 API refusal, 3 order failed, 4 timeout, 5 outcome unknown,
6 auth). The CLI never prompts without a terminal.`,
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
		a.productCmd(), a.providerCmd(), a.planCmd(), a.applyCmd(), a.orderCmd(), a.instanceCmd(), a.presetCmd())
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

// newClient builds an SDK client from s. Every setting is passed as an
// explicit option, so the SDK's own reading of the environment never
// overrides what the CLI resolved.
func (a *App) newClient(ctx context.Context, s config.Settings) (*emma.Client, error) {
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
	if a.HTTPClient != nil {
		opts = append(opts, emma.WithHTTPClient(a.HTTPClient))
	}
	c, err := emma.New(ctx, opts...)
	if err != nil {
		return nil, exitcode.Usagef("%v", err)
	}
	return c, nil
}
