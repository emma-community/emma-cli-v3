package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/output"
)

func (a *App) instanceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "instance",
		Short: "List, read and operate product instances",
		Long: `A product instance is what an order made of a product: a network, a virtual
machine, a volume, … Every product is listed the same way; filter by product
key (` + "`--product virtual-machine`" + `).

  emma instance list [--product KEY]     the project's instances
  emma instance get ID                   one instance and its attributes
  emma instance operations ID            what can be done to it now, and why not
  emma instance pause|resume|reboot ID   place a day-2 order (--wait to block)
  emma instance delete ID                order its deletion (asks; --yes)

Day-2 operations place an inline order and return it at once; --wait polls it
like ` + "`emma order wait`" + `.`,
	}
	cmd.AddCommand(a.instanceListCmd(), a.instanceGetCmd(), a.instanceOperationsCmd(),
		a.actionCmd(emma.ActionPause), a.actionCmd(emma.ActionResume), a.actionCmd(emma.ActionReboot), a.actionCmd(emma.ActionDelete))
	return cmd
}

type instanceListFlags struct {
	pageFlags
	products, statuses, tags []string
}

func (a *App) instanceListCmd() *cobra.Command {
	var f instanceListFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the product instances of your project",
		Long: `List the product instances of your project, every product or the ones named
with --product, grouped by product. STATUS is the inventory record's status
(ACTIVE, BUSY, DEGRADED, DELETING, …); STATE a machine's operational state
(POWERED_ON, POWERED_OFF, …), "-" for products that have none; AGE how long
ago it was created. NAME is cut at 32 characters (-o json and instance get
show it whole). Terminated
instances are left out unless --status TERMINATED asks for them.

-o json prints {items, page, size, total} of the SDK's Instance; total counts
instances, not groups. -o name prints the instance ids. Needs READ.`,
		Example: `  emma instance list --product virtual-machine
  emma instance list --status ACTIVE --tag env:prod -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pr, err := f.request()
			if err != nil {
				return err
			}
			filter := emma.InstanceFilter{ProductKeys: f.products, Tags: f.tags}
			for _, s := range upper(f.statuses) {
				filter.Statuses = append(filter.Statuses, emma.InstanceStatus(s))
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			pg, err := c.Instances().List(cmd.Context(), filter, pr)
			if err != nil {
				return err
			}
			err = a.render(instanceListView(pg, a.clock()))
			a.listHint(len(pg.Content), pg.Number, pg.Size, int64(pg.TotalElements))
			return err
		},
	}
	f.bind(cmd)
	cmd.Flags().StringSliceVar(&f.products, "product", nil, "keep instances of these product keys, e.g. virtual-machine (repeatable)")
	cmd.Flags().StringSliceVar(&f.statuses, "status", nil, "keep instances in these statuses: PLANNED, ACTIVE, BUSY, DEGRADED, DELETING, TERMINATED (repeatable)")
	cmd.Flags().StringArrayVar(&f.tags, "tag", nil, "keep instances carrying this tag, KEY:VALUE or KEY (repeatable; keys AND, values of one key OR)")
	return cmd
}

func instanceListView(pg *emma.InstancePage, now time.Time) output.View {
	var items []emma.Instance
	for _, g := range pg.Content {
		items = append(items, g.Instances...)
	}
	rows := make([][]string, 0, len(items))
	names := make([]string, 0, len(items))
	for i := range items {
		in := &items[i]
		rows = append(rows, []string{in.ProductInstanceId.String(), in.ProductKey, clip(instanceName(in), maxNameWidth), string(in.Status),
			orDash(machineState(in)), orEmpty(in.ProviderCode), age(in.CreatedAt, now)})
		names = append(names, in.ProductInstanceId.String())
	}
	return output.View{
		Data:    output.NewList(items, pg.Number, pg.Size, int64(pg.TotalElements)),
		Headers: []string{"ID", "PRODUCT", "NAME", "STATUS", "STATE", "PROVIDER", "AGE"}, Rows: rows, Names: names,
	}
}

// maxNameWidth is the widest NAME a list table shows; -o json and
// `emma instance get` show the whole name.
const maxNameWidth = 32

// clip shortens s to at most n runes, ending in "…" when it cut.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// age is how long ago t was, in its largest unit: 45s, 12m, 5h, 3d; "-"
// when t is unknown.
func age(t *time.Time, now time.Time) string {
	if t == nil {
		return "-"
	}
	d := max(now.Sub(*t), 0)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// clock is the time now.
func (a *App) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// listHint tells, on stderr and in table mode, that a list shows only part of
// what exists, and how to get the rest (C15). JSON and YAML carry page, size
// and total in the list itself.
func (a *App) listHint(shown, page, size int, total int64) {
	if a.format != output.Table || int64(page)*int64(size)+int64(shown) >= total {
		return
	}
	_, _ = fmt.Fprintf(a.IO.Err, "Showing %d of %d (page %d): use --page and --size to see more.\n", shown, total, page)
}

func orDash(s string, ok bool) string {
	if !ok || s == "" {
		return "-"
	}
	return s
}

// attribute returns the value of the instance's attribute key.
func attribute(in *emma.Instance, key string) (any, bool) {
	for _, a := range deref(in.Attributes) {
		if a.AttributeKey == key {
			return a.Value, true
		}
	}
	return nil, false
}

func instanceName(in *emma.Instance) string {
	if v, ok := attribute(in, "name"); ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return "-"
}

// machineState is a machine's operational state: its "status" attribute
// (POWERED_ON, POWERED_OFF, …), which State Sync writes as the provider is
// observed. Products other than machines have none.
func machineState(in *emma.Instance) (string, bool) {
	v, ok := attribute(in, "status")
	s, isString := v.(string)
	return s, ok && isString && s != ""
}

// stateOf is the state a day-2 operation is judged by: the machine state
// when the instance has one, else its record status.
func stateOf(in *emma.Instance) string {
	if s, ok := machineState(in); ok {
		return s
	}
	return string(in.Status)
}

func (a *App) instanceGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get ID",
		Short: "Show a product instance",
		Long: `Show a product instance: product, name, record status, a machine's state,
provider, the order that created it, price and every attribute. -o json
prints the SDK's Instance. A missing instance exits 2. Needs READ.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("instance id", args[0])
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			in, err := c.Instances().Get(cmd.Context(), id)
			if err != nil {
				return err
			}
			return a.render(instanceView(in))
		},
	}
}

