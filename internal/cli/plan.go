package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/output"
	"github.com/emma-community/emma-cli-v3/internal/planfile"
)

func (a *App) planCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Check, save, list, order and delete deployment plans",
		Long: `A deployment plan is a saved, priced set of product lines, ordered as a whole.
Every create goes through a plan:

  emma plan check  -f FILE      what the plan would be; saves nothing (the dry run)
  emma plan create -f FILE      save it; shows price, limit breaches, prerequisites, id
  emma plan order  ID           order it (asks first; --yes without a terminal)

` + "`emma apply -f FILE`" + ` does create, confirm and order in one go. Start a plan file
with ` + "`emma product template KEY`" + `.`,
	}
	cmd.AddCommand(a.planCheckCmd(), a.planCreateCmd(), a.planGetCmd(), a.planListCmd(), a.planDeleteCmd(), a.planOrderCmd())
	return cmd
}

// fileFlags are the plan file and its --set overrides.
type fileFlags struct {
	file string
	sets []string
}

const setHelp = `PATH=VALUE: override one value of the plan file (repeatable), for example
products[0].attributes.cpuCount=4, products[virtual-machine].attributes.cpuCount=4
(the line of that productKey) or products[*].attributes.providerAccountId=ID (every
line that has it); VALUE is read as YAML, quote it to force a string`

func (f *fileFlags) bind(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&f.file, "file", "f", "", "plan file, YAML or JSON (- for stdin)")
	cmd.Flags().StringArrayVar(&f.sets, "set", nil, setHelp)
	_ = cmd.MarkFlagRequired("file")
}

// load reads the plan file and applies the --set overrides.
func (a *App) load(f fileFlags) (emma.PlanCheckRequest, error) {
	var r io.Reader
	if f.file == "-" {
		r = a.IO.In
	} else {
		fh, err := os.Open(f.file) //nolint:gosec // the user names the file to read
		if err != nil {
			return emma.PlanCheckRequest{}, exitcode.Usagef("--file: %v", err)
		}
		defer func() { _ = fh.Close() }()
		r = fh
	}
	req, err := planfile.Load(r, f.sets, a.newID)
	if err != nil {
		return req, exitcode.Usagef("%v", err)
	}
	return req, nil
}

// stringify reads the definitions of the products whose lines hold a
// number and sends as text each number given for a string attribute
// (planfile.Stringify). A definition it cannot read leaves its lines as
// they are: the platform then says what is wrong with them.
func stringify(ctx context.Context, c *emma.Client, req *emma.PlanCheckRequest) {
	keys := planfile.NumberLines(*req)
	defs := make([]*emma.ProductDetail, len(keys))
	var wg sync.WaitGroup
	for i, k := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defs[i], _ = c.Products().Get(ctx, k)
		}()
	}
	wg.Wait()
	byKey := make(map[string]*emma.ProductDetail, len(keys))
	for i, k := range keys {
		byKey[k] = defs[i]
	}
	planfile.Stringify(req, byKey)
}

const fileLong = `

The plan file is YAML or JSON:

  name: my-network               # the plan's name
  products:                      # one or more product lines
    - productKey: network
      operationType: CREATE      # default CREATE
      attributes:                # KEY: VALUE, or the SDK's [{attributeKey, value}]
        name: my-network

A line without ephemeralId gets a new one. Other line fields (quantity,
productInstanceId, links, answeredRelations, …) are the SDK's PlanProductWrite
fields as they are. A "<required: …>" placeholder left by ` + "`emma product template`" + `
is refused.

--set PATH=VALUE overrides one value before the plan is sent: PATH is dotted
map keys with list selectors: [N] an index (products[0].attributes.cpuCount),
[KEY] the one line of that productKey (products[subnet].attributes.cidr), [*]
every line where the rest of the path exists
(products[*].attributes.providerAccountId). A missing key is created, [N] one
past the end appends; [*] only fills what is there. VALUE is one YAML value:
4, true, null, [a, b] and {k: v} are typed, anything else is a string; quote
it to force a string (name="007"). A number given for an attribute the
catalogue types as a string (customerKey=20940) is sent as that text.`

