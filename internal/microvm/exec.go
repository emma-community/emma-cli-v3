package microvm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"syscall"
	"time"

	"connectrpc.com/connect"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process/processconnect"
)

// KillGrace is how long a command has to end after SIGTERM before SIGKILL;
// KillConfirm how long the CLI then waits for its end before it gives up.
var (
	KillGrace   = 5 * time.Second
	KillConfirm = 2 * time.Second
)

// ExecOptions are the options of [Client.Exec].
type ExecOptions struct {
	// Lease is the lifetime that each extension gives the microVM, its
	// timeoutSeconds; 0 is the runtime's default, 300 s.
	Lease time.Duration
	// Timeout, when positive, ends the command after it: SIGTERM, then
	// SIGKILL. 0 lets it run as long as it does.
	Timeout time.Duration
}

// KillReason is why the CLI ended a command.
type KillReason int

// The reasons to end a command.
const (
	KilledByTimeout KillReason = iota + 1
	KilledByCancel
	// KilledByOutput is output the CLI could not write; see [OutputError].
	KilledByOutput
)

// KilledError is a command that ended after the CLI signalled it: by a signal,
// unless SIGTERM found no process, or in any way once the agent took the CLI's
// signal or did not answer it in time. Result is how it ended.
type KilledError struct {
	Reason KillReason
	Result *Result
}

// Error says the command was terminated.
func (e *KilledError) Error() string {
	return "the command was terminated; child processes may still run"
}

// UnkilledError is a command the CLI meant to end whose end it did not see:
// it may still be running. Signalled reports whether the agent took a signal,
// or did not answer one in time; false does not show that none reached it.
type UnkilledError struct {
	Reason    KillReason
	Signalled bool
	Err       error
}

// Error says the command may still be running, and why.
func (e *UnkilledError) Error() string {
	if e.Signalled {
		return "a signal was sent to the command but its end was not seen; it may still be running: " + e.Err.Error()
	}
	return "no signal to the command was confirmed (" + e.Err.Error() + "); it may still be running"
}

// Unwrap returns the cause.
func (e *UnkilledError) Unwrap() error { return e.Err }

// OutputError is a command whose output the CLI could not write. The CLI
// then ended it: Kill is how that went, a [KilledError] or an
// [UnkilledError], or nil when the command ended before it was signalled.
type OutputError struct {
	Err  error
	Kill error
}

// Error names the write error and how the command ended.
func (e *OutputError) Error() string {
	end := "the command ended before it was signalled"
	if e.Kill != nil {
		end = e.Kill.Error()
	}
	return "could not write the command's output (" + e.Err.Error() + "); " + end
}

// Unwrap returns the write error only: the kill is the CLI's, not the
// user's or --timeout's.
func (e *OutputError) Unwrap() error { return e.Err }

// startDeadlineSlack is added to --timeout and the kill's waits in the start's
// Connect-Timeout-Ms, so the agent's own deadline only ends a command the CLI
// could not end.
const startDeadlineSlack = 3 * time.Second

// MaxConnectTimeoutMS is the longest start deadline the connect protocol
// accepts in Connect-Timeout-Ms: ten digits of milliseconds.
const MaxConnectTimeoutMS = 9_999_999_999

// startDeadline is the agent's deadline for a command with timeout: the
// timeout plus the kill's waits and the start's slack.
func startDeadline(timeout time.Duration) time.Duration {
	return timeout + KillGrace + KillConfirm + startDeadlineSlack
}

// TimeoutFits reports whether timeout's padded start deadline fits
// Connect-Timeout-Ms. 0, no timeout, always fits.
func TimeoutFits(timeout time.Duration) bool {
	if timeout == 0 {
		return true
	}
	if timeout < 0 || timeout > time.Duration(MaxConnectTimeoutMS)*time.Millisecond {
		return false
	}
	return startDeadline(timeout).Milliseconds() <= MaxConnectTimeoutMS
}

