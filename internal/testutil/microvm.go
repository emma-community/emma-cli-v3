package testutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process/processconnect"
)

const (
	// MicroVMInstanceID is the product instance of instance-microvm.json.
	MicroVMInstanceID = "00000000-0000-4000-8000-0000000005b0"
	// MicroVMID is its sandboxId.
	MicroVMID = "isb7x2k9q0abc"
)

// microVMPath is where the API serves the microVM of MicroVMInstanceID:
// …/product-instances/{id}/microvm/{refreshes|process.Process/{Start|SendSignal}}.
const microVMPath = "/product-instances/" + MicroVMInstanceID + "/microvm"

// Paths of the microVM calls, as [Gateway.On] and [Gateway.Requests] take them.
const (
	MicroVMRefreshes  = "{scope}" + microVMPath + "/refreshes"
	MicroVMStart      = "{scope}" + microVMPath + processconnect.ProcessStartProcedure
	MicroVMSendSignal = "{scope}" + microVMPath + processconnect.ProcessSendSignalProcedure
)

// Refusals of a microVM call, as the API answers them.
var (
	NotPoweredOn = brokerRefusal(http.StatusUnprocessableEntity, "UNPROCESSABLE_CONTENT",
		"Action rejected: the Product Instance is not powered on", "ERR_TARGET_NOT_RUNNABLE")
	PausedOrTimeUp = brokerRefusal(http.StatusUnprocessableEntity, "UNPROCESSABLE_CONTENT",
		"Action rejected: the microVM is paused or has reached its maximum run time", "ERR_TARGET_NOT_RUNNABLE")
	NoSandboxYet = brokerRefusal(http.StatusUnprocessableEntity, "UNPROCESSABLE_CONTENT",
		"Action rejected: the microVM has no sandbox yet", "ERR_DEPENDENCY_MISSING")
	InstanceNotFound  = brokerRefusal(http.StatusNotFound, "NOT_FOUND", "Product Instance not found", "")
	SandboxNotFound   = brokerRefusal(http.StatusNotFound, "NOT_FOUND", "microVM sandbox not found", "")
	OperateNotAllowed = brokerRefusal(http.StatusForbidden, "FORBIDDEN", "Access denied", "")
)

func brokerRefusal(status int, code, msg, reason string) http.HandlerFunc {
	body := envelope(code, msg)
	if reason != "" {
		body["details"] = map[string]any{"reason": reason}
	}
	return func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, status, body) }
}

// ProxyFailure is an answer of the runtime's proxy or the agent that is not a
// success, as the API passes it on: the reason phrase as the message, without
// a code.
func ProxyFailure(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, status, map[string]any{"message": http.StatusText(status)})
	}
}

// ForwardedRefusal is the refusal of a call the gateway had forwarded, as the
// gateway passes it on: the status is kept (400, 404, 409 or 422), and the body
// is the gateway's own, a code and the reason phrase without details. Nothing
// in it says whether the call took effect.
func ForwardedRefusal(status int) http.HandlerFunc {
	body := map[int]map[string]any{
		http.StatusBadRequest:          envelope("BAD_REQUEST", "Action rejected: Bad Request"),
		http.StatusNotFound:            envelope("NOT_FOUND", "Not Found"),
		http.StatusConflict:            envelope("CONFLICT", "Action rejected: Conflict"),
		http.StatusUnprocessableEntity: envelope("UNPROCESSABLE_CONTENT", "Action rejected: Unprocessable Content"),
	}[status]
	if body == nil {
		panic(fmt.Sprintf("the gateway does not pass a %d on", status))
	}
	return func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, status, body) }
}

