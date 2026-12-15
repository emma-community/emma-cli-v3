package testutil

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	"github.com/emma-community/emma-cli-v3/internal/sandbox/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/sandbox/envd/process/processconnect"
)

// Values of the fake sandbox runtime.
const (
	SandboxDomain      = "sandbox.test"
	SandboxAPIKey      = "sandbox-key-123"
	SandboxID          = "isb7x2k9q0abc"
	SandboxAccessToken = "envd-token-456" //nolint:gosec // the fake runtime's fake token
)

// SandboxRuntime is a fake sandbox runtime: its API (api.{domain}) and the
// agent of its sandbox ({port}-{id}.{domain}) on one server, told apart by
// the Host header.
type SandboxRuntime struct {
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
	// unreachable makes connecting to the agent fail.
	unreachable bool
	starts      []*process.StartRequest
	hosts       []string
	keys        []string
	tokens      []string
}

// NewSandboxRuntime starts a fake runtime whose sandbox SandboxID prints
// "ok\n" and exits 0; closed when t ends.
func NewSandboxRuntime(t testing.TB) *SandboxRuntime {
	t.Helper()
	rt := &SandboxRuntime{events: Run([]byte("ok\n"), nil, 0)}
	envdPath, envd := processconnect.NewProcessHandler(fakeProcess{rt: rt})
	mux := http.NewServeMux()
	mux.Handle(envdPath, envd)
	mux.HandleFunc("POST /v2/sandboxes/{id}/connect", rt.serveConnect)
	rt.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt.mu.Lock()
		rt.hosts = append(rt.hosts, r.Host)
		rt.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(rt.Server.Close)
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

// OnConnect makes h answer the connect calls.
func (rt *SandboxRuntime) OnConnect(h http.HandlerFunc) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.connect = h
}

// Stream makes the agent stream evs for every start, or fail it with err.
func (rt *SandboxRuntime) Stream(evs []*process.ProcessEvent, err error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.events, rt.err = evs, err
}

// Unreachable makes connecting to the agent fail, as when its host does not
// answer.
func (rt *SandboxRuntime) Unreachable() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.unreachable = true
}

// Hold makes the agent keep the stream open after the events until the
// client goes away; the returned channel is closed when the events are sent.
func (rt *SandboxRuntime) Hold() <-chan struct{} {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.started = make(chan struct{})
	return rt.started
}

// Starts are the start requests the agent got.
func (rt *SandboxRuntime) Starts() []*process.StartRequest {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]*process.StartRequest(nil), rt.starts...)
}

// Hosts are the Host headers of every request, in order.
func (rt *SandboxRuntime) Hosts() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.hosts...)
}

// Keys are the X-API-Key headers of the connect calls; Tokens the
// X-Access-Token headers of the starts.
func (rt *SandboxRuntime) Keys() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.keys...)
}

// Tokens are the X-Access-Token headers of the starts.
func (rt *SandboxRuntime) Tokens() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.tokens...)
}

func (rt *SandboxRuntime) serveConnect(w http.ResponseWriter, r *http.Request) {
	rt.mu.Lock()
	rt.keys = append(rt.keys, r.Header.Get("X-API-Key"))
	h := rt.connect
	rt.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}
	if r.Header.Get("X-API-Key") != SandboxAPIKey {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": 401, "message": "Invalid API key"})
		return
	}
	if r.PathValue("id") != SandboxID {
		writeJSON(w, http.StatusNotFound, map[string]any{"code": 404, "message": "sandbox \"" + r.PathValue("id") + "\" doesn't exist"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sandboxID": SandboxID, "templateID": "base", "clientID": "00000000", "envdVersion": "0.2.0",
		"envdAccessToken": SandboxAccessToken,
	})
}

type fakeProcess struct {
	processconnect.UnimplementedProcessHandler
	rt *SandboxRuntime
}

func (f fakeProcess) Start(ctx context.Context, req *connect.Request[process.StartRequest], s *connect.ServerStream[process.StartResponse]) error {
	f.rt.mu.Lock()
	f.rt.starts = append(f.rt.starts, req.Msg)
	f.rt.tokens = append(f.rt.tokens, req.Header().Get("X-Access-Token"))
	evs, err, started := f.rt.events, f.rt.err, f.rt.started
	f.rt.mu.Unlock()
	if req.Header().Get("X-Access-Token") != SandboxAccessToken {
		return connect.NewError(connect.CodeUnauthenticated, nil)
	}
	for _, ev := range evs {
		if err := s.Send(&process.StartResponse{Event: ev}); err != nil {
			return err
		}
	}
	if started != nil {
		close(started)
		<-ctx.Done()
	}
	return err
}

// Client returns an HTTP client that sends requests for the runtime's
// domain to the runtime, keeping their Host, and every other request to gw.
func (rt *SandboxRuntime) Client(gw *Gateway) *http.Client {
	return &http.Client{Transport: sandboxRoute{rt: rt, gw: gw.Client().Transport}}
}

type sandboxRoute struct {
	rt *SandboxRuntime
	gw http.RoundTripper
}

func (s sandboxRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(req.URL.Hostname(), "."+SandboxDomain) {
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
