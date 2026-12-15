package microvm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// The bounds of a lease the CLI asks for: the runtime's default when the
// instance has none, and the range the runtime accepts.
const (
	defaultLease = 300 * time.Second
	minLease     = 15 * time.Second
	maxLease     = time.Hour
)

// leaseDuration is the lifetime a connect and a refresh ask for.
func leaseDuration(l time.Duration) time.Duration {
	switch {
	case l <= 0:
		return defaultLease
	case l < minLease:
		return minLease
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

// notRunningLimit is how many refreshes in a row that say the microVM is not
// running (404, 409) end the wait for the command.
const notRunningLimit = 2

// refreshRetry is how soon a failed refresh is tried again, and how long one
// may go unanswered: an eighth of the lease, at most 15 s. A lease is at
// least 15 s, so this is at least 1.875 s.
func refreshRetry(lease time.Duration) time.Duration {
	return min(lease/8, 15*time.Second)
}

// leaseKeeper extends the microVM's lifetime every half lease while a
// command runs. A refused extension is a warning, never a kill: the command
// keeps running until the runtime pauses the microVM. One refresh is in
// flight at a time: the next is due a half lease after it was sent. One that
// failed, or did not answer within the retry interval, is tried again a retry
// interval after it was sent while the lifetime the last granted extension
// gave lasts, so that one failure does not let it run out.
type leaseKeeper struct {
	c       *Client
	id      string
	lease   time.Duration
	cadence time.Duration
	retry   time.Duration

	// sent is when the refresh in flight, or the last one, was sent; before
	// the first, when the connect was.
	sent time.Time
	// expires is when the lifetime the last granted extension (the connect,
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
	failure    error
	notRunning int
	warned     map[string]bool
	warn       func(msg string)
}

// newLeaseKeeper keeps the lease of microVM id, which the connect sent at
// connected extended to lease. A refused extension goes to warn.
func newLeaseKeeper(c *Client, warn func(msg string), id string, lease time.Duration, connected time.Time) *leaseKeeper {
	d := leaseDuration(lease)
	return &leaseKeeper{c: c, id: id, lease: d, cadence: d / 2, retry: refreshRetry(d), sent: connected, expires: connected.Add(d),
		results: make(chan error, 1), warned: map[string]bool{}, warn: warn}
}

// arm schedules the first refresh: a half lease after the connect, at once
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
		k.results <- k.c.refresh(ctx, k.id, k.lease)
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
	k.schedule(interval)
	if err == nil {
		k.failure, k.notRunning = nil, 0
		return nil
	}
	k.failure = fmt.Errorf("the runtime refused to extend the microVM lifetime: %w", err)
	var apiErr *APIError
	cause := "network"
	if errors.As(err, &apiErr) {
		cause = strconv.Itoa(apiErr.StatusCode)
	} else if errors.As(err, new(*noAnswerError)) {
		cause = "no answer"
	}
	if k.notRunningVM() {
		k.notRunning++
	} else {
		k.notRunning = 0
	}
	if !k.warned[cause] {
		k.warned[cause] = true
		k.warn(k.failure.Error() + "; the command keeps running until the runtime pauses the VM")
	}
	if k.notRunning >= notRunningLimit {
		return &StreamError{Err: fmt.Errorf("the runtime answered %d refreshes in a row that the microVM is not running", k.notRunning), Lease: k.failure}
	}
	return nil
}

// notRunningVM reports whether the last refresh said the microVM is not
// running: paused (409) or gone (404).
func (k *leaseKeeper) notRunningVM() bool {
	var apiErr *APIError
	return errors.As(k.failure, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusConflict)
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

// refresh asks the runtime to keep the microVM running for d from now.
func (c *Client) refresh(ctx context.Context, id string, d time.Duration) error {
	body, err := json.Marshal(map[string]int{"duration": int(d / time.Second)})
	if err != nil {
		return err
	}
	u := "https://api." + c.Domain + "/sandboxes/" + url.PathEscape(id) + "/refreshes"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", c.APIKey)
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return apiAnswer(resp)
}

// apiAnswer is nil for a success, an [APIError] with the runtime's message
// otherwise.
func apiAnswer(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var e struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(b, &e)
	return &APIError{StatusCode: resp.StatusCode, Message: e.Message}
}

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