// Exec runs cmd with args in the microVM, writing its stdout and stderr to
// the writers as it runs. Stdin is closed. The command runs as it is, without
// a shell: pass "sh", "-c", "…" for one.
//
// Exec first extends the microVM's lifetime: when that is refused, or ctx is
// cancelled before it is granted, nothing is started and the error is the
// plain cause. opts.Timeout counts from there. The start is sent once and
// never repeated.
//
// From the agent's first event on, the CLI extends the microVM's lifetime
// every half lease (see [ExecOptions.Lease]). A cancel of ctx or the end of
// opts.Timeout ends the command: SIGTERM, then SIGKILL after [KillGrace]; its
// end is then a [KilledError], or an [UnkilledError] when the CLI did not
// see it end. A command that exited by itself keeps its own [Result] when each
// signal was answered with an error or the connection broke before the answer;
// one that ended by a signal, only when SIGTERM found no process.
//
// A reader that does not keep up sets the pace of the command's output, but
// holds off neither the end of opts.Timeout, a cancel nor the lifetime
// extensions. During a kill, output that comes while the reader is still
// busy is dropped with a warning; Exec may then return while that last write
// still runs, and the writers get no write after it. A last write that fails,
// or is still under way after a short wait, is warned about too. The
// warnings go to [Client.Warn] from a goroutine of their own, which Exec
// waits for only briefly: a stalled warning reader holds off nothing either.
func (c *Client) Exec(ctx context.Context, cmd string, args []string, stdout, stderr io.Writer, opts ExecOptions) (*Result, error) {
	admitted := c.clock().Now()
	if err := c.admit(ctx); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	warns := newWarner(c)
	r := &run{
		c: c, client: processconnect.NewProcessClient(c, c.BaseURL), tag: newTag(), stdout: stdout, stderr: stderr, warns: warns,
		lease: newLeaseKeeper(c, warns.warn, opts.Lease, admitted), items: make(chan item), written: make(chan error, 1), quit: make(chan struct{}),
	}
	noStdin := false
	req := connect.NewRequest(&process.StartRequest{
		Process: &process.ProcessConfig{Cmd: cmd, Args: args},
		Stdin:   &noStdin,
		Tag:     &r.tag,
	})
	if opts.Timeout > 0 {
		req.Header().Set("Connect-Timeout-Ms", strconv.FormatInt(startDeadline(opts.Timeout).Milliseconds(), 10))
		r.deadline = c.clock().NewTimer(opts.Timeout)
	}
	// The stream outlives ctx: a cancel ends the command, then the stream.
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	r.cancel = cancel
	r.wg.Add(1)
	go r.receive(streamCtx, req)
	defer r.close()
	res, err := r.loop(ctx)
	if r.kill != nil && r.kill.reason == KilledByOutput {
		return nil, &OutputError{Err: r.writeErr, Kill: err}
	}
	return res, err
}

// newTag names a start so that a signal reaches its process.
func newTag() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// item is an event of the agent, or the end of its stream.
type item struct {
	ev     *process.ProcessEvent
	closed bool
	err    error
}

// kill is the CLI ending the command. accepted reports whether the agent
// took a signal, or did not answer it in time; missed that SIGTERM was
// forwarded and found no process; err is the last signal's error.
type kill struct {
	reason   KillReason
	accepted bool
	missed   bool
	err      error
}

// run is one running command. Its loop is the only goroutine that touches
// its state; receive only forwards the stream, and a write only writes.
type run struct {
	c      *Client
	client processconnect.ProcessClient
	tag    string
	stdout io.Writer
	stderr io.Writer
	warns  *warner

	cancel context.CancelFunc
	items  chan item
	// written takes the result of the write under way; writing is one
	// under way. A write that outlives the run ends into its buffer.
	written chan error
	writing bool
	quit    chan struct{}
	wg      sync.WaitGroup

	started bool
	lease   *leaseKeeper
	silence Timer
	// deadline is --timeout; grace and confirm are the kill's waits.
	deadline, grace, confirm Timer
	kill                     *kill
	// writeErr is the first output the CLI could not write; the output after
	// it is dropped.
	writeErr error
}

// errBehind is output that came during a kill while the reader was still
// busy with the output before it.
var errBehind = errors.New("the reader fell behind while the command was being terminated")

// errStalled is the last write still under way when the run is over.
var errStalled = fmt.Errorf("the reader did not take the last output within %s", writeSettle)

// receive starts the command and forwards the agent's events, then the end
// of the stream, until the run is closed. The start runs here too: it may
// wait for the agent's first answer, and a cancel must still end the command.
func (r *run) receive(ctx context.Context, req *connect.Request[process.StartRequest]) {
	defer r.wg.Done()
	stream, err := r.client.Start(ctx, req)
	if err != nil {
		select {
		case r.items <- item{closed: true, err: err}:
		case <-r.quit:
		}
		return
	}
	defer func() { _ = stream.Close() }()
	for stream.Receive() {
		select {
		case r.items <- item{ev: stream.Msg().GetEvent()}:
		case <-r.quit:
			return
		}
	}
	select {
	case r.items <- item{closed: true, err: stream.Err()}:
	case <-r.quit:
	}
}