func instanceView(in *emma.Instance) output.View {
	var rows [][]string
	add := func(k, v string) { rows = append(rows, []string{k, v}) }
	add("Instance:", in.ProductInstanceId.String())
	product := in.ProductKey
	if in.ProductName != nil && *in.ProductName != "" {
		product += " (" + *in.ProductName + ")"
	}
	add("Product:", product)
	add("Name:", instanceName(in))
	add("Status:", string(in.Status))
	if s, ok := machineState(in); ok {
		add("State:", s)
	}
	add("Provider:", orEmpty(in.ProviderCode))
	add("Order:", uuidText(in.OrderId))
	add("Created:", timeText(in.CreatedAt))
	if p := in.CurrentPrice; p != nil && p.CurrentMonthlyAmount != nil {
		add("Price:", fmt.Sprintf("%s %.2f/month", p.Currency, *p.CurrentMonthlyAmount))
	}
	for _, l := range in.ParentLinks {
		add("Parent:", l.ParentProductInstanceId.String())
	}
	for _, at := range deref(in.Attributes) {
		add("Attribute:", at.AttributeKey+" = "+valueText(at.Value))
	}
	return output.View{Data: in, Rows: rows, Names: []string{in.ProductInstanceId.String()}}
}

// valueText is an attribute value as compact JSON, strings bare.
func valueText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func (a *App) instanceOperationsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "operations ID",
		Short: "Show what can be done to a product instance now",
		Long: `List the operations a product instance offers (PAUSE, RESUME, REBOOT, DELETE,
RESIZE, …), each with whether it is eligible now and, if not, why:
UNSETTLED_STATUS (an order holds it: wait), WRONG_PRODUCT_STATE (it needs
another state, named), STATE_UNKNOWN, AVAILABILITY_CONDITION_UNMET. Check it
before pause, resume, reboot or delete. -o json prints the SDK's
InstanceOperations; -o name the eligible operations. Needs READ.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseID("instance id", args[0])
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			ops, err := c.Instances().Operations(cmd.Context(), id)
			if err != nil {
				return err
			}
			return a.render(operationsView(ops))
		},
	}
}

func operationsView(ops *emma.InstanceOperations) output.View {
	rows := make([][]string, 0, len(ops.Operations))
	var names []string
	for _, o := range ops.Operations {
		eligible, reason := "no", "-"
		if o.IsEligible {
			eligible = "yes"
			names = append(names, string(o.OperationType))
		}
		if o.IneligibilityReason != nil {
			reason = string(*o.IneligibilityReason)
			if o.RequiredProductState != nil {
				reason += " (needs " + *o.RequiredProductState + ")"
			}
		}
		immediate := "no"
		if o.IsImmediate {
			immediate = "yes"
		}
		rows = append(rows, []string{string(o.OperationType), eligible, immediate, string(o.ReversibilityClass), reason})
	}
	return output.View{
		Data:    ops,
		Headers: []string{"OPERATION", "ELIGIBLE", "IMMEDIATE", "REVERSIBILITY", "REASON"}, Rows: rows, Names: names,
	}
}

// targetStates are the states a day-2 operation aims at: a machine's
// operational state, or, for an instance without one, its record status.
var targetStates = map[emma.Action][]string{
	emma.ActionPause:  {"POWERED_OFF", "SUSPENDED", "PAUSED"},
	emma.ActionResume: {"POWERED_ON", "ACTIVE"},
	emma.ActionReboot: {"POWERED_ON", "ACTIVE"},
}

// defaultSettle is how long a day-2 operation under --wait gives the
// instance to reach its target state after the order ended: State Sync
// writes a machine's state some seconds after the provider changed it.
const defaultSettle = time.Minute

// ActionResult is what instance pause, resume, reboot and delete print: the
// order placed and, with --wait, its last status read; for pause, resume and
// reboot also the instance as read after the order ended, its state against
// the target, and a warning when the two disagree but the operation took
// effect.
type ActionResult struct {
	Action   emma.Action         `json:"action"`
	Order    *emma.Order         `json:"order"`
	Progress *emma.OrderProgress `json:"progress,omitempty"`
	Instance *emma.Instance      `json:"instance,omitempty"`
	State    *InstanceState      `json:"instanceState,omitempty"`
	Warning  string              `json:"warning,omitempty"`
}

// InstanceState is an instance's state after a day-2 order, against the
// states the operation aims at.
type InstanceState struct {
	State   string   `json:"state"`
	Target  []string `json:"target"`
	Reached bool     `json:"reached"`
}

func (r ActionResult) view() output.View {
	var rows [][]string
	add := func(k, v string) { rows = append(rows, []string{k, v}) }
	for _, pi := range deref(r.Order.ProductInstances) {
		add("Instance:", pi.ProductInstanceId.String()+" "+string(pi.Action))
	}
	add("Order:", r.Order.OrderId.String()+" ("+strings.ToLower(string(r.Action))+")")
	if r.Progress != nil {
		add("Status:", r.Progress.Status)
		add("Stage:", string(r.Progress.Stage))
		if r.Progress.StatusReason != nil {
			add("Reason:", *r.Progress.StatusReason)
		}
	} else {
		add("Status:", string(r.Order.Status))
	}
	if r.State != nil {
		add("State:", fmt.Sprintf("%s (target %s)", r.State.State, strings.Join(r.State.Target, " or ")))
	}
	return output.View{Data: r, Rows: rows, Names: []string{r.Order.OrderId.String()}}
}

var actionHelp = map[emma.Action][2]string{
	emma.ActionPause: {"Pause (stop) a product instance", `Pause a product instance: a machine is stopped (POWERED_OFF). Places an
