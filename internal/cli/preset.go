package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/preset"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/output"
	"github.com/emma-community/emma-cli-v3/internal/planfile"
)

func (a *App) presetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "preset",
		Short: "List, read, create and delete presets",
		Long: `A preset is a saved, reusable order configuration (ORDER_TEMPLATE), a
workflow (WORKFLOW) or the company's tag directory (TAG_DIRECTORY), pinned to
product versions.

  emma preset list              the presets your app can see
  emma preset get ID            one preset and its definition
  emma preset create -f FILE    save a new preset from a YAML or JSON file
  emma preset delete ID         delete it (asks; --yes)`,
	}
	cmd.AddCommand(a.presetListCmd(), a.presetGetCmd(), a.presetCreateCmd(), a.presetDeleteCmd())
	return cmd
}

type presetListFlags struct {
	pageFlags
	types, statuses []string
	key             string
}

func (a *App) presetListCmd() *cobra.Command {
	var f presetListFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List presets",
		Long: `List the presets your app can see that are not deleted (--status DELETED
asks for those). -o json prints {items, page, size, total} of the SDK's
Preset; -o name the preset ids. Needs READ.`,
		Example: `  emma preset list --type ORDER_TEMPLATE
  emma preset list --key my-preset -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pr, err := f.request()
			if err != nil {
				return err
			}
			filter := emma.PresetFilter{Key: f.key}
			for _, t := range upper(f.types) {
				filter.Types = append(filter.Types, emma.PresetType(t))
			}
			for _, s := range upper(f.statuses) {
				filter.Statuses = append(filter.Statuses, emma.PresetLifecycleStatus(s))
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			pg, err := c.Presets().List(cmd.Context(), filter, pr)
			if err != nil {
				return err
			}
			rows := make([][]string, 0, len(pg.Content))
			names := make([]string, 0, len(pg.Content))
			for _, p := range pg.Content {
				rows = append(rows, []string{p.PresetId.String(), p.PresetKey, string(p.PresetType), p.Name,
					fmt.Sprint(p.VersionNo), string(p.VersionStatus), scopeText(p)})
				names = append(names, p.PresetId.String())
			}
			err = a.render(output.View{
				Data:    output.NewList(pg.Content, pg.Number, pg.Size, int64(pg.TotalElements)),
				Headers: []string{"ID", "KEY", "TYPE", "NAME", "VERSION", "STATUS", "SCOPE"}, Rows: rows, Names: names,
			})
			a.listHint(len(pg.Content), pg.Number, pg.Size, int64(pg.TotalElements))
			return err
		},
	}
	f.bind(cmd)
	cmd.Flags().StringSliceVar(&f.types, "type", nil, "keep presets of these types: ORDER_TEMPLATE, WORKFLOW, TAG_DIRECTORY (repeatable)")
	cmd.Flags().StringSliceVar(&f.statuses, "status", nil, "keep presets with versions in these states: DRAFT, PUBLISHED, DELETED (repeatable)")
	cmd.Flags().StringVar(&f.key, "key", "", "keep the preset with this presetKey")
	return cmd
}

func scopeText(p emma.Preset) string {
	if p.ScopeLevel == nil {
		return "-"
	}
	return string(*p.ScopeLevel)
}

func presetView(p *emma.Preset) output.View {
	var rows [][]string
	add := func(k, v string) { rows = append(rows, []string{k, v}) }
	add("Preset:", p.PresetId.String())
	add("Key:", p.PresetKey)
	add("Name:", p.Name)
	add("Type:", string(p.PresetType))
	add("Version:", fmt.Sprintf("%d (%s)", p.VersionNo, p.VersionStatus))
	scope := scopeText(*p)
	if p.ScopeId != nil {
		scope += " " + *p.ScopeId
	}
	add("Scope:", scope)
	deployable := "yes"
	if !p.IsDeployable {
		deployable = "no"
		if p.UndeployableReason != nil {
			deployable += " (" + string(*p.UndeployableReason) + ")"
		}
	}
	add("Deployable:", deployable)
	for _, l := range p.Definition.Products {
		add("Product:", l.ProductKey+" "+l.EphemeralId.String())
	}
	add("Updated:", timeText(&p.UpdatedAt))
	return output.View{Data: p, Rows: rows, Names: []string{p.PresetId.String()}}
}

func (a *App) presetGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get ID",
		Short: "Show a preset",
		Long:  "Show a preset at its current version. -o json prints the SDK's Preset, with its definition. Needs READ.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("preset id", args[0])
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			p, err := c.Presets().Get(cmd.Context(), id)
			if err != nil {
				return err
			}
			return a.render(presetView(p))
		},
	}
}

func (a *App) presetCreateCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "create -f FILE",
		Short: "Save a new preset from a file",
		Long: `Save a new preset from a YAML or JSON file: the SDK's PresetRequest. Unknown
fields are an error. Two conveniences: without scopeLevel and scopeId the
preset is placed in your project (PROJECT and its id), and a product without
ephemeralId gets a fresh one. Each product pins its catalog version: its
productId and nodeVersionIds are ` + "`emma product get KEY -o json`" + `'s productId and
nodeVersionId. Needs MANAGE.

  presetKey: my-network          # stable slug
  presetType: ORDER_TEMPLATE
  name: My network
  description: optional
  definition:
    products:
      - productKey: network
        scopeType: project
        productId: …
        nodeVersionIds: [ … ]

-o name prints the preset id.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := a.readPreset(file)
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			if req.ScopeLevel == nil && req.ScopeId == nil {
				sc, err := c.Scope(cmd.Context())
				if err != nil {
					return err
				}
				level, id := preset.PROJECT, sc.ProjectID.String()
				req.ScopeLevel, req.ScopeId = &level, &id
			}
			p, err := c.Presets().Create(cmd.Context(), req, emma.WithIdempotencyKey(a.newID()))
			if err != nil {
				return presetCreateFailed(err, req.PresetKey)
			}
			return a.render(presetView(p))
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "preset file, YAML or JSON (- for stdin)")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

