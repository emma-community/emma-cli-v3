// Package completion holds the dynamic shell completions of the emma CLI.
// Completions of API nouns (products, instances…) arrive with those nouns.
package completion

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/output"
)

// Func is a cobra completion function.
type Func = func(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective)

// ContextNames completes the names of the contexts in the config file that
// load reads, describing each with its contour. It completes nothing once
// maxArgs arguments are given (-1 for no limit).
func ContextNames(load func() (*config.Config, error), maxArgs int) Func {
	return func(_ *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
		if maxArgs >= 0 && len(args) >= maxArgs {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		cfg, err := load()
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		var out []cobra.Completion
		for _, c := range cfg.Contexts {
			if !strings.HasPrefix(c.Name, toComplete) {
				continue
			}
			desc := c.Contour
			if c.APIURL != "" {
				desc = c.APIURL
			}
			out = append(out, cobra.CompletionWithDesc(c.Name, desc))
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

// Formats completes the -o values.
func Formats(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
	out := make([]cobra.Completion, 0, len(output.Formats))
	for _, f := range output.Formats {
		out = append(out, string(f))
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// Contours completes the --contour values.
func Contours(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
	return append([]cobra.Completion(nil), config.Contours...), cobra.ShellCompDirectiveNoFileComp
}
