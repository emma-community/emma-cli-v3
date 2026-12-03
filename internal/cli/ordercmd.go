package cli

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-cli-v3/internal/output"
)

func (a *App) orderCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "order",
		Short: "List, read and wait for orders",
		Long: `An order is what carries out a plan or a day-2 operation (pause, resume,
reboot, delete of a product instance). Orders are placed by ` + "`emma plan order`" + `,
` + "`emma apply`" + ` and ` + "`emma instance …`" + `; these commands read them back.

  emma order list               the project's orders, newest first
  emma order get ID             an order's status, stage, reason, steps
  emma order changes ID         what it did to each product instance
  emma order wait ID            block until it completes or fails`,
	}
	cmd.AddCommand(a.orderListCmd(), a.orderGetCmd(), a.orderChangesCmd(), a.orderWaitCmd())
	return cmd
}

type orderListFlags struct {
	pageFlags
	stages, sources []string
	plan, query     string
}

func (a *App) orderListCmd() *cobra.Command {
	var f orderListFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the orders of your project",
		Long: `List the orders of your project, newest first. -o name prints the order ids;
-o json the SDK's OrderSummary items. Needs READ.`,
		Example: `  emma order list --stage ATTENTION
  emma order list --plan 0b7f… -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pr, err := f.request()
			if err != nil {
				return err
			}
			filter := emma.OrderFilter{Stages: upper(f.stages), Sources: upper(f.sources), Query: f.query}
			if f.plan != "" {
				if filter.DeploymentPlanID, err = parseID("--plan", f.plan); err != nil {
					return err
				}
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			pg, err := c.Orders().List(cmd.Context(), filter, pr)
			if err != nil {
				return err
			}
			if err := a.render(orderListView(pg, pr)); err != nil {
				return err
			}
			a.listHint(len(pg.Content), pgPage(pg, pr), pgSize(pg, pr), pgTotal(pg))
			return nil
		},
	}
	f.bind(cmd)
	cmd.Flags().StringSliceVar(&f.stages, "stage", nil, "keep orders in these stages: DEPLOYING, DONE, ATTENTION (repeatable)")
	cmd.Flags().StringSliceVar(&f.sources, "source", nil, "keep orders from these sources: PLAN, INVENTORY, SCHEDULE, REMEDIATION, API (repeatable)")
	cmd.Flags().StringVar(&f.plan, "plan", "", "keep the orders placed from this plan id")
	cmd.Flags().StringVar(&f.query, "query", "", "free text matched against the order's name")
	return cmd
}

func upper(ss []string) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		out = append(out, strings.ToUpper(s))
	}
	return out
}

// pgPage, pgSize and pgTotal are the paging of an order page: the server's
// numbers, else the request's page and size and the count shown.
func pgPage(pg *emma.OrderPage, pr emma.PageRequest) int {
	if pg.Page.Number != nil {
		return int(*pg.Page.Number)
	}
	return pr.Page
}

func pgSize(pg *emma.OrderPage, pr emma.PageRequest) int {
	if pg.Page.Size != nil {
		return int(*pg.Page.Size)
	}
	return pr.Size
}

func pgTotal(pg *emma.OrderPage) int64 {
	if pg.Page.TotalElements != nil {
		return *pg.Page.TotalElements
	}
	return int64(len(pg.Content))
}

func orderListView(pg *emma.OrderPage, pr emma.PageRequest) output.View {
	rows := make([][]string, 0, len(pg.Content))
	names := make([]string, 0, len(pg.Content))
	for _, o := range pg.Content {
		source := "-"
		if o.Source != nil {
			source = *o.Source
		}
		rows = append(rows, []string{o.OrderId.String(), orEmpty(o.Name), o.Status, o.Stage, o.OrderType, source, timeText(o.CreatedAt)})
		names = append(names, o.OrderId.String())
	}
	return output.View{
		Data:    output.NewList(pg.Content, pgPage(pg, pr), pgSize(pg, pr), pgTotal(pg)),
		Headers: []string{"ID", "NAME", "STATUS", "STAGE", "TYPE", "SOURCE", "CREATED"}, Rows: rows, Names: names,
	}
}

func orEmpty(s *string) string {
	if s == nil || *s == "" {
		return "-"
	}
	return *s
}

func timeText(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func (a *App) orderGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get ID",
		Short: "Show an order's status",
		Long: `Show an order as order fulfilment tracks it: status, stage, failure reason,
steps and resources. -o json prints the SDK's OrderProgress. Needs READ.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("order id", args[0])
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			p, err := c.Orders().Get(cmd.Context(), id)
			if err != nil {
				return err
			}
			return a.render(progressView(p))
		},
	}
}

