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
	// Lease is the microVM's lifetime that the CLI keeps extending while the
	// command runs; 0 is the runtime's default, 300 s. The lifetime the
	// connect that returned the microVM gave wins over it.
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

// KilledError is a command that ended after the CLI signalled it. Result is
// how it ended.
type KilledError struct {
	Reason KillReason
	Result *Result
}

// Error says the command was terminated.
func (e *KilledError) Error() string {
	return "the command was terminated; child processes may still run"
}

// UnkilledError is a command the CLI meant to end whose end it did not see:
// it may still be running. Signalled reports whether the agent took a signal.
type UnkilledError struct {
	Reason    KillReason
	Signalled bool
	Err       error
}

// Error says the command may still be running, and why.
func (e *UnkilledError) Error() string {
	if e.Signalled {
		return "the command was signalled but did not end; it may still be running: " + e.Err.Error()
	}
	return "the command was not signalled (" + e.Err.Error() + "); it may still be running"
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

// Exec runs cmd with args in sb, writing its stdout and stderr to the
// writers as it runs. Stdin is closed. The command runs as it is, without a
// shell: pass "sh", "-c", "…" for one.
//
// From the agent's first event on, the CLI extends the microVM's lifetime
// every half lease (see [ExecOptions.Lease]). A cancel of ctx or the end of
// opts.Timeout ends the command: SIGTERM, then SIGKILL after [KillGrace]; its
// end is then a [KilledError], or an [UnkilledError] when the CLI did not
// see it end.
func (c *Client) Exec(ctx context.Context, sb *MicroVM, cmd string, args []string, stdout, stderr io.Writer, opts ExecOptions) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, &StreamError{Err: err}
	}
	domain := c.Domain
	if sb.Domain != nil && *sb.Domain != "" {
		domain = *sb.Domain
	}
	base := fmt.Sprintf("https://%d-%s.%s", envdPort, sb.MicroVMID, domain)
	r := &run{
		c: c, client: processconnect.NewProcessClient(c.http(), base), tag: newTag(), stdout: stdout, stderr: stderr,
		lease: newLeaseKeeper(c, sb.MicroVMID, sb.leaseOr(opts.Lease), sb.connectedAt(c.clock())), items: make(chan item), quit: make(chan struct{}),
	}
	if sb.EnvdAccessToken != nil {
		r.token = *sb.EnvdAccessToken
	}
	noStdin := false
	req := connect.NewRequest(&process.StartRequest{
		Process: &process.ProcessConfig{Cmd: cmd, Args: args},
		Stdin:   &noStdin,
		Tag:     &r.tag,
	})
	r.authorize(req.Header())
	if opts.Timeout > 0 {
		agentDeadline := opts.Timeout + KillGrace + KillConfirm + startDeadlineSlack
		req.Header().Set("Connect-Timeout-Ms", strconv.FormatInt(agentDeadline.Milliseconds(), 10))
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
// took a signal; err is the last signal's error.
type kill struct {
	reason   KillReason
	accepted bool
	err      error
}

// run is one running command. Its loop is the only goroutine that touches
// its state; receive only forwards the stream.
type run struct {
	c      *Client
	client processconnect.ProcessClient
	tag    string
	token  string
	stdout io.Writer
	stderr io.Writer

	cancel context.CancelFunc
	items  chan item
	quit   chan struct{}
	wg     sync.WaitGroup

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

func (r *run) authorize(h http.Header) {
	if r.token != "" {
		h.Set("X-Access-Token", r.token)
	}
}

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
		case it := <-r.items:
			if res, done, err := r.take(ctx, it); done {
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
	if r.kill == nil {
		stop(r.silence)
		r.silence = r.c.clock().NewTimer(silenceAfter(r.lease.cadence))
	}
	switch {
	case it.ev.GetData() != nil && r.writeErr == nil:
		if err := write(it.ev.GetData(), r.stdout, r.stderr); err != nil {
			return r.writeFailed(err)
		}
	case it.ev.GetEnd() != nil:
		end := it.ev.GetEnd()
		res := &Result{ExitCode: int(end.GetExitCode()), Exited: end.GetExited(), Status: end.GetStatus(), Error: end.GetError()}
		if r.kill != nil && r.kill.accepted {
			return nil, true, &KilledError{Reason: r.kill.reason, Result: res}
		}
		return res, true, nil
	}
	return nil, false, nil
}

// writeFailed ends the command whose output could not be written. A kill
// already under way keeps its outcome, and the write error is warned about.
// A broken pipe is the reader gone: its error ends the run at once, as before.
func (r *run) writeFailed(err error) (*Result, bool, error) {
	if errors.Is(err, syscall.EPIPE) {
		return nil, true, err
	}
	r.writeErr = err
	if r.kill != nil {
		r.c.warn(fmt.Sprintf("could not write the command's output (%v); the output is cut short", err))
		return nil, false, nil
	}
	if err := r.end(KilledByOutput); err != nil {
		return nil, true, err
	}
	return nil, false, nil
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
	if r.lease.notRunningVM() {
		return &UnkilledError{Reason: reason, Err: fmt.Errorf("the runtime said the microVM is not running, it may be paused: %w", r.lease.failure)}
	}
	r.grace = r.c.clock().NewTimer(KillGrace)
	r.signal(process.Signal_SIGNAL_SIGTERM, KillGrace)
	return nil
}

// signal sends sig to the command by its tag. The wait that follows it starts
// before it is sent and bounds it, so an agent that does not answer does not
// stretch the kill past --timeout + KillGrace + KillConfirm.
func (r *run) signal(sig process.Signal, within time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	req := connect.NewRequest(&process.SendSignalRequest{
		Process: &process.ProcessSelector{Selector: &process.ProcessSelector_Tag{Tag: r.tag}},
		Signal:  sig,
	})
	r.authorize(req.Header())
	_, err := r.client.SendSignal(ctx, req)
	r.kill.err = err
	if err == nil {
		r.kill.accepted = true
	}
}

// close stops every timer and the refreshes, ends the stream and waits for
// its receiver to close it.
func (r *run) close() {
	for _, t := range []Timer{r.deadline, r.silence, r.grace, r.confirm} {
		stop(t)
	}
	r.lease.stop()
	r.cancel()
	close(r.quit)
	r.wg.Wait()
}

func stop(t Timer) {
	if t != nil {
		t.Stop()
	}
}
