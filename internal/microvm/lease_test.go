package microvm

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The lease is the instance's timeoutSeconds, 300 s by default, kept between
// 15 s and an hour.
func TestLease_Durations(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{
		0:                300 * time.Second,
		-time.Second:     300 * time.Second,
		10 * time.Second: 15 * time.Second,
		15 * time.Second: 15 * time.Second,
		2 * time.Minute:  2 * time.Minute,
		time.Hour:        time.Hour,
		2 * time.Hour:    time.Hour,
	} {
		if got := leaseDuration(in); got != want {
			t.Errorf("leaseDuration(%s) = %s, want %s", in, got, want)
		}
	}
}

// A failed refresh is retried an eighth of the lease later, at most 15 s.
func TestLease_RefreshRetry(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{
		15 * time.Second:  1875 * time.Millisecond,
		60 * time.Second:  7500 * time.Millisecond,
		120 * time.Second: 15 * time.Second,
		300 * time.Second: 15 * time.Second,
		time.Hour:         15 * time.Second,
	} {
		if got := refreshRetry(in); got != want {
			t.Errorf("refreshRetry(%s) = %s, want %s", in, got, want)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// keeper is a lease keeper whose refreshes go to rt, with the warnings it
// gives.
func keeper(rt roundTrip) (*leaseKeeper, *[]string) {
	var warns []string
	c := &Client{Domain: "microvm.example.com", HTTP: &http.Client{Transport: rt}, Warn: func(m string) { warns = append(warns, m) }}
	return newLeaseKeeper(c, c.warn, "vm", time.Minute, time.Now()), &warns
}

// A refresh with no answer within the retry interval is given up, warned
// about once, and sent again at once while the lifetime lasts.
func TestLease_RefreshWithoutAnswer(t *testing.T) {
	var calls atomic.Int32
	k, warns := keeper(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	k.retry = 10 * time.Millisecond
	k.refresh()
	for range 2 {
		<-k.due()
		k.fire()
		if err := k.answered(<-k.results); err != nil {
			t.Fatal(err)
		}
	}
	k.stop()
	if got := calls.Load(); got != 3 {
		t.Errorf("%d refreshes, want 3", got)
	}
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "no answer within 10ms") || k.tick != nil {
		t.Errorf("warnings %q, tick %v", *warns, k.tick)
	}
}

// A refresh whose answer is already there when its give-up fires keeps that
// answer: a 409 is a paused microVM, not a refresh without an answer.
func TestLease_AnswerBeforeTheGiveUpWins(t *testing.T) {
	k, warns := keeper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusConflict, Body: io.NopCloser(strings.NewReader(`{"message":"paused"}`)), Request: r}, nil
	})
	defer k.stop()
	k.retry = 10 * time.Millisecond
	k.refresh()
	for len(k.results) == 0 {
		time.Sleep(time.Millisecond)
	}
	<-k.due()
	k.fire()
	if err := k.answered(<-k.results); err != nil {
		t.Fatal(err)
	}
	if !k.notRunningVM() || k.notRunning != 1 {
		t.Errorf("failure %v, %d not running in a row, want the 409", k.failure, k.notRunning)
	}
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "409") || strings.Contains((*warns)[0], "no answer") {
		t.Errorf("warnings %q", *warns)
	}
}

// A refresh that fails on the network is warned about and tried again a
// retry interval later.
func TestLease_RefreshNetworkFailure(t *testing.T) {
	k, warns := keeper(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })
	k.refresh()
	if err := k.answered(<-k.results); err != nil || k.tick == nil {
		t.Fatalf("err %v, tick %v", err, k.tick)
	}
	k.stop()
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "connection refused") {
		t.Errorf("warnings %q", *warns)
	}
}

// Only refreshes in a row that say the microVM is not running end the wait:
// another answer in between starts the count again.
func TestLease_NotRunningInARow(t *testing.T) {
	answers := []int{http.StatusConflict, http.StatusInternalServerError, http.StatusConflict, http.StatusNoContent, http.StatusNotFound, http.StatusConflict}
	i := 0
	k, _ := keeper(func(*http.Request) (*http.Response, error) {
		code := answers[i]
		i++
		return &http.Response{StatusCode: code, Body: http.NoBody}, nil
	})
	defer k.stop()
	for n := range answers {
		k.refresh()
		err := k.answered(<-k.results)
		var se *StreamError
		if last := n == len(answers)-1; last != (err != nil) || last && (!errors.As(err, &se) || !strings.Contains(se.Lease.Error(), "409")) {
			t.Fatalf("answer %d (%d): %v", n, answers[n], err)
		}
		stop(k.tick)
	}
}
