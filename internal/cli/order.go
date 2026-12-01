package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// maxReconfirms bounds how often one command re-asks for a plan that keeps
// changing under it.
const maxReconfirms = 3

// waitFlags are --wait and --timeout of a command that places an order.
type waitFlags struct {
	wait    bool
	timeout time.Duration
}

const waitLong = `

--wait polls the order until it completes, fails or --timeout (default 30m;
0 waits as long as it takes) passes; it behaves the same with or without a
terminal. Exit codes: 0 completed, 3 failed or partial_failure, 4 still
running at the timeout (it may still finish: do not order again; follow it
with ` + "`emma order wait ID`" + ` or ` + "`emma order get ID`" + `), 5 outcome unknown.`

func (w *waitFlags) bindWait(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&w.wait, "wait", false, "wait until the order completes or fails")
	cmd.Flags().DurationVar(&w.timeout, "timeout", 30*time.Minute, "with --wait, how long to wait (0: no limit)")
}

// prompts reports whether a confirmation will be asked on the terminal.
func (a *App) prompts() bool { return !a.yes && a.IO.InTTY() }

// order places the order of a plan, asking again when the plan changed,
// optionally waits, and prints the result. A failed or timed-out wait still
// prints the order before the error.
func (a *App) order(cmd *cobra.Command, c *emma.Client, id uuid.UUID, plan *emma.Plan, token string, w waitFlags) error {
	plan, o, err := a.placeOrder(cmd.Context(), c, id, plan, token)
	if err != nil {
		return err
	}
	res := OrderResult{Plan: plan, Order: o}
	if !w.wait {
		return a.render(res.view())
	}
	res.Progress, err = a.WaitOrder(cmd.Context(), c, o.OrderId, w.timeout)
	if rerr := a.render(res.view()); rerr != nil {
		return errors.Join(err, rerr)
	}
	return err
}

// placeOrder orders plan id with token. When the broker answers that the
// plan changed since the token was read, it shows the plan as it is now and
// asks again, then orders with the new token; with --yes or without a
// terminal it returns the refusal (exit 2), whose details carry the new
// plan. It returns the plan as it was ordered (nil when it was never read).
func (a *App) placeOrder(ctx context.Context, c *emma.Client, id uuid.UUID, plan *emma.Plan, token string) (*emma.Plan, *emma.Order, error) {
	for round := 1; ; round++ {
		// A fresh key per round: a changed plan is a new request body.
		o, err := c.Orders().Create(ctx, id, token, emma.WithIdempotencyKey(a.newID()))
		var changed *emma.PlanChangedError
		if !errors.As(err, &changed) {
			return plan, o, err
		}
		fresh := changed.Plan
		if fresh == nil {
			var gerr error
			if fresh, gerr = c.Plans().Get(ctx, id); gerr != nil {
				return plan, nil, errors.Join(err, gerr)
			}
		}
		a.showPlan("The plan changed since it was confirmed. It is now:", fresh, a.prompts())
		switch {
		case a.yes:
			return fresh, nil, fmt.Errorf("plan %s changed since it was confirmed, and --yes never orders a changed plan: "+
				"review it (emma plan get %s) and order it again: %w", id, id, err)
		case !a.IO.InTTY():
			return fresh, nil, fmt.Errorf("plan %s changed since it was confirmed, and without a terminal the CLI cannot ask again: "+
				"review it (emma plan get %s) and order it again: %w", id, id, err)
		case round > maxReconfirms:
			return fresh, nil, fmt.Errorf("plan %s changed %d times while ordering; giving up: %w", id, round, err)
		}
		if token, err = orderable(fresh); err != nil {
			return fresh, nil, err
		}
		if err := a.IO.Confirm(false, "Order the changed plan for "+planInfoOf(fresh).price()+"?"); err != nil {
			return fresh, nil, err
		}
		plan = fresh
	}
}

// WaitOrder waits until order id reaches a terminal status or timeout (0:
// none) passes, and returns its last status read. A failed order is an
// error matching emma.ErrOrderFailed (exit 3); a timeout one matching
// context.DeadlineExceeded (exit 4). It notes the wait on stderr under
// table and name output.
func (a *App) WaitOrder(ctx context.Context, c *emma.Client, id uuid.UUID, timeout time.Duration) (*emma.OrderProgress, error) {
	limit := "no time limit"
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		limit = "at most " + timeout.String()
	}
	if !a.format.Structured() {
		_, _ = fmt.Fprintf(a.IO.Err, "Waiting for order %s (%s)…\n", id, limit)
	}
	st, err := c.Orders().Wait(ctx, id, a.waitOptions)
	if errors.Is(err, context.DeadlineExceeded) {
		status := "running"
		if st != nil {
			status = st.Status
		}
		return st, fmt.Errorf("order %s is still %s after %s; it may still finish, so do not order again: "+
			"follow it with `emma order wait %s` or `emma order get %s`: %w", id, status, timeout, id, id, err)
	}
	return st, err
}