inline order and returns it at once. Needs OPERATE.`},
	emma.ActionResume: {"Resume (start) a paused product instance", `Resume a paused product instance: a machine is started (POWERED_ON). Places
an inline order and returns it at once. Needs OPERATE.`},
	emma.ActionReboot: {"Reboot a product instance", `Reboot a product instance; a machine is POWERED_ON afterwards. Places an
inline order and returns it at once. Needs OPERATE.`},
	emma.ActionDelete: {"Delete a product instance", `Order the deletion of a product instance. Asks first; without a terminal pass
--yes. The order is returned at once. If the instance does not exist (it was
deleted already), nothing is ordered and it exits 2. Needs MANAGE.`},
}

const settleLong = `

With --wait, pause, resume and reboot also read the instance after the order
ended, and give it up to a minute to reach the state the operation aims at
(pause: POWERED_OFF, SUSPENDED or PAUSED; resume and reboot: POWERED_ON, or
ACTIVE for an instance without a machine state), because order fulfilment
can report an operation that worked as failed. -o json prints {action,
order, progress, instance, instanceState, warning}:

  order failed,    instance in target state  exit 0, a warning on stderr
  order failed,    instance not in it        exit 3 (ORDER_FAILED)
  order completed, instance in target state  exit 0
  order completed, instance not in it        exit 3 (INSTANCE_NOT_IN_TARGET_STATE)

