package testutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process/processconnect"
)

// envdPort is the port of the agent in every microVM.
const envdPort = 49983

// Values of the fake microVM runtime.
const (
	MicroVMDomain      = "microvm.test"
	MicroVMAPIKey      = "microvm-key-123" //nolint:gosec // the fake runtime's fake key
	MicroVMID          = "isb7x2k9q0abc"
	MicroVMAccessToken = "envd-token-456" //nolint:gosec // the fake runtime's fake token
)

// MicroVMRuntime is a fake microVM runtime: its API (api.{domain}) and the
// agent of its microVM ({port}-{id}.{domain}) on one server, told apart by
// the Host header.
type MicroVMRuntime struct {
	Server *httptest.Server

	mu sync.Mutex
	// connect, when set, answers POST /v2/sandboxes/{id}/connect.
	connect http.HandlerFunc
	// events are what the agent streams for a start; nil events with err
	// set fail the start.
	events []*process.ProcessEvent
	err    error
	// started, when set, is closed once the agent sent the events, and the
	// stream then stays open until the client goes away.
	started chan struct{}
	// agent, when set, answers every request to the agent's host instead of
	// the Process service: a proxy in front of it, or a connection cut.
	agent http.HandlerFunc
	// unreachable makes connecting to the agent fail.
	unreachable bool
	starts      []*process.StartRequest
	hosts       []string
	keys        []string
	tokens      []string
	// connectBodies are the bodies of the connect calls; startTimeouts the
	// Connect-Timeout-Ms header of each start, as it came over the wire.
	connectBodies []string
	startTimeouts []string
	// refresh, when set, answers POST /sandboxes/{id}/refreshes (else 204).
	refresh   http.HandlerFunc
	refreshes []Refresh
	clock     *FakeClock
	// procs are the held commands by tag: a signal sent to one ends it.
	procs   map[string]chan process.Signal
	signals []SignalRecord
	// ignore are the signals a held command ignores; signalErr fails every
	// SendSignal; onSignal, when set, runs first on every SendSignal.
	ignore    map[process.Signal]bool
	signalErr error
	onSignal  func(context.Context, process.Signal)
	// push carries events (or an error that ends the stream) to a held command.
	push chan any
	// done is closed when the test ends: it ends the held commands, so that a
	// failed test does not hang on its open streams.
	done chan struct{}
}

// Refresh is a request to extend the microVM's lifetime.
type Refresh struct {
	// Duration is the "duration" of the body, in seconds; -1 when unreadable.
	Duration int
	Key      string
	// At is the time of the runtime's FakeClock, when it has one.
	At time.Time
}

// SignalRecord is a SendSignal the agent got.
type SignalRecord struct {
	Tag    string
	Signal process.Signal
}

// NewMicroVMRuntime starts a fake runtime whose microVM MicroVMID prints
// "ok\n" and exits 0; closed when t ends.
func NewMicroVMRuntime(t testing.TB) *MicroVMRuntime {
	t.Helper()
	rt := &MicroVMRuntime{events: Run([]byte("ok\n"), nil, 0), procs: map[string]chan process.Signal{},
		ignore: map[process.Signal]bool{}, push: make(chan any, 16), done: make(chan struct{})}
	envdPath, envd := processconnect.NewProcessHandler(fakeProcess{rt: rt})
	mux := http.NewServeMux()
	mux.Handle(envdPath, envd)
	mux.HandleFunc("POST /v2/sandboxes/{id}/connect", rt.serveConnect)
	mux.HandleFunc("POST /sandboxes/{id}/refreshes", rt.serveRefresh)
	rt.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt.mu.Lock()
		rt.hosts = append(rt.hosts, r.Host)
		if r.URL.Path == processconnect.ProcessStartProcedure {
			rt.startTimeouts = append(rt.startTimeouts, r.Header.Get("Connect-Timeout-Ms"))
		}
		agent := rt.agent
		rt.mu.Unlock()
		if agent != nil && strings.HasPrefix(r.Host, fmt.Sprintf("%d-", envdPort)) {
			agent(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(rt.Server.Close)
	t.Cleanup(func() { close(rt.done) }) // runs first
	return rt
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

// OnConnect makes h answer the connect calls.
func (rt *MicroVMRuntime) OnConnect(h http.HandlerFunc) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.connect = h
}

// Stream makes the agent stream evs for every start, or fail it with err.
func (rt *MicroVMRuntime) Stream(evs []*process.ProcessEvent, err error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.events, rt.err = evs, err
}

// OnAgent makes h answer every request to the agent's host, in place of the
// Process service: for what a real agent never sends, such as a proxy's plain
// HTTP status or a connection cut before any answer.
func (rt *MicroVMRuntime) OnAgent(h http.HandlerFunc) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.agent = h
}

// Unreachable makes connecting to the agent fail, as when its host does not
// answer.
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

// Hosts are the Host headers of every request, in order.
func (rt *MicroVMRuntime) Hosts() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.hosts...)
}

