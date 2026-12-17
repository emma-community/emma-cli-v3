package testutil

import (
	"sync"
	"testing"
	"time"

	"github.com/emma-community/emma-cli-v3/internal/microvm"
)

// FakeClock is a microvm.Clock whose time moves only when a test advances
// it, so that a test can run a long command's lease and kill steps at once.
type FakeClock struct {
	mu      sync.Mutex
	now     time.Time
	armed   []*fakeTimer
	created map[time.Duration]int
}

// NewFakeClock returns a clock at a fixed instant.
func NewFakeClock() *FakeClock {
	return &FakeClock{now: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), created: map[time.Duration]int{}}
}

type fakeTimer struct {
	c     *FakeClock
	d     time.Duration
	at    time.Time
	ch    chan time.Time
	armed bool
}

// Now returns the clock's time.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// NewTimer returns a timer that fires when the clock is advanced by d.
func (c *FakeClock) NewTimer(d time.Duration) microvm.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{c: c, d: d, at: c.now.Add(d), ch: make(chan time.Time, 1), armed: true}
	c.armed = append(c.armed, t)
	c.created[d]++
	return t
}

// C is the channel the timer fires on.
func (t *fakeTimer) C() <-chan time.Time { return t.ch }

// Stop disarms the timer; it reports whether the timer was armed.
func (t *fakeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := t.armed
	t.c.disarm(t)
	return was
}

func (c *FakeClock) disarm(t *fakeTimer) {
	t.armed = false
	for i, a := range c.armed {
		if a == t {
			c.armed = append(c.armed[:i], c.armed[i+1:]...)
			return
		}
	}
}

// Advance moves the clock by d and fires every timer that is due.
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, t := range append([]*fakeTimer(nil), c.armed...) {
		if !t.at.After(c.now) {
			c.disarm(t)
			t.ch <- c.now
		}
	}
}

// Pending is the number of armed timers.
func (c *FakeClock) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.armed)
}

// Created is the number of timers of duration d made so far.
func (c *FakeClock) Created(d time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.created[d]
}

// AwaitTimer waits until a timer of duration d is armed; it fails t after
// five seconds.
func (c *FakeClock) AwaitTimer(t testing.TB, d time.Duration) {
	t.Helper()
	await(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, a := range c.armed {
			if a.d == d {
				return true
			}
		}
		return false
	}, "a timer of %s", d)
}

// AwaitCreated waits until n timers of duration d were made.
func (c *FakeClock) AwaitCreated(t testing.TB, d time.Duration, n int) {
	t.Helper()
	await(t, func() bool { return c.Created(d) >= n }, "%d timers of %s", n, d)
}

// await polls cond until it holds; it fails t after five seconds.
func await(t testing.TB, cond func() bool, what string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 5 s for "+what, args...)
		}
		time.Sleep(time.Millisecond)
	}
}
