package microvm

import (
	"bytes"
	"context"
	"io"
	"math"
	"testing"
	"time"

	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
)

// The padded start deadline must fit the ten-digit Connect-Timeout-Ms header;
// the check matches the header's milliseconds and guards the duration
// overflow.
func TestTimeoutFits(t *testing.T) {
	longest := time.Duration(MaxConnectTimeoutMS)*time.Millisecond - (KillGrace + KillConfirm + startDeadlineSlack)
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		want    bool
	}{
		{"none", 0, true},
		{"negative", -time.Second, false},
		{"under the limit", longest - time.Millisecond, true},
		{"at the limit", longest, true},
		{"a sub-millisecond over still truncates to the limit", longest + 999*time.Microsecond, true},
		{"a millisecond over", longest + time.Millisecond, false},
		{"past a ten-digit header on its own", time.Duration(MaxConnectTimeoutMS) * time.Millisecond, false},
		{"overflowing", time.Duration(math.MaxInt64), false},
	} {
		if got := TimeoutFits(tc.timeout); got != tc.want {
			t.Errorf("%s: TimeoutFits(%v) = %v, want %v", tc.name, tc.timeout, got, tc.want)
		}
	}
	if got := startDeadline(longest).Milliseconds(); got != MaxConnectTimeoutMS {
		t.Errorf("startDeadline(at the limit) = %d ms, want %d", got, MaxConnectTimeoutMS)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func dataItem(s string) item {
	return item{ev: &process.ProcessEvent{Event: &process.ProcessEvent_Data{Data: &process.ProcessEvent_DataEvent{
		Output: &process.ProcessEvent_DataEvent_Stdout{Stdout: []byte(s)}}}}}
}

// While the reader is busy and no kill is under way the run takes nothing
// more from the stream: the stream waits, nothing piles up in the CLI, and
// the output keeps its order.
func TestRun_TheStreamWaitsForABusyReader(t *testing.T) {
	release := make(chan struct{})
	var out bytes.Buffer // written by one write at a time, read after the run
	w := io.Writer(writerFunc(func(p []byte) (int, error) {
		<-release
		return out.Write(p)
	}))
	c := &Client{}
	r := &run{
		c: c, stdout: w, stderr: w, warns: newWarner(c), lease: newLeaseKeeper(c, c.warn, "vm", time.Hour, time.Now()),
		items: make(chan item), written: make(chan error, 1), quit: make(chan struct{}), cancel: func() {},
	}
	defer r.close()
	type ended struct {
		res *Result
		err error
	}
	done := make(chan ended, 1)
	go func() {
		res, err := r.loop(context.Background())
		done <- ended{res, err}
	}()
	r.items <- dataItem("a")
	select {
	case r.items <- dataItem("b"):
		t.Fatal("the run took more output while the reader was busy")
	case <-time.After(50 * time.Millisecond):
	}
	release <- struct{}{}
	r.items <- dataItem("b")
	release <- struct{}{}
	r.items <- item{ev: &process.ProcessEvent{Event: &process.ProcessEvent_End{End: &process.ProcessEvent_EndEvent{Exited: true}}}}
	got := <-done
	if got.err != nil || !got.res.Exited || out.String() != "ab" {
		t.Fatalf("res %+v, err %v, output %q", got.res, got.err, out.String())
	}
}

// The silence of a run whose reader is busy is not the agent's: the watchdog
// is off while a write runs and counts again from its end.
func TestRun_ABusyReaderIsNotSilence(t *testing.T) {
	release := make(chan struct{}, 1)
	w := io.Writer(writerFunc(func(p []byte) (int, error) {
		select { // a write on the loop itself must not hang the test
		case <-release:
		case <-time.After(time.Second):
		}
		return len(p), nil
	}))
	c := &Client{}
	r := &run{
		c: c, stdout: w, stderr: w, warns: newWarner(c), lease: newLeaseKeeper(c, c.warn, "vm", time.Hour, time.Now()),
		items: make(chan item), written: make(chan error, 1), quit: make(chan struct{}), cancel: func() {},
	}
	defer r.close()
	r.watch()
	if _, done, err := r.take(context.Background(), dataItem("a")); done || err != nil {
		t.Fatalf("done %v, err %v", done, err)
	}
	if r.silence != nil {
		t.Fatal("the silence is counted while the reader is busy")
	}
	release <- struct{}{}
	if _, done, err := r.wrote(<-r.written); done || err != nil {
		t.Fatalf("done %v, err %v", done, err)
	}
	if r.silence == nil {
		t.Fatal("the silence is not counted again after the write")
	}
}

// A reader given up on during a kill is not waited for again: the output
// after the cut is dropped at once, so the end of the command still comes
// within the kill's own waits.
func TestRun_AReaderGivenUpOnIsNotWaitedForAgain(t *testing.T) {
	c := &Client{}
	r := &run{
		c: c, warns: newWarner(c), lease: newLeaseKeeper(c, c.warn, "vm", time.Hour, time.Now()),
		items: make(chan item), written: make(chan error, 1), quit: make(chan struct{}), cancel: func() {},
		kill: &kill{reason: KilledByTimeout}, writing: true, writeErr: errBehind,
	}
	defer r.close()
	began := time.Now()
	for range 5 {
		if _, done, err := r.output(dataItem("more").ev.GetData()); done || err != nil {
			t.Fatalf("done %v, err %v", done, err)
		}
	}
	if took := time.Since(began); took >= writeSettle {
		t.Fatalf("dropping 5 outputs took %s: the stalled reader was waited for again", took)
	}
}