func (a *App) planCheckCmd() *cobra.Command {
	var f fileFlags
	cmd := &cobra.Command{
		Use:   "check -f FILE",
		Short: "Show what a plan would be, without saving it",
		Long: `Project and price a plan file without saving anything (the dry run): whether
it can be ordered, its price, limit breaches, the prerequisites the platform
adds, blockers and the attributes still open. Needs MANAGE.

It exits 0 when the check ran, even if the plan cannot be ordered:
-o json carries isExecutable and blockers.` + fileLong,
		Example: `  emma plan check -f net.yaml
  emma plan check -f vm.yaml --set 'products[0].attributes.cpuCount=4' -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return a.check(cmd, f) },
	}
	f.bind(cmd)
	return cmd
}

func (a *App) check(cmd *cobra.Command, f fileFlags) error {
	req, err := a.load(f)
	if err != nil {
		return err
	}
	c, _, err := a.client(cmd.Context())
	if err != nil {
		return err
	}
	stringify(cmd.Context(), c, &req)
	chk, err := c.Plans().Check(cmd.Context(), req)
	if err != nil {
		return err
	}
	return a.render(planCheckView(chk))
}

func (a *App) planCreateCmd() *cobra.Command {
	var f fileFlags
	cmd := &cobra.Command{
		Use:   "create -f FILE",
		Short: "Save a plan and show its price, limits, prerequisites and id",
		Long: `Save a plan file as a deployment plan in your project and show it: id, price,
limit breaches, the prerequisites the platform added, blockers. It orders
nothing; order it with ` + "`emma plan order ID`" + `. Needs MANAGE.

-o name prints the plan id; -o json the SDK's Plan, with projectionToken.` + fileLong,
		Example: `  id=$(emma plan create -f net.yaml -o name)
  emma plan order "$id"`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := a.load(f)
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			stringify(cmd.Context(), c, &req)
			p, err := c.Plans().Create(cmd.Context(), planfile.PlanRequest(req))
			if err != nil {
				return planCreateFailed(err)
			}
			return a.render(planView(p))
		},
	}
	f.bind(cmd)
	return cmd
}

// planCreateFailed adds to a plan create whose outcome is unknown how to
// recover: a draft plan holds no resources and costs nothing, so the plan
// is looked up and a duplicate deleted; re-running plan create is safe.
func planCreateFailed(err error) error {
	var placement *emma.PlacementError
	if !errors.As(err, &placement) {
		return err
	}
	return &exitcode.Annotated{Err: err,
		Note: "the plan may have been saved: look for it with `emma plan list` and delete a duplicate (a draft costs nothing, so running plan create again is safe)"}
}

func parseID(what, s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, exitcode.Usagef("%s %q is not a UUID", what, s)
	}
	return id, nil
}

func (a *App) planGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get ID",
		Short: "Show a plan",
		Long:  "Show a saved plan: price, limit breaches, prerequisites, blockers. -o json prints the SDK's Plan.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("plan id", args[0])
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			p, err := c.Plans().Get(cmd.Context(), id)
			if err != nil {
				return err
			}
			return a.render(planView(p))
		},
	}
}

func (a *App) planListCmd() *cobra.Command {
	var pf pageFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the plans of your project",
		Long:  "List the saved plans of your project. -o name prints the plan ids.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pr, err := pf.request()
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			pg, err := c.Plans().List(cmd.Context(), pr)
			if err != nil {
				return err
			}
			err = a.render(planListView(pg))
			a.listHint(len(pg.Content), pg.Number, pg.Size, int64(pg.TotalElements))
			return err
		},
	}
	pf.bind(cmd)
	return cmd
}

// Deleted is what plan delete prints.
type Deleted struct {
	PlanID  uuid.UUID `json:"planId"`
	Deleted bool      `json:"deleted"`
}

