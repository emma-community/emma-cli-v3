package cli

import (
	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/output"
)

// Identity is who the CLI acts as: the service app's scope and permission
// level, from emma.Client.Scope.
type Identity struct {
	Context         string    `json:"context"`
	APIURL          string    `json:"apiUrl"`
	CompanyID       uuid.UUID `json:"companyId"`
	ProjectGroupID  uuid.UUID `json:"projectGroupId"`
	ProjectID       uuid.UUID `json:"projectId"`
	PermissionLevel string    `json:"permissionLevel"`
}

func identityOf(context, apiURL string, s emma.Scope) Identity {
	return Identity{
		Context: context, APIURL: apiURL,
		CompanyID: s.CompanyID, ProjectGroupID: s.ProjectGroupID, ProjectID: s.ProjectID,
		PermissionLevel: s.PermissionLevel,
	}
}

func (id Identity) view() output.View {
	ctx := id.Context
	if ctx == "" {
		ctx = "(environment)"
	}
	return output.View{
		Data: id,
		Rows: [][]string{
			{"Context:", ctx},
			{"API URL:", id.APIURL},
			{"Company:", id.CompanyID.String()},
			{"Project group:", id.ProjectGroupID.String()},
			{"Project:", id.ProjectID.String()},
			{"Permission:", id.PermissionLevel},
		},
		Names: []string{id.ProjectID.String()},
	}
}

func (a *App) whoamiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Show the company, project group, project and permission level of the credentials",
		Long: `Show who the CLI acts as: the service app's company, project group and
project, and its permission level (READ, OPERATE or MANAGE). Writes need MANAGE.
The level is empty for a key whose token names no project: the API then decides
per project.

-o name prints the project id.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, s, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			scope, err := c.Scope(cmd.Context())
			if err != nil {
				return err
			}
			return a.render(identityOf(s.Context, c.BaseURL(), scope).view())
		},
	}
}