If the instance cannot be read after the order ended, the order's outcome
stands and a warning says so.`

func (a *App) actionCmd(action emma.Action) *cobra.Command {
	var w waitFlags
	var k keyFlag
	verb := strings.ToLower(string(action))
	long := actionHelp[action][1] + "\n\nCheck `emma instance operations ID` first: an ineligible operation is refused\n(exit 2)." + waitLong
	if action != emma.ActionDelete {
		long += settleLong
	}
	cmd := &cobra.Command{
		Use:     verb + " ID",
		Short:   actionHelp[action][0],
		Long:    long,
		Example: fmt.Sprintf("  emma instance %s 0b7f… --wait -o json", verb),
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, err := k.parse()
			if err != nil {
				return err
			}
			return a.act(cmd.Context(), args[0], action, key, w)
		},
	}
	w.bindWait(cmd)
	k.bindKey(cmd)
	return cmd
}

// act places a day-2 order on an instance and, with --wait, waits for it
// and checks the instance's state. A key of the caller's (uuid.Nil: none) is
// the Idempotency-Key, to replay the order after an exit 5.
func (a *App) act(ctx context.Context, arg string, action emma.Action, key uuid.UUID, w waitFlags) error {
	id, err := parseID("instance id", arg)
	if err != nil {
		return err
	}
	if action == emma.ActionDelete {
		if err := a.IO.Confirm(a.yes, fmt.Sprintf("Delete product instance %s?", id)); err != nil {
			return err
		}
	}
	c, _, err := a.client(ctx)
	if err != nil {
		return err
	}
	orderKey := key
	if orderKey == uuid.Nil {
		orderKey = a.newID()
	}
	o, err := c.Instances().Do(ctx, id, action, emma.WithIdempotencyKey(orderKey))
	if errors.Is(err, emma.ErrInstanceGone) && key != uuid.Nil {
		// The earlier order under this key may be what deleted it; the
		// pre-read cannot say.
		return &exitcode.Annotated{Err: fmt.Errorf("product instance %s does not exist (possibly deleted by the earlier order under key %s): "+
			"nothing new was ordered; confirm it with `emma order list` or `emma order get`: %w", id, key, err),
			Extra: map[string]any{"idempotencyKey": key.String()}}
	}
	if errors.Is(err, emma.ErrInstanceGone) {
		return fmt.Errorf("product instance %s does not exist in this project (deleted already?): nothing was ordered: %w", id, err)
	}
	if err != nil {
		return err
	}
	res := ActionResult{Action: action, Order: o}
	if !w.wait {
		return a.render(res.view())
	}
	res.Progress, err = a.WaitOrder(ctx, c, o.OrderId, w.timeout)
	var stalled *exitcode.PendingError
	if errors.As(err, &stalled) {
		// accept_failed past the grace is no verdict on the instance: read
		// its state once for the report and settle nothing (D3).
		a.noteInstance(ctx, c, id, stalled, &res)
	} else if _, ok := targetStates[action]; ok && res.Progress != nil && emma.IsTerminal(res.Progress.Status) {
		err = a.checkState(ctx, c, id, action, &res, err)
	}
	if rerr := a.render(res.view()); rerr != nil {
		return errors.Join(err, rerr)
	}
	return err
}

// noteInstance reads the instance once after an order stalled in
// accept_failed and puts its state in the error's details and in res. A
// failed read is only noted: the order's outcome stands.
func (a *App) noteInstance(ctx context.Context, c *emma.Client, id uuid.UUID, stalled *exitcode.PendingError, res *ActionResult) {
	in, err := c.Instances().Get(ctx, id)
	if err != nil {
		return
	}
	res.Instance = in
	if d, ok := stalled.Details.(map[string]any); ok {
		d["productInstanceId"], d["state"] = id, stateOf(in)
	}
}

// checkState reads the instance after its day-2 order ended and settles the
// command's outcome from the order's (orderErr) and the instance's state.
func (a *App) checkState(ctx context.Context, c *emma.Client, id uuid.UUID, action emma.Action, res *ActionResult, orderErr error) error {
	target := targetStates[action]
	if !a.format.Structured() {
		_, _ = fmt.Fprintf(a.IO.Err, "Checking that instance %s is %s…\n", id, strings.Join(target, " or "))
	}
	in, reached, err := a.settle(ctx, c, id, target)
	if ctx.Err() != nil {
		return &exitcode.InterruptedError{Signal: signalOf(ctx), Phase: exitcode.Waiting, OrderID: res.Order.OrderId, Err: ctx.Err(),
			Msg: fmt.Sprintf("interrupted by %s while checking that instance %s is %s: order %s was placed "+
				"(status %s), so do not order again: check it with `emma instance get %s` and `emma order get %s`",
				signalOf(ctx), id, strings.Join(target, " or "), res.Order.OrderId, res.Progress.Status, id, res.Order.OrderId)}
	}
	if err != nil {
		a.warn(res, fmt.Sprintf("order %s ended with status %s, but the state of instance %s could not be read: %v", res.Order.OrderId, res.Progress.Status, id, err))
		return orderErr
	}
	state := stateOf(in)
	res.Instance, res.State = in, &InstanceState{State: state, Target: target, Reached: reached}
	switch {
	case reached && orderErr != nil && action == emma.ActionReboot:
		// A reboot's target is the state the machine was already in, so
		// reaching it proves nothing: the failed order stands (C8).
		return failedWithState(orderErr, res, id, state, target)
	case reached && orderErr != nil:
		a.warn(res, fmt.Sprintf("order %s ended with status %s, but instance %s is %s, the state %s aims at: the %s took effect "+
			"(order fulfilment can report an operation that worked as failed)", res.Order.OrderId, res.Progress.Status, id, state,
			strings.ToLower(string(action)), strings.ToLower(string(action))))
		return nil //nolint:nilerr // the instance settles the outcome: the operation took effect (OFS #349)
	case reached, orderErr != nil:
		return orderErr
	}
	return &exitcode.StateError{
		Code: "INSTANCE_NOT_IN_TARGET_STATE",
		Msg: fmt.Sprintf("order %s completed, but instance %s is %s, not %s: check it with `emma instance get %s`",
			res.Order.OrderId, id, state, strings.Join(target, " or "), id),
		Details: map[string]any{
			"orderId": res.Order.OrderId, "orderStatus": res.Progress.Status,
			"productInstanceId": id, "state": state, "target": target,
		},
	}
}

// failedWithState is a failed day-2 order that the instance's state does not
// excuse: exit 3, ORDER_FAILED, with the state read in the details.
func failedWithState(orderErr error, res *ActionResult, id uuid.UUID, state string, target []string) error {
	details := map[string]any{
		"orderId": res.Order.OrderId, "status": res.Progress.Status,
		"productInstanceId": id, "state": state, "target": target,
	}
	var failed *emma.OrderFailedError
	if errors.As(orderErr, &failed) && failed.Order != nil && failed.Order.StatusReason != nil {
		details["statusReason"] = *failed.Order.StatusReason
	}
	return &exitcode.StateError{
		Code: "ORDER_FAILED",
		Msg: fmt.Sprintf("%v; instance %s reads %s, which the failed order does not prove it changed: check it with `emma instance get %s` before acting",
			orderErr, id, state, id),
		Details: details,
	}
}

func (a *App) warn(res *ActionResult, msg string) {
	res.Warning = msg
	_, _ = fmt.Fprintln(a.IO.Err, "Warning: "+msg)
}

// settle reads the instance until its state is one of target or the settle
// window passes, and returns the last read and whether it reached target. A
// read that fails is retried within the window: only a window of failed
// reads is an error. An interrupt of ctx returns its error.
func (a *App) settle(ctx context.Context, c *emma.Client, id uuid.UUID, target []string) (*emma.Instance, bool, error) {
	parent := ctx
	window := a.settleWindow
	if window <= 0 {
		window = defaultSettle
	}
	interval := a.waitOptions.Interval
	if interval <= 0 {
		interval = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	var last *emma.Instance
	var readErr error
	for {
		in, err := c.Instances().Get(ctx, id)
		switch {
		case parent.Err() != nil:
			return nil, false, parent.Err()
		case err == nil:
			last, readErr = in, nil
			if inStates(stateOf(in), target) {
				return in, true, nil
			}
		case ctx.Err() == nil:
			readErr = err // a transient failure: read again within the window
		}
		t := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			t.Stop()
			switch {
			case parent.Err() != nil:
				return nil, false, parent.Err()
			case last == nil:
				return nil, false, readErr
			}
			return last, false, nil
		case <-t.C:
		}
	}
}

func inStates(s string, states []string) bool {
	for _, t := range states {
		if strings.EqualFold(s, t) {
			return true
		}
	}
	return false
}
