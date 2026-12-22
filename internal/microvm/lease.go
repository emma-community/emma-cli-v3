package microvm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// The lease a refresh grants: the runtime's default when the instance has
// none, and at most what the runtime accepts.
const (
	defaultLease = 300 * time.Second
	maxLease     = time.Hour
)

// minRetry keeps a short lease from giving a refresh up before it can be
// answered.
const minRetry = 1875 * time.Millisecond

// leaseDuration is the lifetime a refresh grants for an instance's lease.
func leaseDuration(l time.Duration) time.Duration {
	switch {
	case l <= 0:
		return defaultLease
	case l > maxLease:
		return maxLease
	}
	return l
}

// silenceAfter is how long an agent may send nothing, not even a keepalive,
// before the CLI gives up on it: three cadences, at least 90 s each.
func silenceAfter(cadence time.Duration) time.Duration {
	return 3 * max(cadence, 90*time.Second)
}

// refusalLimit is how many refreshes in a row that say the microVM is gone or
// not running can end the wait for the command.
const refusalLimit = 2

// reasonNotRunnable is the reason of a refusal because the microVM is not
// powered on, paused, at its maximum run time or being changed.
const reasonNotRunnable = "ERR_TARGET_NOT_RUNNABLE"

// refreshRetry is how soon a failed refresh is tried again, and how long one
// may go unanswered: an eighth of the lease, at least minRetry and at most
// 15 s.
func refreshRetry(lease time.Duration) time.Duration {
	return max(min(lease/8, 15*time.Second), minRetry)
}

// leaseKeeper extends the microVM's lifetime every half lease while a
// command runs. A refused extension is a warning, never a kill: the command
// keeps running until the runtime pauses the microVM. One refresh is in
// flight at a time: the next is due a half lease after it was sent. One that
// failed, or did not answer within the retry interval, is tried again a retry
// interval after it was sent while the lifetime the last granted extension
// gave lasts, so that one failure does not let it run out, unless the
// lifetime is only a few seconds.
type leaseKeeper struct {
	c       *Client
	lease   time.Duration
	cadence time.Duration
	retry   time.Duration

	// sent is when the refresh in flight, or the last one, was sent; before
	// the first, when the admission was.
	sent time.Time
	// expires is when the lifetime the last granted extension (the admission,
	// then a refresh) gave runs out.
	expires time.Time
	// tick fires when the next refresh is due or, while one is in flight,
	// when it is given up.
	tick      Timer
	inflight  context.CancelFunc
	abandoned bool
	results   chan error
	wg        sync.WaitGroup
	paused    bool

	// failure is the last refused extension; nil after one is granted.
	failure error
	// gone counts the refreshes in a row that said the microVM is gone (404);
	// refusals those that said it is gone or not running.
	gone, refusals int
	warned         map[string]bool
	warn           func(msg string)
}

// newLeaseKeeper keeps the lease of the microVM, which the admission sent at
// admitted extended by lease. A refused extension goes to warn.
func newLeaseKeeper(c *Client, warn func(msg string), lease time.Duration, admitted time.Time) *leaseKeeper {
	d := leaseDuration(lease)
	return &leaseKeeper{c: c, lease: d, cadence: d / 2, retry: refreshRetry(d), sent: admitted, expires: admitted.Add(d),
		results: make(chan error, 1), warned: map[string]bool{}, warn: warn}
}

// arm schedules the first refresh: a half lease after the admission, at once
// when that has passed.
func (k *leaseKeeper) arm() { k.schedule(k.cadence) }

// schedule sends the next refresh interval after the last one was sent, at
// once when that has passed; nothing while the refreshes are paused.
func (k *leaseKeeper) schedule(interval time.Duration) {
	if k.paused {
		return
	}
	next := interval - k.c.clock().Now().Sub(k.sent)
	if next <= 0 {
		k.refresh()
		return
	}
	k.tick = k.c.clock().NewTimer(next)
}

// due fires when the next refresh is due, or the one in flight is given up;
// nil when neither is scheduled.
func (k *leaseKeeper) due() <-chan time.Time { return timerC(k.tick) }