func (r *run) loop(ctx context.Context) (*Result, error) {
	cancelled := ctx.Done()
	for {
		var err error
		select {
		case it := <-r.next():
			if res, done, err := r.take(ctx, it); done {
				return res, err
			}
		case werr := <-r.written:
			if res, done, err := r.wrote(werr); done {
				return res, err
			}
		case <-cancelled:
			cancelled = nil
			err = r.end(KilledByCancel)
		case <-timerC(r.deadline):
			r.deadline = nil
			err = r.end(KilledByTimeout)
		case <-r.lease.due():
			r.lease.fire()
		case answer := <-r.lease.results:
			if err = r.lease.answered(answer); r.kill != nil {
				err = nil // the kill's own waits bound it
			}
		case <-timerC(r.silence):
			err = &StreamError{Err: fmt.Errorf("the agent sent nothing, not even a keepalive, for %s", silenceAfter(r.lease.cadence)), Lease: r.lease.failure}
		case <-timerC(r.grace):
			r.grace = nil
			if res, done, err := r.offered(ctx); done {
				return res, err
			}
			r.confirm = r.c.clock().NewTimer(KillConfirm)
			r.signal(process.Signal_SIGNAL_SIGKILL, KillConfirm)
		case <-timerC(r.confirm):
			r.confirm = nil
			if res, done, err := r.offered(ctx); done {
				return res, err
			}
			err = r.kill.err
			if err == nil {
				err = fmt.Errorf("no end within %s of SIGKILL", KillConfirm)
			}
			err = &UnkilledError{Reason: r.kill.reason, Signalled: r.kill.accepted, Err: err}
		}
		if err != nil {
			return nil, err
		}
	}
}

// next is the stream while the run reads it: not while the reader is busy,
// so that the stream waits for it, unless a kill is under way, which output
// must not hold off.
func (r *run) next() <-chan item {
	if r.writing && r.kill == nil {
		return nil
	}
	return r.items
}

// offered takes the item the stream already offers, if any. A kill timer
// that fired while a signal call blocked the loop counts only after it: an
// end that is already there wins over it. Only that one item: a command that
// keeps writing must not hold the kill off.
func (r *run) offered(ctx context.Context) (res *Result, done bool, err error) {
	select {
	case it := <-r.items:
		return r.take(ctx, it)
	default:
		return nil, false, nil
	}
}

// take handles an item of the stream; done reports whether the run is over.
func (r *run) take(ctx context.Context, it item) (res *Result, done bool, err error) {
	if it.closed {
		err := it.err
		if err == nil {
			err = errors.New("the agent closed the stream before the command ended")
		}
		if r.kill != nil {
			return nil, true, &UnkilledError{Reason: r.kill.reason, Signalled: r.kill.accepted, Err: err}
		}
		err = failure(ctx, err, r.started)
		var se *StreamError
		if errors.As(err, &se) {
			se.Lease = r.lease.failure
		}
		return nil, true, err
	}
	// Any message of the agent, a keepalive included, shows it took the
	// request, and that it is alive.
	if !r.started && r.kill == nil {
		r.lease.arm()
	}
	r.started = true
	if end := it.ev.GetEnd(); end != nil {
		res := &Result{ExitCode: int(end.GetExitCode()), Exited: end.GetExited(), Status: end.GetStatus(), Error: end.GetError()}
		// An end by a signal is the kill's even when no signal was confirmed: the
		// answer may have been lost. A command that exited by itself, or was gone
		// before SIGTERM, then keeps its own result.
		if r.kill != nil && (r.kill.accepted || !res.Exited && !r.kill.missed) {
			return nil, true, &KilledError{Reason: r.kill.reason, Result: res}
		}
		return res, true, nil
	}
	if d := it.ev.GetData(); d != nil {
		if res, done, err := r.output(d); done {
			return res, done, err
		}
	}
	r.watch()
	return nil, false, nil
}

// output hands d to a write of its own. Output that comes while the reader
// is still busy, which the run reads only during a kill, is dropped with
// all the output after it.
func (r *run) output(d *process.ProcessEvent_DataEvent) (*Result, bool, error) {
	if r.writing && r.writeErr == nil {
		// Only during a kill: the reader gets writeSettle to take the last
		// write before it is given up on, once.
		if res, done, err := r.settle(); done {
			return res, done, err
		}
	}
	// Output after a failed or cut write is dropped.
	switch {
	case r.writing && r.writeErr == nil:
		r.cutShort(errBehind)
	case r.writeErr == nil:
		r.writing = true
		go func() { r.written <- write(d, r.stdout, r.stderr) }()
	}
	return nil, false, nil
}

// writeSettle is how long the run waits for a write under way when it cannot
// go on without it: enough for a write that only waits to be scheduled, too
// little for a stalled reader to hold off the kill.
const writeSettle = 200 * time.Millisecond

