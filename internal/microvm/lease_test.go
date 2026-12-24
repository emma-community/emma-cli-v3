package microvm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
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

// login is the SDK's HTTP client, which gets a token and adds it to a request,
// over rt.
func login(t *testing.T, rt roundTrip) *http.Client {
	t.Helper()
	c, err := emma.New(context.Background(), emma.WithCredentials("id", "secret"), emma.WithBaseURL("https://gateway.example.com"), emma.WithHTTPClient(&http.Client{Transport: rt}))
	if err != nil {
		t.Fatal(err)
	}
	return c.Gen().Broker().ClientInterface.(*broker.Client).Client.(*http.Client)
}

// Refreshes that fail are warned about, once per cause. Only those that say the
// microVM is gone end the run, at the second in a row; any other never does,
// not even once the lifetime is over.
func TestLease_FailedRefreshes(t *testing.T) {
	const token = `{"accessToken":"token","refreshToken":"refresh","expiresIn":300}`
	for _, tc := range []struct {
		name    string
		token   int // the status of the token endpoint; 0 is no answer
		refresh int
		warning string
		ends    bool
	}{
		{"400", 200, 400, "400", false},
		{"401", 200, 401, "401", false},
		{"403", 200, 403, "403", false},
		{"404", 200, 404, "404", true},
		{"409", 200, 409, "409", false},
		{"no token: no answer", 0, 204, "connection refused", false},
		{"no token: 401", 401, 204, "401", false},
		// The SDK's error for it is the same as for a refresh: it counts as gone.
		{"no token: 404", 404, 204, "404", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, warns := keeper(nil)
			k.c.HTTP = login(t, func(r *http.Request) (*http.Response, error) {
				status, body := tc.refresh, ""
				if strings.HasSuffix(r.URL.Path, "/issue-token") {
					status, body = tc.token, token
				}
				if status == 0 {
					return nil, errors.New("connection refused")
				}
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			defer k.stop()
			k.expires = k.sent // the lifetime is over
			for n := 1; n <= 3; n++ {
				k.refresh()
				err := k.answered(<-k.results)
				stop(k.tick)
				if ends := tc.ends && n >= refusalLimit; ends != (err != nil) {
					t.Fatalf("refresh %d: %v, want an end %v", n, err, ends)
				}
				if len(*warns) != 1 || !strings.Contains((*warns)[0], tc.warning) {
					t.Fatalf("refresh %d: warnings %q, want one with %q", n, *warns, tc.warning)
				}
			}
		})
	}
}

// nowClock is the wall clock but for its time, which a test sets.
type nowClock struct {
	realClock
	now time.Time
}

func (c *nowClock) Now() time.Time { return c.now }

// A granted refresh starts the count of refusals again: one refusal from before
// it and one after its lifetime is over are not two in a row.
func TestLease_AGrantResetsTheRefusals(t *testing.T) {
	const notRunnable = `{"code":"UNPROCESSABLE_CONTENT","message":"Action rejected: the microVM is paused or has reached its maximum run time","details":{"reason":"ERR_TARGET_NOT_RUNNABLE"}}`
	answers := []int{http.StatusUnprocessableEntity, http.StatusNoContent, http.StatusUnprocessableEntity}
	k, _ := keeper(func(r *http.Request) (*http.Response, error) {
		status := answers[0]
		answers = answers[1:]
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(notRunnable)), Request: r}, nil
	})
	defer k.stop()
	clock := &nowClock{now: k.sent}
	k.c.Clock = clock
	for _, wait := range []time.Duration{k.cadence, k.retry, k.lease + time.Second} {
		clock.now = clock.now.Add(wait)
		k.refresh()
		err := k.answered(<-k.results)
		stop(k.tick)
		if err != nil || k.notRunning() {
			t.Fatalf("%s after the refresh before: %v, not running %v", wait, err, k.notRunning())
		}
	}
	if k.refusals != 1 || clock.now.Before(k.expires) {
		t.Errorf("%d refusals, lifetime until %s at %s; want 1, after the lifetime", k.refusals, k.expires, clock.now)
	}
}
