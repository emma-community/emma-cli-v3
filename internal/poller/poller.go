// Package poller waits for a condition by polling it. Orders have their own
// wait in the SDK (OrdersService.Wait); this is for everything else a
// command waits on, such as a product instance reaching a state.
package poller

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// WaitFor calls check every interval until it reports done, fails, the
// timeout elapses or ctx ends. A timeout (zero means none) is an error that
// matches context.DeadlineExceeded, so the CLI exits 4: the thing waited on
// may still get there.
func WaitFor(ctx context.Context, interval, timeout time.Duration, check func(context.Context) (done bool, err error)) error {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	<-timer.C
	for {
		done, err := check(ctx)
		if err != nil && ctx.Err() == nil {
			return err
		}
		if done && err == nil {
			return nil
		}
		timer.Reset(interval)
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && timeout > 0 {
				return fmt.Errorf("still waiting after %s: %w", timeout, context.DeadlineExceeded)
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}