// settle gives the write under way writeSettle to end, and takes its end as
// the loop does.
func (r *run) settle() (*Result, bool, error) {
	t := time.NewTimer(writeSettle)
	defer t.Stop()
	select {
	case err := <-r.written:
		return r.wrote(err)
	case <-t.C:
		return nil, false, nil
	}
}

// wrote takes the end of a write: the watchdog counts again from here.
func (r *run) wrote(err error) (*Result, bool, error) {
	r.writing = false
	r.watch()
	if err != nil {
		return r.writeFailed(err)
	}
	return nil, false, nil
}

// watch counts the agent's silence from now on. Not during a kill, whose own
// waits bound it, nor while the reader is busy: the run does not read the
// stream then, and the silence is not the agent's.
func (r *run) watch() {
	stop(r.silence)
	r.silence = nil
	if r.kill == nil && !r.writing {
		r.silence = r.c.clock().NewTimer(silenceAfter(r.lease.cadence))
	}
}

// writeFailed ends the command whose output could not be written. A kill
// already under way keeps its outcome, and the write error is warned about.
// A broken pipe is the reader gone: its error ends the run at once, as before.
func (r *run) writeFailed(err error) (*Result, bool, error) {
	if errors.Is(err, syscall.EPIPE) {
		return nil, true, err
	}
	if r.kill != nil {
		r.cutShort(err)
		return nil, false, nil
	}
	r.writeErr = err
	if err := r.end(KilledByOutput); err != nil {
		return nil, true, err
	}
	return nil, false, nil
}

// cutShort drops the output from err on, with a warning; only the first cut
// of a run counts.
func (r *run) cutShort(err error) {
	if r.writeErr != nil {
		return
	}
	r.writeErr = err
	r.warns.warn(fmt.Sprintf("could not write the command's output (%v); the output is cut short", err))
}

// end starts to end the command for reason: SIGTERM now, SIGKILL after the
// grace. Only the first reason counts. A microVM the runtime said is not
// running gets no signal: the command may run on when it resumes.
func (r *run) end(reason KillReason) error {
	if r.kill != nil {
		return nil
	}
	r.kill = &kill{reason: reason}
	r.lease.pause()
	stop(r.silence)
	r.silence = nil
	if r.lease.notRunning() {
		return &UnkilledError{Reason: reason, Err: fmt.Errorf("the runtime said the microVM is not running, it may be paused: %w", r.lease.failure)}
	}
	r.grace = r.c.clock().NewTimer(KillGrace)
	r.signal(process.Signal_SIGNAL_SIGTERM, KillGrace)
	// Only SIGTERM: a 404 to SIGKILL is normal when SIGTERM ended the command
	// and its answer was lost. Not the gateway's own 404: it forwarded nothing.
	var apiErr *emma.APIError
	r.kill.missed = errors.As(r.kill.err, &apiErr) && apiErr.StatusCode == http.StatusNotFound && !refused(apiErr)
	return nil
}

// signal sends sig to the command by its tag. The wait that follows it starts
// before it is sent and bounds it, so an agent that does not answer does not
// stretch the kill past --timeout + KillGrace + KillConfirm. A signal with no
// answer in time counts as taken: the command may have got it.
func (r *run) signal(sig process.Signal, within time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	req := connect.NewRequest(&process.SendSignalRequest{
		Process: &process.ProcessSelector{Selector: &process.ProcessSelector_Tag{Tag: r.tag}},
		Signal:  sig,
	})
	_, err := r.client.SendSignal(ctx, req)
	r.kill.err = err
	if err == nil || ctx.Err() != nil && !errors.As(err, new(*emma.APIError)) {
		r.kill.accepted = true
	}
}

// close waits briefly for the last write and the warnings, stops every timer
// and the refreshes, ends the stream and waits for its receiver to close it.
func (r *run) close() {
	if r.writing && r.writeErr == nil {
		r.lastWrite()
	}
	r.warns.flush()
	for _, t := range []Timer{r.deadline, r.silence, r.grace, r.confirm} {
		stop(t)
	}
	r.lease.stop()
	r.cancel()
	close(r.quit)
	r.wg.Wait()
}

// lastWrite orders the last write before the return, unless the reader
// stalls: then the write ends into the buffer of written. A last write that
// fails or stalls cuts the output short; a broken pipe is the reader gone.
func (r *run) lastWrite() {
	t := time.NewTimer(writeSettle)
	defer t.Stop()
	var err error
	select {
	case err = <-r.written:
	case <-t.C:
		err = errStalled
	}
	if err != nil && !errors.Is(err, syscall.EPIPE) {
		r.cutShort(err)
	}
}

func stop(t Timer) {
	if t != nil {
		t.Stop()
	}
}