// CutConnection closes the connection without an answer.
func CutConnection(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

// MicroVMRuntime is the microVM of MicroVMInstanceID behind a fake
// [Gateway]: its refreshes and the Process service of its agent.
type MicroVMRuntime struct {
	gw   *Gateway
	envd http.Handler

	mu sync.Mutex
	// events are what the agent streams for a start; nil events with err
	// set fail the start.
	events []*process.ProcessEvent
	err    error
	// started, when set, is closed once the agent sent the events, and the
	// stream then stays open until the client goes away.
	started chan struct{}
	// onStart, when set, answers a start instead of the Process service.
	onStart http.HandlerFunc
	// unreachable makes connecting for a start or a signal fail.
	unreachable bool
	starts      []*process.StartRequest
	// startTimeouts are the Connect-Timeout-Ms header of each start, as it
	// came over the wire; live counts the starts under way.
	startTimeouts []string
	live          int
	// admission and refresh, when set, answer the refreshes: those before a
	// start and those while one is under way (else 204).
	admission, refresh http.HandlerFunc
	admissions         []Refresh
	refreshes          []Refresh
	clock              *FakeClock
	// procs are the held commands by tag: a signal sent to one ends it.
	procs   map[string]chan process.Signal
	signals []SignalRecord
	// ignore are the signals a held command ignores; signalFailure answers
	// every SendSignal; onSignal, when set, runs first on every SendSignal.
	ignore        map[process.Signal]bool
	signalFailure http.HandlerFunc
	onSignal      func(context.Context, process.Signal)
	// push carries events (or an error that ends the stream) to a held command.
	push chan any
	// done is closed when the test ends: it ends the held commands, so that a
	// failed test does not hang on its open streams.
	done chan struct{}
}

// Refresh is a request to extend the microVM's lifetime.
type Refresh struct {
	Body string
	// At is the time of the runtime's FakeClock, when it has one.
	At time.Time
}

// SignalRecord is a SendSignal the agent got.
type SignalRecord struct {
	Tag    string
	Signal process.Signal
}

// NewMicroVMRuntime puts a microVM behind gw whose commands print "ok\n" and
// exit 0.
func NewMicroVMRuntime(t testing.TB, gw *Gateway) *MicroVMRuntime {
	t.Helper()
	rt := &MicroVMRuntime{gw: gw, events: Run([]byte("ok\n"), nil, 0), procs: map[string]chan process.Signal{},
		ignore: map[process.Signal]bool{}, push: make(chan any, 16), done: make(chan struct{})}
	_, envd := processconnect.NewProcessHandler(fakeProcess{rt: rt})
	rt.envd = http.StripPrefix(gw.Scope()+microVMPath, envd)
	gw.On("POST", MicroVMRefreshes, rt.serveRefresh)
	gw.On("POST", MicroVMStart, rt.serveStart)
	gw.On("POST", MicroVMSendSignal, rt.serveSignal)
	t.Cleanup(func() { close(rt.done) }) // runs before the gateway's own
	return rt
}

// BaseURL is the URL of the microVM's calls.
func (rt *MicroVMRuntime) BaseURL() string {
	return rt.gw.Server.URL + rt.gw.Scope() + microVMPath
}

// Client is the gateway's client; connecting for a start or a signal fails
// once the runtime is [MicroVMRuntime.Unreachable].
func (rt *MicroVMRuntime) Client() *http.Client {
	return &http.Client{Transport: microVMRoute{rt: rt, next: rt.gw.Client().Transport}}
}

type microVMRoute struct {
	rt   *MicroVMRuntime
	next http.RoundTripper
}

func (m microVMRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	m.rt.mu.Lock()
	unreachable := m.rt.unreachable
	m.rt.mu.Unlock()
	if unreachable && strings.Contains(req.URL.Path, "/process.Process/") {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to host")}
	}
	return m.next.RoundTrip(req)
}

// Run is the events of a command that writes stdout and stderr and exits
// with code.
func Run(stdout, stderr []byte, code int32) []*process.ProcessEvent {
	evs := []*process.ProcessEvent{{Event: &process.ProcessEvent_Start{Start: &process.ProcessEvent_StartEvent{Pid: 42}}}}
	if stdout != nil {
		evs = append(evs, &process.ProcessEvent{Event: &process.ProcessEvent_Data{Data: &process.ProcessEvent_DataEvent{
			Output: &process.ProcessEvent_DataEvent_Stdout{Stdout: stdout}}}})
	}
	if stderr != nil {
		evs = append(evs, &process.ProcessEvent{Event: &process.ProcessEvent_Data{Data: &process.ProcessEvent_DataEvent{
			Output: &process.ProcessEvent_DataEvent_Stderr{Stderr: stderr}}}})
	}
	return append(evs, &process.ProcessEvent{Event: &process.ProcessEvent_End{End: &process.ProcessEvent_EndEvent{
		ExitCode: code, Exited: true, Status: fmt.Sprintf("exit status %d", code)}}})
}

// KeepAlive is the event the agent sends while a command is silent.
func KeepAlive() *process.ProcessEvent {
	return &process.ProcessEvent{Event: &process.ProcessEvent_Keepalive{Keepalive: &process.ProcessEvent_KeepAlive{}}}
}

// Stream makes the agent stream evs for every start, or fail it with err.
func (rt *MicroVMRuntime) Stream(evs []*process.ProcessEvent, err error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.events, rt.err = evs, err
}

// OnStart makes h answer the starts in place of the Process service: for a
// refusal of the gateway, or a connection cut before any answer.
func (rt *MicroVMRuntime) OnStart(h http.HandlerFunc) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.onStart = h
}