// Keys are the X-API-Key headers of the connect calls; Tokens the
// X-Access-Token headers of the starts.
func (rt *MicroVMRuntime) Keys() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.keys...)
}

// Tokens are the X-Access-Token headers of the starts.
func (rt *MicroVMRuntime) Tokens() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.tokens...)
}

// OnRefresh makes h answer the refresh calls.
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

// Refreshes are the refresh calls, in order.
func (rt *MicroVMRuntime) Refreshes() []Refresh {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]Refresh(nil), rt.refreshes...)
}

// ConnectBodies are the bodies of the connect calls, in order.
func (rt *MicroVMRuntime) ConnectBodies() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.connectBodies...)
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

// FailSignals makes every SendSignal fail with err.
func (rt *MicroVMRuntime) FailSignals(err error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.signalErr = err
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

// Break ends a held command's stream with err, as a paused microVM does.
func (rt *MicroVMRuntime) Break(err error) { rt.push <- err }

func (rt *MicroVMRuntime) serveRefresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Duration *int `json:"duration"`
	}
	b, _ := io.ReadAll(r.Body)
	rec := Refresh{Duration: -1, Key: r.Header.Get("X-API-Key")}
	if json.Unmarshal(b, &body) == nil && body.Duration != nil {
		rec.Duration = *body.Duration
	}
	rt.mu.Lock()
	if rt.clock != nil {
		rec.At = rt.clock.Now()
	}
	rt.refreshes = append(rt.refreshes, rec)
	h := rt.refresh
	rt.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *MicroVMRuntime) serveConnect(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(b))
	rt.mu.Lock()
	rt.keys = append(rt.keys, r.Header.Get("X-API-Key"))
	rt.connectBodies = append(rt.connectBodies, string(b))
	h := rt.connect
	rt.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}
	if r.Header.Get("X-API-Key") != MicroVMAPIKey {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": 401, "message": "Invalid API key"})
		return
	}
	if r.PathValue("id") != MicroVMID {
		writeJSON(w, http.StatusNotFound, map[string]any{"code": 404, "message": "microVM \"" + r.PathValue("id") + "\" doesn't exist"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		// The runtime's api.Sandbox keys: the runtime still says sandboxID.
		"sandboxID": MicroVMID, "templateID": "base", "clientID": "00000000", "envdVersion": "0.2.0",
		"envdAccessToken": MicroVMAccessToken, "domain": MicroVMDomain,
	})
}

type fakeProcess struct {
	processconnect.UnimplementedProcessHandler
	rt *MicroVMRuntime
}

func (f fakeProcess) Start(ctx context.Context, req *connect.Request[process.StartRequest], s *connect.ServerStream[process.StartResponse]) error {
	f.rt.mu.Lock()
	f.rt.starts = append(f.rt.starts, req.Msg)
	f.rt.tokens = append(f.rt.tokens, req.Header().Get("X-Access-Token"))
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
	if req.Header().Get("X-Access-Token") != MicroVMAccessToken {
		return connect.NewError(connect.CodeUnauthenticated, nil)
	}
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
		// A hook that waited for the call to end gave no answer: the
		// server's own deadline, from the client's timeout header, can end
		// it a moment before the client gives up, and must not answer then.
		return nil, connect.NewError(connect.CodeDeadlineExceeded, err)
	}
	if f.rt.signalErr != nil {
		return nil, f.rt.signalErr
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

// Client returns an HTTP client that sends requests for the runtime's
// domain to the runtime, keeping their Host, and every other request to gw.
func (rt *MicroVMRuntime) Client(gw *Gateway) *http.Client {
	return &http.Client{Transport: microVMRoute{rt: rt, gw: gw.Client().Transport}}
}

type microVMRoute struct {
	rt *MicroVMRuntime
	gw http.RoundTripper
}

func (s microVMRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(req.URL.Hostname(), "."+MicroVMDomain) {
		return s.gw.RoundTrip(req)
	}
	s.rt.mu.Lock()
	unreachable := s.rt.unreachable
	s.rt.mu.Unlock()
	if unreachable && !strings.HasPrefix(req.URL.Hostname(), "api.") {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to host")}
	}
	u, err := url.Parse(s.rt.Server.URL)
	if err != nil {
		return nil, err
	}
	out := req.Clone(req.Context())
	out.Host = req.URL.Host
	out.URL.Scheme, out.URL.Host = u.Scheme, u.Host
	return s.rt.Server.Client().Transport.RoundTrip(out)
}
