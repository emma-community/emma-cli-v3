package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
)

// maxReconfirms bounds how often one command re-asks for a plan that keeps
// changing under it.
const maxReconfirms = 3

// defaultAcceptGrace is how long a wait polls through accept_failed, which
// the broker retries, before it reports the order as stalled (D3).
const defaultAcceptGrace = 3 * time.Minute

// keyFlag is --idempotency-key of a command that places an order: the key a
// replay after an exit 5 must send again.
type keyFlag struct{ raw string }

const keyHelp = "send this UUID as the Idempotency-Key; to replay an order that exited 5, pass the key its error reported"

func (k *keyFlag) bindKey(cmd *cobra.Command) {
	cmd.Flags().StringVar(&k.raw, "idempotency-key", "", keyHelp)
}

// parse returns the key, or uuid.Nil when the flag is not set (a fresh key
// is minted for each order).
func (k *keyFlag) parse() (uuid.UUID, error) {
	if k.raw == "" {
		return uuid.Nil, nil
	}
	key, err := uuid.Parse(k.raw)
	if err != nil || key == uuid.Nil {
		return uuid.Nil, exitcode.Usagef("--idempotency-key %q is not a UUID", k.raw)
	}
	return key, nil
}

// waitFlags are --wait and --timeout of a command that places an order.
type waitFlags struct {
	wait    bool
	timeout time.Duration
}

