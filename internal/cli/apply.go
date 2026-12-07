package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/planfile"
)

type applyFlags struct {
	fileFlags
	waitFlags
	dryRun bool
}

func (a *App) applyCmd() *cobra.Command {
	var f applyFlags
	cmd := &cobra.Command{
		Use:   "apply -f FILE",
		Short: "Create a plan from a file, confirm its price and order it",
		Long: `Save the plan file as a plan, show its price, limit breaches and
prerequisites, ask, and order it: ` + "`plan create`" + ` then ` + "`plan order`" + ` in one go.
Without a terminal it never asks: pass --yes. --dry-run runs ` + "`plan check`" + `
instead and saves nothing.

If the saved plan cannot be ordered, or you decline, apply deletes the plan
it saved (exit 2 or 1). If the plan changes between the confirmation and the
order (409), it shows the new plan and asks again; with --yes or without a
terminal it exits 2 and keeps the plan, so you can review it and run
` + "`emma plan order ID`" + `.

-o json prints {plan, order, progress}: the SDK's Plan, Order and, with
--wait, the order's last status.` + waitLong + fileLong,
		Example: `  emma apply -f net.yaml
  emma apply -f vm.yaml --set 'products[0].attributes.cpuCount=4' --yes --wait -o json
  emma apply -f vm.yaml --dry-run`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if f.dryRun {
				return a.check(cmd, f.fileFlags)
			}
			return a.apply(cmd, f)
		},
	}
	f.bind(cmd)
	f.bindWait(cmd)
	cmd.Flags().BoolVar(&f.dryRun, "dry-run", false, "check the plan and save nothing (same as plan check)")
	return cmd
}

func (a *App) apply(cmd *cobra.Command, f applyFlags) error {
	req, err := a.load(f.fileFlags)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	c, _, err := a.client(ctx)
	if err != nil {
		return err
	}
	stringify(ctx, c, &req)
	plan, err := c.Plans().Create(ctx, planfile.PlanRequest(req))
	if err != nil {
		return planCreateFailed(err)
	}
	token, err := orderable(plan)
	if err != nil {
		a.showPlan("The plan was saved but cannot be ordered:", plan, false)
		return a.dropPlan(c, plan, err)
	}
	a.showPlan("", plan, a.prompts())
	if err := a.IO.Confirm(a.yes, orderQuestion(plan)); err != nil {
		return a.dropPlan(c, plan, err)
	}
	return a.order(cmd, c, plan.PlanId, plan, token, uuid.Nil, f.waitFlags)
}

// dropPlan deletes a plan apply saved but will not order, and returns
// cause, noting the plan's id if it could not be deleted.
func (a *App) dropPlan(c *emma.Client, p *emma.Plan, cause error) error {
	// The command's context may be what ended; the delete gets its own.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := c.Plans().Delete(ctx, p.PlanId); err != nil {
		return errors.Join(cause, fmt.Errorf("the plan apply saved was not deleted (emma plan delete %s): %w", p.PlanId, deleteOutcome(err, "plan", p.PlanId)))
	}
	if !a.format.Structured() {
		_, _ = fmt.Fprintf(a.IO.Err, "Deleted plan %s, which apply had saved.\n", p.PlanId)
	}
	return cause
}
