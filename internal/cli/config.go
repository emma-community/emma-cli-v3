package cli

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/emma-community/emma-cli-v3/internal/completion"
	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/output"
)

func (a *App) configCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show and edit the config file's contexts",
		Long: `Show and edit the contexts in the config file (--config, else $` + config.EnvConfig + `,
else ~/.emma/v3/config.yaml). Client secrets and microVM API keys are never
printed.

EMMA_CLIENT_ID, EMMA_CLIENT_SECRET, EMMA_API_URL, EMMA_PROJECT_GROUP_ID,
EMMA_MICROVM_DOMAIN and EMMA_MICROVM_API_KEY win over the selected context,
field by field.`,
	}
	cmd.AddCommand(a.configViewCmd(), a.getContextsCmd(), a.useContextCmd(), a.configSetCmd())
	return cmd
}

func (a *App) configViewCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "view",
		Short: "Print the config file with secrets redacted",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			red := cfg.Redacted()
			switch a.format {
			case output.Table:
				// A person reads the file as it is: YAML.
				var buf bytes.Buffer
				if err := output.Render(&buf, output.YAML, output.View{Data: red}); err != nil {
					return err
				}
				_, err := a.IO.Out.Write(buf.Bytes())
				return err
			default:
				return a.render(output.View{Data: red, Names: contextNames(red.Contexts)})
			}
		},
	}
}

func (a *App) getContextsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get-contexts",
		Short: "List the contexts",
		Long:  "List the contexts; * marks the current one. -o name prints the names.",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			red := cfg.Redacted().Contexts
			rows := make([][]string, 0, len(red))
			for _, c := range red {
				cur := ""
				if c.Name == cfg.CurrentContext {
					cur = "*"
				}
				rows = append(rows, []string{cur, c.Name, firstOf(c.APIURL, c.Contour), c.ClientID, c.ProjectGroup, c.Project})
			}
			return a.render(output.View{
				Data:    output.NewList(red, 0, len(red), int64(len(red))),
				Headers: []string{"CURRENT", "NAME", "CONTOUR/URL", "CLIENT-ID", "PROJECT-GROUP", "PROJECT"},
				Rows:    rows,
				Names:   contextNames(red),
			})
		},
	}
}

func (a *App) useContextCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "use-context NAME",
		Short:             "Make a context the current one",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completion.ContextNames(a.loadConfig, 1),
		RunE: func(_ *cobra.Command, args []string) error {
			path := a.configPath()
			cfg, err := config.Load(path)
			if err != nil {
				return err
			}
			name := args[0]
			if cfg.Context(name) == nil {
				return exitcode.Usagef("no such context %q in %s", name, path)
			}
			cfg.CurrentContext = name
			if err := config.Save(cfg, path); err != nil {
				return err
			}
			return a.render(output.View{
				Data:  map[string]string{"current-context": name},
				Rows:  [][]string{{fmt.Sprintf("Switched to context %q.", name)}},
				Names: []string{name},
			})
		},
	}
}

// settableKeys are the context fields `config set` edits. Credentials are
// set only by `auth login`, which checks them.
var settableKeys = []string{"contour", "api-url", "project-group", "project", "microvm-domain", "microvm-api-key"}

func (a *App) configSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set KEY VALUE",
		Short: "Set a field of a context",
		Long: `Set a field of a context (--context, else the current one):

  contour          dev, staging or prod; clears api-url
  api-url          API base URL including /external; "" clears it
  project-group    project group UUID; "" clears it
  project          project UUID of a service app without a project of its
                   own (granted several projects or the whole company); set
                   project-group with it; "" clears it
  microvm-domain   base domain of the microVM runtime, e.g.
                   microvm.example.com; "" clears it
  microvm-api-key  your company's microVM API key, read from stdin: the
                   value must be "-"; never printed

Credentials are changed with emma auth login, which checks them.
EMMA_MICROVM_DOMAIN and EMMA_MICROVM_API_KEY win over the file.`,
		Args:      cobra.ExactArgs(2),
		ValidArgs: settableKeys,
		RunE: func(_ *cobra.Command, args []string) error {
			path := a.configPath()
			cfg, err := config.Load(path)
			if err != nil {
				return err
			}
			name := firstOf(a.contextFlag, cfg.CurrentContext)
			ctx := cfg.Context(name)
			if ctx == nil {
				return exitcode.Usagef("no context to set: run `emma auth login` or pass --context")
			}
			value := args[1]
			if args[0] == "microvm-api-key" {
				// A key on the command line lands in the shell history.
				if value != "-" {
					return exitcode.Usagef("microvm-api-key: pass - and the key on stdin, or set %s", config.EnvMicroVMAPIKey)
				}
				// On a terminal the key is typed without echo.
				read := a.IO.ReadLine
				if a.IO.InTTY() {
					read = func() (string, error) { return a.IO.Secret("MicroVM API key", "") }
				}
				if value, err = read(); err != nil {
					return err
				}
				if value == "" {
					return exitcode.Usagef("microvm-api-key -: stdin is empty")
				}
			}
			if err := setField(ctx, args[0], value); err != nil {
				return err
			}
			if err := config.Save(cfg, path); err != nil {
				return err
			}
			red := ctx.Redacted()
			return a.render(output.View{
				Data:  red,
				Rows:  [][]string{{fmt.Sprintf("Context %q: %s set.", name, args[0])}},
				Names: []string{name},
			})
		},
	}
}

func setField(ctx *config.Context, key, value string) error {
	switch key {
	case "contour":
		if !config.ValidContour(value) {
			return exitcode.Usagef("contour %q: want dev, staging or prod", value)
		}
		ctx.Contour, ctx.APIURL = value, ""
	case "api-url":
		ctx.APIURL = value
	case "project-group":
		if value != "" {
			if g, err := uuid.Parse(value); err != nil || g == uuid.Nil {
				return exitcode.Usagef("project-group %q is not a UUID", value)
			}
		}
		ctx.ProjectGroup = value
	case "project":
		if value != "" {
			if p, err := uuid.Parse(value); err != nil || p == uuid.Nil {
				return exitcode.Usagef("project %q is not a UUID", value)
			}
		}
		ctx.Project = value
	case "microvm-domain":
		if value != "" && !microvm.ValidDomain(value) {
			return exitcode.Usagef("microvm-domain %q: want a bare domain such as microvm.example.com", value)
		}
		ctx.MicroVMDomain = value
	case "microvm-api-key":
		ctx.MicroVMAPIKey = value
	default:
		return exitcode.Usagef("unknown key %q: want one of %s", key, strings.Join(settableKeys, ", "))
	}
	return nil
}

func contextNames(cs []config.Context) []string {
	names := make([]string, 0, len(cs))
	for _, c := range cs {
		names = append(names, c.Name)
	}
	return names
}