// presetCreateFailed adds to a preset create whose outcome is unknown the
// presetKey and how to recover: the preset may exist, and running create
// again meets the permanent presetKey uniqueness (409), so look first.
func presetCreateFailed(err error, presetKey string) error {
	var placement *emma.PlacementError
	if !errors.As(err, &placement) {
		return err
	}
	return &exitcode.Annotated{Err: err, Extra: map[string]any{"presetKey": presetKey},
		Note: fmt.Sprintf("the preset may have been saved: check `emma preset list --key %s` and compare it with your file; do not run create again blindly", presetKey)}
}

// readPreset reads a preset file into the SDK's request, strictly, and
// mints the missing product ephemeral ids.
func (a *App) readPreset(file string) (emma.PresetRequest, error) {
	var req emma.PresetRequest
	var data []byte
	var err error
	if file == "-" {
		data, err = io.ReadAll(a.IO.In)
	} else {
		data, err = os.ReadFile(file) //nolint:gosec // the user names the file to read
	}
	if err != nil {
		return req, exitcode.Usagef("--file: %v", err)
	}
	doc, err := planfile.ParseDocument(data, "preset file")
	if err != nil {
		return req, exitcode.Usagef("%v", err)
	}
	if err := planfile.CheckKeys(doc, req, "preset file"); err != nil {
		return req, exitcode.Usagef("%v", err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return req, exitcode.Usagef("preset file: %v", err)
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return req, exitcode.Usagef("preset file: %v", err)
	}
	// The request type decodes itself leniently (it carries a union), so
	// unknown fields are found by encoding it again: a key of the file with
	// a value that the encoding lacks was dropped.
	back, err := json.Marshal(req)
	if err != nil {
		return req, exitcode.Usagef("preset file: %v", err)
	}
	var again any
	_ = json.Unmarshal(back, &again)
	var asRead any
	_ = json.Unmarshal(raw, &asRead)
	if path := dropped(asRead, again, ""); path != "" {
		return req, exitcode.Usagef("preset file: unknown field %q", path)
	}
	for i := range req.Definition.Products {
		if req.Definition.Products[i].EphemeralId == uuid.Nil {
			req.Definition.Products[i].EphemeralId = a.newID()
		}
	}
	return req, nil
}

// dropped returns the path of the first key of file that has a value but
// is missing from encoded, or "".
func dropped(file, encoded any, path string) string {
	switch f := file.(type) {
	case map[string]any:
		e, _ := encoded.(map[string]any)
		keys := make([]string, 0, len(f))
		for k := range f {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sub := k
			if path != "" {
				sub = path + "." + k
			}
			ev, ok := e[k]
			if !ok && !isEmpty(f[k]) {
				return sub
			}
			if p := dropped(f[k], ev, sub); p != "" {
				return p
			}
		}
	case []any:
		e, _ := encoded.([]any)
		for i, v := range f {
			var ev any
			if i < len(e) {
				ev = e[i]
			}
			if p := dropped(v, ev, fmt.Sprintf("%s[%d]", path, i)); p != "" {
				return p
			}
		}
	}
	return ""
}

// isEmpty reports whether a JSON value is one an encoding may omit.
func isEmpty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case bool:
		return !t
	case float64:
		return t == 0
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

// PresetDeleted is what preset delete prints.
type PresetDeleted struct {
	PresetID uuid.UUID `json:"presetId"`
	Deleted  bool      `json:"deleted"`
}

func (a *App) presetDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete ID",
		Short: "Delete a preset",
		Long: `Delete a preset. Orders already placed from it are untouched. Asks first;
without a terminal pass --yes. Needs MANAGE.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("preset id", args[0])
			if err != nil {
				return err
			}
			if err := a.IO.Confirm(a.yes, fmt.Sprintf("Delete preset %s?", id)); err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			if err := c.Presets().Delete(cmd.Context(), id); err != nil {
				return deleteOutcome(err, "preset", id)
			}
			return a.render(output.View{
				Data: PresetDeleted{PresetID: id, Deleted: true},
				Rows: [][]string{{"Deleted preset:", id.String()}}, Names: []string{id.String()},
			})
		},
	}
}
