package poller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWaitFor_Done(t *testing.T) {
	n := 0
	err := WaitFor(context.Background(), time.Millisecond, time.Second, func(context.Context) (bool, error) {
		n++
		return n == 3, nil
	})
	if err != nil || n != 3 {
		t.Fatalf("err %v after %d checks", err, n)
	}
}

func TestWaitFor_CheckError(t *testing.T) {
	boom := errors.New("boom")
	err := WaitFor(context.Background(), time.Millisecond, time.Second, func(context.Context) (bool, error) {
		return false, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

func TestWaitFor_Timeout(t *testing.T) {
	err := WaitFor(context.Background(), time.Millisecond, 20*time.Millisecond, func(ctx context.Context) (bool, error) {
		return false, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "still waiting after 20ms") {
		t.Fatalf("got %v", err)
	}
}

func TestWaitFor_TimeoutDuringCheck(t *testing.T) {
	// A check that fails because the deadline passed reports the timeout,
	// not its own error.
	err := WaitFor(context.Background(), time.Millisecond, 10*time.Millisecond, func(ctx context.Context) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "still waiting") {
		t.Fatalf("got %v", err)
	}
}

func TestWaitFor_Cancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	err := WaitFor(ctx, time.Millisecond, 0, func(context.Context) (bool, error) {
		cancel()
		return false, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}