// Unreachable makes connecting for a start or a signal fail, as when the
// network goes away after the admission.
func (rt *MicroVMRuntime) Unreachable() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.unreachable = true
}

// Hold makes the agent keep the stream open after the events until the
// client goes away; the returned channel is closed when the events are sent.
func (rt *MicroVMRuntime) Hold() <-chan struct{} {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.started = make(chan struct{})
	return rt.started
}

// Starts are the start requests the agent got.
func (rt *MicroVMRuntime) Starts() []*process.StartRequest {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]*process.StartRequest(nil), rt.starts...)
}

// OnAdmission makes h answer the refreshes that come before a start.
func (rt *MicroVMRuntime) OnAdmission(h http.HandlerFunc) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.admission = h
}

// OnRefresh makes h answer the refreshes that come while a start is under way.
func (rt *MicroVMRuntime) OnRefresh(h http.HandlerFunc) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.refresh = h
}

// UseClock stamps every refresh with the time of c.
func (rt *MicroVMRuntime) UseClock(c *FakeClock) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.clock = c
}

// Admissions are the refreshes that came before a start, in order.
func (rt *MicroVMRuntime) Admissions() []Refresh {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]Refresh(nil), rt.admissions...)
}

// Refreshes are the refreshes that came while a start was under way, in order.
func (rt *MicroVMRuntime) Refreshes() []Refresh {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]Refresh(nil), rt.refreshes...)
}

// StartTimeouts are the Connect-Timeout-Ms headers of the starts ("" when absent).
func (rt *MicroVMRuntime) StartTimeouts() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.startTimeouts...)
}

// Signals are the SendSignal calls the agent got, in order.
func (rt *MicroVMRuntime) Signals() []SignalRecord {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]SignalRecord(nil), rt.signals...)
}

// Ignore makes a held command ignore the signals: SendSignal succeeds and
// the command keeps running.
func (rt *MicroVMRuntime) Ignore(sigs ...process.Signal) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, s := range sigs {
		rt.ignore[s] = true
	}
}

// FailSignals makes h answer every SendSignal: no signal reaches a command.
func (rt *MicroVMRuntime) FailSignals(h http.HandlerFunc) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.signalFailure = h
}

// OnSignal makes every SendSignal run f before it is handled, outside the
// runtime's lock: f may block, as an agent that does not answer.
func (rt *MicroVMRuntime) OnSignal(f func(context.Context, process.Signal)) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.onSignal = f
}

// Push makes a held command send ev.
func (rt *MicroVMRuntime) Push(ev *process.ProcessEvent) {
	select {
	case rt.push <- ev:
	case <-rt.done: // the test ended
	}
}

// Break ends a held command's stream with err, as a paused microVM does;
// [http.ErrAbortHandler] cuts the connection instead.
func (rt *MicroVMRuntime) Break(err error) { rt.push <- err }

func (rt *MicroVMRuntime) serveRefresh(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	rec := Refresh{Body: string(b)}
	rt.mu.Lock()
	if rt.clock != nil {
		rec.At = rt.clock.Now()
	}
	h := rt.refresh
	if rt.live == 0 {
		h = rt.admission
		rt.admissions = append(rt.admissions, rec)
	} else {
		rt.refreshes = append(rt.refreshes, rec)
	}
	rt.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *MicroVMRuntime) serveStart(w http.ResponseWriter, r *http.Request) {
	rt.mu.Lock()
	rt.startTimeouts = append(rt.startTimeouts, r.Header.Get("Connect-Timeout-Ms"))
	rt.live++
	h := rt.onStart
	rt.mu.Unlock()
	defer func() {
		rt.mu.Lock()
		rt.live--
		rt.mu.Unlock()
	}()
	if h != nil {
		h(w, r)
		return
	}
	rt.envd.ServeHTTP(w, r)
}

