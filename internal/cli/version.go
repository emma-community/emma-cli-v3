package cli

import (
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/buildinfo"
	"github.com/emma-community/emma-cli-v3/internal/output"
)

// VersionInfo is what `emma version` reports.
type VersionInfo struct {
	CLI       string `json:"cli"`
	SDK       string `json:"sdk"`
	GoVersion string `json:"go"`
	Commit    string `json:"commit"`
}

func (a *App) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show the CLI and SDK versions",
		Long:  "Show the CLI version, the emma-go-sdk-v3 version linked into it, and the Go toolchain.\n\n-o name prints the CLI version.",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			bi := buildinfo.Read()
			v := VersionInfo{CLI: bi.Version, SDK: emma.Version(), GoVersion: bi.GoVersion, Commit: bi.Commit}
			rows := [][]string{{"emma-cli", v.CLI}, {"emma-go-sdk-v3", v.SDK}, {"go", v.GoVersion}}
			if v.Commit != "" {
				rows = append(rows, []string{"commit", v.Commit})
			}
			return a.render(output.View{Data: v, Rows: rows, Names: []string{v.CLI}})
		},
	}
}