// fire sends the refresh that is due, or gives up the one in flight: its
// answer is then a [noAnswerError].
func (k *leaseKeeper) fire() {
	k.tick = nil
	if k.inflight == nil {
		k.refresh()
		return
	}
	k.abandoned = true
	k.inflight()
}

// refresh sends a refresh; its answer comes on results.
func (k *leaseKeeper) refresh() {
	k.sent = k.c.clock().Now()
	k.tick = k.c.clock().NewTimer(k.retry)
	ctx, cancel := context.WithCancel(context.Background())
	k.inflight = cancel
	k.wg.Add(1)
	go func() {
		defer k.wg.Done()
		k.results <- k.c.refresh(ctx)
	}()
}

// answered takes the answer of the refresh in flight and schedules the next
// one. It returns an error when the microVM is no longer running, which ends
// the wait for the command.
func (k *leaseKeeper) answered(err error) error {
	k.inflight()
	k.inflight = nil
	k.wg.Wait()
	stop(k.tick)
	k.tick = nil
	// Only the cancel of a given-up refresh is no answer: an answer that came
	// before the give-up, or raced it, is the runtime's.
	if k.abandoned && errors.Is(err, context.Canceled) {
		err = &noAnswerError{k.retry}
	}
	k.abandoned = false
	// The lifetime a refresh grants runs from when it was sent. A failed one
	// is tried again soon while the last granted lifetime lasts.
	interval := k.cadence
	if err == nil {
		k.expires = k.sent.Add(k.lease)
	} else if k.c.clock().Now().Before(k.expires) {
		interval = k.retry
	}
	if err == nil {
		k.failure, k.gone, k.refusals = nil, 0, 0
		k.schedule(interval)
		return nil
	}
	k.failure = fmt.Errorf("the runtime refused to extend the microVM lifetime: %w", err)
	var apiErr *emma.APIError
	cause, gone, notRunnable := "network", false, false
	if errors.As(err, &apiErr) {
		cause = strconv.Itoa(apiErr.StatusCode)
		gone = apiErr.StatusCode == http.StatusNotFound
		notRunnable = apiErr.Reason() == reasonNotRunnable
	} else if errors.As(err, new(*noAnswerError)) {
		cause = "no answer"
	}
	k.gone = inARow(k.gone, gone)
	k.refusals = inARow(k.refusals, gone || notRunnable)
	if !k.warned[cause] {
		k.warned[cause] = true
		k.warn(k.failure.Error() + "; the command keeps running until the runtime pauses the VM")
	}
	if k.notRunning() {
		return &StreamError{Err: fmt.Errorf("the runtime answered %d refreshes in a row that the microVM is not running", k.refusals), Lease: k.failure}
	}
	// Armed last: the end above is decided at the time of this answer.
	k.schedule(interval)
	return nil
}

// inARow is the count of refusals in a row after one more answer.
func inARow(n int, refused bool) int {
	if refused {
		return n + 1
	}
	return 0
}

// notRunning reports whether the last refreshes show that the microVM does not
// run the command: it is gone, or it was refused as not running and the
// lifetime it was last granted is over. Until then such a refusal can also
// mean that it is at its maximum run time or being changed, and that the
// command runs on.
func (k *leaseKeeper) notRunning() bool {
	return k.gone >= refusalLimit || k.refusals >= refusalLimit && !k.c.clock().Now().Before(k.expires)
}

// pause schedules no more refreshes; one in flight still answers, and is
// no longer given up.
func (k *leaseKeeper) pause() {
	k.paused = true
	stop(k.tick)
	k.tick = nil
}

// stop ends the refreshes: none is scheduled or in flight once it returns.
func (k *leaseKeeper) stop() {
	k.pause()
	if k.inflight != nil {
		k.inflight()
		k.inflight = nil
	}
	k.wg.Wait()
}

// noAnswerError is a refresh that did not answer within the retry interval.
type noAnswerError struct{ after time.Duration }

func (e *noAnswerError) Error() string { return "no answer within " + e.after.String() }

func (c *Client) clock() Clock {
	if c.Clock == nil {
		return realClock{}
	}
	return c.Clock
}

func (c *Client) warn(msg string) {
	if c.Warn != nil {
		c.Warn(msg)
	}
}

// timerC is t's channel; nil, which never fires, when there is no timer.
func timerC(t Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C()
}
