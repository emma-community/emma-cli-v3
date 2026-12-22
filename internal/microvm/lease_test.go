package microvm

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The lease is the instance's timeoutSeconds, 300 s by default and at most an
// hour. A refresh grants no more than that, so a shorter one is not raised.
func TestLease_Durations(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{
		0:                300 * time.Second,
		-time.Second:     300 * time.Second,
		time.Second:      time.Second,
		10 * time.Second: 10 * time.Second,
		2 * time.Minute:  2 * time.Minute,
		time.Hour:        time.Hour,
		2 * time.Hour:    time.Hour,
	} {
		if got := leaseDuration(in); got != want {
			t.Errorf("leaseDuration(%s) = %s, want %s", in, got, want)
		}
	}
}

// A failed refresh is retried an eighth of the lease later, at most 15 s and
// at least 1.875 s, so that a short lease does not give a refresh up at once.
func TestLease_RefreshRetry(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{
		time.Second:       1875 * time.Millisecond,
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
	c := &Client{BaseURL: "https://gateway.example.com/microvm", HTTP: &http.Client{Transport: rt}, Warn: func(m string) { warns = append(warns, m) }}
	return newLeaseKeeper(c, c.warn, time.Minute, time.Now()), &warns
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
// answer: a 404 is a microVM that is gone, not a refresh without an answer.
func TestLease_AnswerBeforeTheGiveUpWins(t *testing.T) {
	k, warns := keeper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{"message":"gone"}`)), Request: r}, nil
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
	if k.gone != 1 {
		t.Errorf("failure %v, %d times gone in a row, want the 404", k.failure, k.gone)
	}
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "404") || strings.Contains((*warns)[0], "no answer") {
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

// Two refreshes in a row that say the microVM is gone end the wait; those that
// say it is not runnable only once its lifetime is over, as the command may run
// on until then. Any other answer in between starts the count again.
func TestLease_NotRunningInARow(t *testing.T) {
	type answer struct {
		status int
		body   string
	}
	// Error bodies as the API answers them.
	gone := answer{http.StatusNotFound, `{"code":"NOT_FOUND","message":"microVM sandbox not found"}`}
	notRunnable := answer{http.StatusUnprocessableEntity,
		`{"code":"UNPROCESSABLE_CONTENT","message":"Action rejected: the microVM is paused or has reached its maximum run time","details":{"reason":"ERR_TARGET_NOT_RUNNABLE"}}`}
	noSandbox := answer{http.StatusUnprocessableEntity,
		`{"code":"UNPROCESSABLE_CONTENT","message":"Action rejected: the microVM has no sandbox yet","details":{"reason":"ERR_DEPENDENCY_MISSING"}}`}
	conflict := answer{http.StatusConflict, `{"code":"CONFLICT","message":"busy","details":{"reason":"ERR_TARGET_BUSY"}}`}
	failed, granted := answer{status: http.StatusInternalServerError}, answer{status: http.StatusNoContent}
	for _, tc := range []struct {
		name    string
		expired bool
		answers []answer
		ends    bool // at the last answer
	}{
		{"gone twice", false, []answer{gone, gone}, true},
		{"gone, a failure between", false, []answer{gone, failed, gone}, false},
		{"gone, a grant between", false, []answer{gone, granted, gone}, false},
		{"not runnable while the lifetime lasts", false, []answer{notRunnable, notRunnable, notRunnable}, false},
		{"not runnable, then gone, while it lasts", false, []answer{notRunnable, gone}, false},
		{"not runnable twice, lifetime over", true, []answer{notRunnable, notRunnable}, true},
		{"not runnable, then gone, lifetime over", true, []answer{notRunnable, gone}, true},
		{"not runnable, a failure between, lifetime over", true, []answer{notRunnable, failed, notRunnable}, false},
		{"not runnable, a grant between, lifetime over", true, []answer{notRunnable, granted, notRunnable, notRunnable}, false},
		{"another reason, lifetime over", true, []answer{noSandbox, noSandbox}, false},
		{"a conflict, lifetime over", true, []answer{conflict, conflict}, false},
	} {
		i := 0
		k, _ := keeper(func(r *http.Request) (*http.Response, error) {
			a := tc.answers[i]
			i++
			return &http.Response{StatusCode: a.status, Body: io.NopCloser(strings.NewReader(a.body)), Request: r}, nil
		})
		if tc.expired {
			k.expires = k.sent
		}
		for n, a := range tc.answers {
			k.refresh()
			err := k.answered(<-k.results)
			// The end is decided before the next refresh is armed, and the
			// last answer arms none.
			if err != nil && k.tick != nil {
				t.Errorf("%s: answer %d: a refresh is armed after the end", tc.name, n)
			}
			stop(k.tick)
			var se *StreamError
			if want := tc.ends && n == len(tc.answers)-1; want != (err != nil) || want != k.notRunning() ||
				want && (!errors.As(err, &se) || !strings.Contains(se.Lease.Error(), strconv.Itoa(a.status))) {
				t.Errorf("%s: answer %d (%d): %v, not running %v", tc.name, n, a.status, err, k.notRunning())
			}
		}
		k.stop()
	}
}