func (a *App) orderWaitCmd() *cobra.Command {
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "wait ID",
		Short: "Wait until an order completes or fails",
		Long: `Poll an order until it completes (exit 0), fails (3) or --timeout passes while
it runs (4), and print its last status read, as ` + "`emma order get`" + ` does. Use it to
follow an order an earlier --wait gave up on. It never places anything, so
it is safe to repeat. Needs READ.`,
		Example: `  emma order wait 0b7f… --timeout 1h -o json`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("order id", args[0])
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			p, err := a.WaitOrder(cmd.Context(), c, id, timeout)
			if p == nil {
				return err
			}
			if rerr := a.render(progressView(p)); rerr != nil {
				return errors.Join(err, rerr)
			}
			return err
		},
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "how long to wait (0: no limit)")
	return cmd
}

func progressView(p *emma.OrderProgress) output.View {
	var rows [][]string
	add := func(k, v string) { rows = append(rows, []string{k, v}) }
	add("Order:", p.OrderId.String())
	if p.Name != nil && *p.Name != "" {
		add("Name:", *p.Name)
	}
	add("Status:", p.Status)
	add("Stage:", string(p.Stage))
	add("Type:", p.OrderType)
	if p.Source != nil {
		add("Source:", string(*p.Source))
	}
	if p.StatusReason != nil {
		add("Reason:", *p.StatusReason)
	}
	if p.DeploymentPlanId != nil {
		add("Plan:", p.DeploymentPlanId.String())
	}
	add("Created:", timeText(p.CreatedAt))
	if p.FinishedAt != nil {
		add("Finished:", timeText(p.FinishedAt))
	}
	for _, s := range deref(p.Steps) {
		add("Step:", fmt.Sprintf("%d %s %s", s.Ordinal, s.OrderType, s.Status))
	}
	for _, r := range p.Resources {
		add("Resources:", fmt.Sprintf("%s ×%d", r.ProductKey, r.Count))
	}
	return output.View{Data: p, Rows: rows, Names: []string{p.OrderId.String()}}
}

func (a *App) orderChangesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "changes ID",
		Short: "Show what an order did to each product instance",
		Long: `Show what an order did to each product instance it touched, as product
inventory's journal records it: created or not, status before and after, the
changed fields; and the order's steps. -o json prints the SDK's OrderChanges;
-o name the instance ids. Needs READ.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("order id", args[0])
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			ch, err := c.Orders().Changes(cmd.Context(), id)
			if err != nil {
				return err
			}
			return a.render(changesView(ch))
		},
	}
}

func changesView(ch *emma.OrderChanges) output.View {
	title := []string{"Order:    " + ch.OrderId.String(), "Status:   " + ch.Status}
	for _, s := range ch.Steps {
		title = append(title, fmt.Sprintf("Step:     %d %s %s", s.Ordinal, s.OrderType, s.Status))
	}
	title = append(title, "")
	rows := make([][]string, 0, len(ch.ProductInstances))
	names := make([]string, 0, len(ch.ProductInstances))
	for _, pi := range ch.ProductInstances {
		before := "-"
		if pi.StatusBefore != nil {
			before = string(*pi.StatusBefore)
		}
		created := "no"
		if pi.Created {
			created = "yes"
		}
		rows = append(rows, []string{pi.ProductInstanceId.String(), pi.ProductKey, created, before, string(pi.StatusAfter), changedFields(pi.Changes)})
		names = append(names, pi.ProductInstanceId.String())
	}
	return output.View{
		Data: ch, Title: title,
		Headers: []string{"INSTANCE", "PRODUCT", "CREATED", "BEFORE", "AFTER", "CHANGED"}, Rows: rows, Names: names,
	}
}

// changedFields names the fields an order changed on an instance.
func changedFields(c broker.ProductInstanceChanges) string {
	var fields []string
	if c.Attributes != nil {
		for k := range *c.Attributes {
			fields = append(fields, k)
		}
		sort.Strings(fields)
	}
	if c.Links != nil {
		fields = append(fields, "links")
	}
	if c.Price != nil {
		fields = append(fields, "price")
	}
	if c.ProductName != nil {
		fields = append(fields, "productName")
	}
	if len(fields) == 0 {
		return "-"
	}
	return strings.Join(fields, ", ")
}

// uuidText is id as text, or "-" for none.
func uuidText(id *uuid.UUID) string {
	if id == nil {
		return "-"
	}
	return id.String()
}
