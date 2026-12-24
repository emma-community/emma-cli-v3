package cli

import (
	"fmt"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/completion"
	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/output"
)

// defaultContext is the context login saves to when none is named or current.
const defaultContext = "default"

func (a *App) authCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Log in and out with service-app credentials",
	}
	cmd.AddCommand(a.loginCmd(), a.logoutCmd())
	return cmd
}

type loginFlags struct {
	clientID, clientSecret string
	secretStdin            bool
	contour, apiURL        string
	projectGroup, project  string
}

func (a *App) loginCmd() *cobra.Command {
	var f loginFlags
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Check service-app credentials and save them as a context",
		Long: `Check a service app's credentials against the API and save them in a config
context, which becomes the current one.

The context is --context, else the current context, else "default". The
client secret comes from --client-secret, --client-secret-stdin, $` + emma.EnvClientSecret + `,
or a prompt on a terminal; without a terminal the CLI never prompts.`,
		Example: `  emma auth login --contour dev --client-id my-app --context dev
  printf '%s\n' "$SECRET" | emma auth login --contour dev --client-id my-app --client-secret-stdin`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return a.login(cmd, f) },
	}
	fl := cmd.Flags()
	fl.StringVar(&f.clientID, "client-id", "", "service-app client id (default $"+emma.EnvClientID+")")
	fl.StringVar(&f.clientSecret, "client-secret", "", "service-app client secret; prefer --client-secret-stdin, which keeps it out of shell history")
	fl.BoolVar(&f.secretStdin, "client-secret-stdin", false, "read the client secret from the first line of stdin")
	fl.StringVar(&f.contour, "contour", "", "emma environment: dev, staging or prod (default: the context's, else prod)")
	fl.StringVar(&f.apiURL, "api-url", "", "API base URL including /external, instead of a contour")
	fl.StringVar(&f.projectGroup, "project-group", "", "project group UUID to save; login fails if it is not the project's group")
	fl.StringVar(&f.project, "project", "", "project UUID to save, for a service app without a project of its own; needs its project group too")
	cmd.MarkFlagsMutuallyExclusive("client-secret", "client-secret-stdin")
	cmd.MarkFlagsMutuallyExclusive("contour", "api-url")
	_ = cmd.RegisterFlagCompletionFunc("contour", completion.Contours)
	return cmd
}

func (a *App) login(cmd *cobra.Command, f loginFlags) error {
	path := a.configPath()
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	name := firstOf(a.contextFlag, cfg.CurrentContext, defaultContext)
	ctx := config.Context{Name: name}
	if existing := cfg.Context(name); existing != nil {
		ctx = *existing
	}

	ctx.ClientID = firstOf(f.clientID, a.Getenv(emma.EnvClientID))
	if ctx.ClientID == "" {
		return exitcode.Usagef("--client-id is required (or set %s)", emma.EnvClientID)
	}
	if ctx.ClientSecret, err = a.loginSecret(f); err != nil {
		return err
	}
	switch {
	case f.apiURL != "":
		ctx.APIURL, ctx.Contour = f.apiURL, ""
	case f.contour != "":
		if !config.ValidContour(f.contour) {
			return exitcode.Usagef("--contour %q: want dev, staging or prod", f.contour)
		}
		ctx.APIURL, ctx.Contour = "", f.contour
	case ctx.APIURL == "" && ctx.Contour == "":
		ctx.Contour = "prod"
	}
	// Only the flags save a project and a group: those the context had do not
	// outlive a login.
	ctx.Project, ctx.ProjectGroup = f.project, f.projectGroup
	if f.projectGroup != "" {
		if _, err := uuid.Parse(f.projectGroup); err != nil {
			return exitcode.Usagef("--project-group %q is not a UUID", f.projectGroup)
		}
	}
	if f.project != "" {
		if p, err := uuid.Parse(f.project); err != nil || p == uuid.Nil {
			return exitcode.Usagef("--project %q is not a UUID", f.project)
		}
	}

	s, err := config.Resolve(&config.Config{CurrentContext: name, Contexts: []config.Context{ctx}}, name, noEnv)
	if err != nil {
		return err
	}
	// Reading the group proves the key against the API, so a pinned group,
	// from the environment too, must not skip it.
	c, err := a.newClient(cmd.Context(), s, emma.WithGroupLookup())
	if err != nil {
		return fmt.Errorf("login failed, nothing saved: %w", err)
	}
	scope, err := c.Scope(cmd.Context())
	switch {
	case err != nil:
	case s.Project != uuid.Nil && s.Project != scope.ProjectID:
		// The project a token names wins, so the flag would be ignored.
		err = exitcode.Usagef("--project %s is not the service app's own project %s", s.Project, scope.ProjectID)
	case s.ProjectGroup != uuid.Nil && s.ProjectGroup != scope.ProjectGroupID:
		err = exitcode.Usagef("--project-group %s is not the project's group %s", s.ProjectGroup, scope.ProjectGroupID)
	}
	if err != nil {
		return fmt.Errorf("login failed, nothing saved: %w", err)
	}

	cfg.SetContext(ctx)
	cfg.CurrentContext = name
	if err := config.Save(cfg, path); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(a.IO.Err, "Logged in; context %q saved to %s and made current.\n", name, path)
	// Without the flag, login itself read the variable. A token that names its
	// project, and with it a permission level, keeps it over any valid one.
	env, err := uuid.Parse(a.Getenv(emma.EnvProjectID))
	if f.project != "" && (scope.PermissionLevel == "" || err != nil || env == uuid.Nil) {
		a.warnOfEnv(emma.EnvProjectID, "project", scope.ProjectID)
	}
	a.warnOfEnv(emma.EnvProjectGroupID, "project group", scope.ProjectGroupID)
	return a.render(identityOf(name, c.BaseURL(), scope).view())
}