const waitLong = `

--wait polls the order until it completes, fails or --timeout (default 30m;
0 waits as long as it takes) passes; it behaves the same with or without a
terminal. Exit codes: 0 completed, 3 failed or partial_failure, 4 still
running at the timeout, interrupted (Ctrl-C, SIGTERM) or stuck in accept_failed
for more than 3 minutes (it may still finish: do not order again; follow it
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
func (a *App) order(cmd *cobra.Command, c *emma.Client, id uuid.UUID, plan *emma.Plan, token string, key uuid.UUID, w waitFlags) error {
	plan, o, err := a.placeOrder(cmd.Context(), c, id, plan, token, key)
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
//
// With a key of the caller's (a replay after exit 5) it sends exactly one
// order under that key: a changed plan is a different request, so it is
// refused (exit 2) and never re-asked under a key that may name another
// request. An order whose outcome is unknown reports the plan id and the
// token with the key, which is what a replay needs.
func (a *App) placeOrder(ctx context.Context, c *emma.Client, id uuid.UUID, plan *emma.Plan, token string, key uuid.UUID) (*emma.Plan, *emma.Order, error) {
	for round := 1; ; round++ {
		orderKey := key
		if orderKey == uuid.Nil {
			// A fresh key per round: a changed plan is a new request body.
			orderKey = a.newID()
		}
		o, err := c.Orders().Create(ctx, id, token, emma.WithIdempotencyKey(orderKey))
		var changed *emma.PlanChangedError
		if !errors.As(err, &changed) {
			return plan, o, replayable(err, id, token)
		}
		if key != uuid.Nil {
			return plan, nil, fmt.Errorf("the plan changed; order again with a new key (see the plan: emma plan get %s): %w", id, err)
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

// waitOpts are the options an order is polled with: the test overrides of
// a.waitOptions, and the production default grace where none is set.
func (a *App) waitOpts() emma.WaitOptions {
	opts := a.waitOptions
	if opts.AcceptFailedGrace == 0 {
		opts.AcceptFailedGrace = defaultAcceptGrace
	}
	return opts
}

// deleteOutcome marks the failure of a delete (plan, preset) that may have
// been processed: a 5xx, a timeout, an unreadable answer. The delete is a
// write, so the report is OUTCOME_UNKNOWN with the id, not "nothing was
// written". Other errors, and 429 (refused before it ran), are returned as
// they are.
func deleteOutcome(err error, kind string, id uuid.UUID) error {
	var apiErr *emma.APIError
	if exitcode.Of(err) != exitcode.Unknown || (errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusTooManyRequests) {
		return err
	}
	return &exitcode.Annotated{Err: err, Placed: true, Code: exitcode.CodeOutcomeUnknown,
		Extra: map[string]any{kind + "Id": id},
		Note: fmt.Sprintf("the delete may have been processed: check with `emma %s get %s` (404 means it is gone); "+
			"running `emma %s delete %s` again is harmless (404 when it is done)", kind, id, kind, id)}
}

// WaitOrder waits until order id reaches a terminal status or timeout (0:
// none) passes, and returns its last status read. A failed order is an
// error matching emma.ErrOrderFailed (exit 3); a timeout one matching
// context.DeadlineExceeded (exit 4). It notes the wait on stderr under
// table and name output.
func (a *App) WaitOrder(ctx context.Context, c *emma.Client, id uuid.UUID, timeout time.Duration) (*emma.OrderProgress, error) {
	parent := ctx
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
	opts := a.waitOpts()
	st, err := c.Orders().Wait(ctx, id, opts)
	status := "running"
	if st != nil {
		status = st.Status
	}
	follow := fmt.Sprintf("follow it with `emma order wait %s` or `emma order get %s`", id, id)
	switch {
	case err == nil:
		return st, nil
	case errors.Is(err, emma.ErrOrderFailed):
		return st, partialFailureNote(err, id)
	case errors.Is(err, emma.ErrAcceptStalled):
		return st, &exitcode.PendingError{
			Code: exitcode.CodeAcceptStalled, Err: err,
			Msg: fmt.Sprintf("order %s is still %s after %s; it may still start, so do not order again: check it with `emma order get %s`: %v",
				id, status, opts.AcceptFailedGrace, id, err),
			Details: map[string]any{"orderId": id, "status": status},
		}
	case cancelled(parent, err):
		return st, &exitcode.InterruptedError{
			Signal: signalOf(parent), Phase: exitcode.Waiting, OrderID: id, Err: err,
			Msg: fmt.Sprintf("interrupted by %s while waiting for order %s: it was placed and may still finish, so do not order again: %s",
				signalOf(parent), id, follow),
		}
	case errors.Is(err, context.DeadlineExceeded):
		return st, fmt.Errorf("order %s is still %s after %s; it may still finish, so do not order again: %s: %w", id, status, timeout, follow, err)
	}
	// The wait gave up on the order's status (5xx, network, an unreadable
	// answer), not on the order: it was placed.
	return st, &exitcode.Annotated{Err: err, Placed: true, Extra: map[string]any{"orderId": id},
		Note: fmt.Sprintf("order %s was placed, so do not order again: %s", id, follow)}
}

// partialFailureNote says, on an order that ended partial_failure, that some
// of its products may be running and billed, so that nobody orders again. The
// exit code, the code ORDER_FAILED and the details stay those of any failed
// order; any other failure is returned as it is.
func partialFailureNote(err error, id uuid.UUID) error {
	var failed *emma.OrderFailedError
	if !errors.As(err, &failed) || failed.Order == nil || !strings.EqualFold(failed.Order.Status, "PARTIAL_FAILURE") {
		return err
	}
	return &exitcode.Annotated{Err: err, Note: fmt.Sprintf(
		"some products of the order may be running and billed: do not order again; check with `emma order get %s` and `emma instance list`", id)}
}

// replayable adds to a placement error the plan id and projection token,
// which, with the key it carries, replay the order. Other errors are
// returned as they are.
func replayable(err error, planID uuid.UUID, token string) error {
	var placement *emma.PlacementError
	if !errors.As(err, &placement) {
		return err
	}
	return &exitcode.Annotated{Err: err,
		Extra: map[string]any{"planId": planID, "projectionToken": token},
		Note: fmt.Sprintf("do not order again with a new key: check `emma order list`, or replay with: emma plan order %s "+
			"--idempotency-key %s --projection-token %s", planID, placement.IdempotencyKey, token)}
}