func (a *App) planDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete ID",
		Short: "Delete a plan",
		Long: `Delete a saved plan. A plan holds no resources, so nothing else is touched.
Asks first; without a terminal pass --yes.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("plan id", args[0])
			if err != nil {
				return err
			}
			if err := a.IO.Confirm(a.yes, fmt.Sprintf("Delete plan %s?", id)); err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			if err := c.Plans().Delete(cmd.Context(), id); err != nil {
				return deleteOutcome(err, "plan", id)
			}
			return a.render(output.View{
				Data: Deleted{PlanID: id, Deleted: true},
				Rows: [][]string{{"Deleted plan:", id.String()}}, Names: []string{id.String()},
			})
		},
	}
}

type orderFlags struct {
	token string
	key   keyFlag
	waitFlags
}

func (a *App) planOrderCmd() *cobra.Command {
	var f orderFlags
	cmd := &cobra.Command{
		Use:   "order ID",
		Short: "Order a saved plan",
		Long: `Order a saved plan. The CLI reads the plan, shows its price and asks; the
order names the plan's projection token, so what is ordered is what was
shown. --projection-token sends a token you saw earlier (from
` + "`plan create -o json`" + `) instead of reading the plan.

If the plan changed since (someone edited it, or the platform re-priced it),
the broker refuses with 409: the CLI shows the plan as it is now and asks
again. With --yes or without a terminal it never orders a changed plan: it
exits 2 and the JSON error's details carry the new plan.

The order is returned at once; --wait blocks until it completes (exit 0),
fails (3) or --timeout passes while it runs (4). Exit 5 means the order may
or may not have been placed: check before ordering again, or replay it:
the error names the key (and, under -o json, the plan id and projection
token), and the same key with the same plan and token never orders twice:

  emma plan order ID --idempotency-key KEY --projection-token TOKEN

Needs MANAGE.` + waitLong,
		Example: `  emma plan order 0b7f… --wait
  emma plan order "$id" --projection-token "$token" --yes -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("plan id", args[0])
			if err != nil {
				return err
			}
			key, err := f.key.parse()
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			var plan *emma.Plan
			token := f.token
			if token == "" {
				if plan, err = c.Plans().Get(cmd.Context(), id); err != nil {
					return err
				}
				if token, err = orderable(plan); err != nil {
					return err
				}
				a.showPlan("", plan, a.prompts())
				if err := a.IO.Confirm(a.yes, orderQuestion(plan)); err != nil {
					return err
				}
			} else if err := a.IO.Confirm(a.yes, fmt.Sprintf("Order plan %s?", id)); err != nil {
				return err
			}
			return a.order(cmd, c, id, plan, token, key, f.waitFlags)
		},
	}
	f.key.bindKey(cmd)
	cmd.Flags().StringVar(&f.token, "projection-token", "", "the plan's projectionToken as you saw it (default: read the plan now)")
	f.bindWait(cmd)
	return cmd
}

// orderable returns the plan's projection token, or refuses a plan that
// cannot be ordered.
func orderable(p *emma.Plan) (string, error) {
	if p.IsExecutable && p.ProjectionToken != nil {
		return *p.ProjectionToken, nil
	}
	return "", &exitcode.RefusedError{
		Code:    "PLAN_NOT_EXECUTABLE",
		Msg:     fmt.Sprintf("plan %s cannot be ordered: %d blockers (see `emma plan get %s`)", p.PlanId, len(deref(p.Blockers)), p.PlanId),
		Details: map[string]any{"planId": p.PlanId, "blockers": deref(p.Blockers)},
	}
}

func orderQuestion(p *emma.Plan) string {
	return fmt.Sprintf("Order plan %q for %s?", p.Name, planInfoOf(p).price())
}

// showPlan writes a plan's table to stderr for a person: always under table
// and name output, and under json and yaml only when force (a prompt
// follows, so someone is reading).
func (a *App) showPlan(header string, p *emma.Plan, force bool) {
	if a.format.Structured() && !force {
		return
	}
	if header != "" {
		_, _ = fmt.Fprintln(a.IO.Err, header)
	}
	_ = output.Render(a.IO.Err, output.Table, planView(p))
}