// warnOfEnv says when the variable differs from the id this login checked:
// later commands let the variable win.
func (a *App) warnOfEnv(variable, what string, checked uuid.UUID) {
	v := a.Getenv(variable)
	if v == "" {
		return
	}
	switch id, err := uuid.Parse(v); {
	case err != nil || id == uuid.Nil:
		_, _ = fmt.Fprintf(a.IO.Err, "Warning: later commands fail until %s=%q, not a %s UUID, is unset or set to %s\n",
			variable, v, what, checked)
	case id != checked:
		_, _ = fmt.Fprintf(a.IO.Err, "Warning: later commands use %s=%q, not the %s %s this login checked\n",
			variable, v, what, checked)
	}
}

// loginSecret returns the client secret from the flag, stdin, the
// environment or, on a terminal only, a prompt.
func (a *App) loginSecret(f loginFlags) (string, error) {
	if f.clientSecret != "" {
		return f.clientSecret, nil
	}
	if f.secretStdin {
		v, err := a.IO.ReadLine()
		if err != nil {
			return "", err
		}
		if v == "" {
			return "", exitcode.Usagef("--client-secret-stdin: stdin is empty")
		}
		return v, nil
	}
	if v := a.Getenv(emma.EnvClientSecret); v != "" {
		return v, nil
	}
	v, err := a.IO.Secret("Client secret", "--client-secret or --client-secret-stdin")
	if err != nil {
		return "", err
	}
	if v == "" {
		return "", exitcode.Usagef("the client secret is empty")
	}
	return v, nil
}

func (a *App) logoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Remove a context and its stored credentials",
		Long: `Remove a context (--context, else the current one) and its stored client
secret from the config file. Asks first on a terminal; without one, pass --yes.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			path := a.configPath()
			cfg, err := config.Load(path)
			if err != nil {
				return err
			}
			name := firstOf(a.contextFlag, cfg.CurrentContext)
			if name == "" {
				return exitcode.Usagef("no current context: pass --context")
			}
			if cfg.Context(name) == nil {
				return exitcode.Usagef("no such context %q in %s", name, path)
			}
			if err := a.IO.Confirm(a.yes, fmt.Sprintf("Remove context %q and its client secret from %s?", name, path)); err != nil {
				return err
			}
			cfg.DeleteContext(name)
			if err := config.Save(cfg, path); err != nil {
				return err
			}
			return a.render(output.View{
				Data:  map[string]any{"context": name, "removed": true},
				Rows:  [][]string{{fmt.Sprintf("Logged out: context %q removed.", name)}},
				Names: []string{name},
			})
		},
	}
}

func firstOf(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func noEnv(string) string { return "" }