// serveSignal passes the agent's success on and rewrites its refusal as the
// gateway does. The server's own deadline, from the client's timeout header,
// can end a hook that blocks a moment before the client gives up: that is no
// answer, so the client is waited for.
func (rt *MicroVMRuntime) serveSignal(w http.ResponseWriter, r *http.Request) {
	rec := httptest.NewRecorder()
	rt.envd.ServeHTTP(rec, r)
	rt.mu.Lock()
	failure := rt.signalFailure
	rt.mu.Unlock()
	switch {
	case rec.Code == http.StatusGatewayTimeout:
		<-r.Context().Done()
	case failure != nil:
		failure(w, r)
	case rec.Code != http.StatusOK:
		ProxyFailure(rec.Code)(w, r)
	default:
		maps.Copy(w.Header(), rec.Header())
		_, _ = w.Write(rec.Body.Bytes())
	}
}

type fakeProcess struct {
	processconnect.UnimplementedProcessHandler
	rt *MicroVMRuntime
}

func (f fakeProcess) Start(ctx context.Context, req *connect.Request[process.StartRequest], s *connect.ServerStream[process.StartResponse]) error {
	f.rt.mu.Lock()
	f.rt.starts = append(f.rt.starts, req.Msg)
	evs, err, started := f.rt.events, f.rt.err, f.rt.started
	sigs := make(chan process.Signal, 2)
	tag := req.Msg.GetTag()
	if started != nil && tag != "" {
		f.rt.procs[tag] = sigs
	}
	f.rt.mu.Unlock()
	defer func() {
		f.rt.mu.Lock()
		delete(f.rt.procs, tag)
		f.rt.mu.Unlock()
	}()
	for _, ev := range evs {
		if err := s.Send(&process.StartResponse{Event: ev}); err != nil {
			return err
		}
	}
	if started == nil {
		return err
	}
	close(started)
	return f.hold(ctx, s, sigs)
}

// hold runs a held command: it sends what is pushed, and ends on a signal
// it does not ignore or when the client goes away.
func (f fakeProcess) hold(ctx context.Context, s *connect.ServerStream[process.StartResponse], sigs <-chan process.Signal) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.rt.done:
			return connect.NewError(connect.CodeAborted, errors.New("the test ended"))
		case sig := <-sigs:
			status := "signal: terminated"
			if sig == process.Signal_SIGNAL_SIGKILL {
				status = "signal: killed"
			}
			return s.Send(&process.StartResponse{Event: &process.ProcessEvent{Event: &process.ProcessEvent_End{
				End: &process.ProcessEvent_EndEvent{ExitCode: -1, Exited: false, Status: status}}}})
		case p := <-f.rt.push:
			if err, ok := p.(error); ok {
				if errors.Is(err, http.ErrAbortHandler) {
					panic(http.ErrAbortHandler)
				}
				return err
			}
			if err := s.Send(&process.StartResponse{Event: p.(*process.ProcessEvent)}); err != nil {
				return err
			}
		}
	}
}

// SendSignal records the signal and delivers it to the held command of the
// tag: NotFound when none runs, as the agent answers for an ended process.
func (f fakeProcess) SendSignal(ctx context.Context, req *connect.Request[process.SendSignalRequest]) (*connect.Response[process.SendSignalResponse], error) {
	tag := req.Msg.GetProcess().GetTag()
	sig := req.Msg.GetSignal()
	f.rt.mu.Lock()
	hook := f.rt.onSignal
	f.rt.mu.Unlock()
	if hook != nil {
		hook(ctx, sig)
	}
	f.rt.mu.Lock()
	defer f.rt.mu.Unlock()
	f.rt.signals = append(f.rt.signals, SignalRecord{Tag: tag, Signal: sig})
	if err := ctx.Err(); err != nil {
		// A hook that waited for the call to end gave no answer; serveSignal
		// waits for the client then.
		return nil, connect.NewError(connect.CodeDeadlineExceeded, err)
	}
	if f.rt.signalFailure != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("the gateway answers"))
	}
	ch, ok := f.rt.procs[tag]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("process with tag %s not found", tag))
	}
	if !f.rt.ignore[sig] {
		select {
		case ch <- sig:
		default:
		}
	}
	return connect.NewResponse(&process.SendSignalResponse{}), nil
}
