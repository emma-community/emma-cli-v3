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

// leaseKeeper extends the microVM's lifetime every half lease while a
// command runs. A refused extension is a warning, never a kill: the command
// keeps running until the runtime pauses the microVM. One refresh is in
// flight at a time: the next is due a half lease after it was sent, and one
// that has not answered within a half lease is given up.
type leaseKeeper struct {
	c       *Client
	id      string
	lease   time.Duration
	cadence time.Duration

	// sent is when the refresh in flight, or the last one, was sent.
	sent     time.Time
	tick     Timer
	inflight context.CancelFunc
	results  chan error
	wg       sync.WaitGroup
	paused   bool

	// failure is the last refused extension; nil after one is granted.
	failure    error
	notRunning int
	warned     map[string]bool
}

func newLeaseKeeper(c *Client, id string, lease time.Duration) *leaseKeeper {
	d := leaseDuration(lease)
	return &leaseKeeper{c: c, id: id, lease: d, cadence: d / 2, results: make(chan error, 1), warned: map[string]bool{}}
}

// arm schedules the next refresh, unless the refreshes are paused.
func (k *leaseKeeper) arm() {
	if !k.paused {
		k.tick = k.c.clock().NewTimer(k.cadence)
	}
}

// due fires when the next refresh is due; nil when none is scheduled.
func (k *leaseKeeper) due() <-chan time.Time { return timerC(k.tick) }

// refresh sends a refresh; its answer comes on results.
func (k *leaseKeeper) refresh() {
	k.tick = nil
	k.sent = k.c.clock().Now()
	ctx, cancel := context.WithTimeout(context.Background(), k.cadence)
	k.inflight = cancel
	k.wg.Add(1)
	go func() {
		defer k.wg.Done()
		err := k.c.refresh(ctx, k.id, k.lease)
		if errors.Is(err, context.DeadlineExceeded) {
			err = &noAnswerError{k.cadence}
		}
		k.results <- err
	}()
}

// answered takes the answer of the refresh in flight and schedules the next
// one. It returns an error when the microVM is no longer running, which ends
// the wait for the command.
func (k *leaseKeeper) answered(err error) error {
	k.inflight()
	k.inflight = nil
	k.wg.Wait()
	// The lifetime a refresh grants runs from when it was sent.
	next := k.cadence - k.c.clock().Now().Sub(k.sent)
	switch {
	case k.paused:
	case next <= 0 || errors.As(err, new(*noAnswerError)):
		k.refresh()
	default:
		k.tick = k.c.clock().NewTimer(next)
	}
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
		k.c.warn(k.failure.Error() + "; the command keeps running until the runtime pauses the VM")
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

// pause schedules no more refreshes; one in flight still answers.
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

// noAnswerError is a refresh that did not answer within a half lease.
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
