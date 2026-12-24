package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"
	"go.yaml.in/yaml/v3"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/microvm"
	"github.com/emma-community/emma-cli-v3/internal/microvm/envd/process"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// The lease of the microVM fixture (timeoutSeconds 120) and its refresh cadence.
const fixtureCadence = 60 * time.Second

// fixtureRetry is the retry interval of a failed refresh for that lease: a
// refresh arms a give-up timer of it, and a failure a retry timer of it.
const fixtureRetry = 15 * time.Second

// clockedHarness is microVMHarness with a fake clock for the lease and kill
// timers, and a command that sends "working" and runs until signalled.
func clockedHarness(t *testing.T) (*harness, *testutil.Gateway, *testutil.MicroVMRuntime, *testutil.FakeClock) {
	t.Helper()
	h, gw, rt := microVMHarness(t)
	fc := testutil.NewFakeClock()
	rt.UseClock(fc)
	h.configure = func(a *App) { a.timers = fc }
	rt.Stream(testutil.Run([]byte("working"), nil, 0)[:2], nil)
	rt.Hold()
	return h, gw, rt, fc
}

// runAsync runs the CLI in the background.
func runAsync(h *harness, args ...string) <-chan result {
	ch := make(chan result, 1)
	go func() { ch <- h.run(args...) }()
	return ch
}

func awaitRun(t *testing.T, ch <-chan result) result {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("the CLI did not return")
		return result{}
	}
}

// awaitStart waits until the command runs in the agent: the --timeout timer
// is armed before it starts.
func awaitStart(t *testing.T, rt *testutil.MicroVMRuntime) {
	t.Helper()
	waitFor(t, func() bool { return len(rt.Starts()) == 1 }, "the start")
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("waited 5 s for " + what)
		}
		time.Sleep(time.Millisecond)
	}
}

func endEvent(code int32, exited bool, status string) *process.ProcessEvent {
	return &process.ProcessEvent{Event: &process.ProcessEvent_End{End: &process.ProcessEvent_EndEvent{ExitCode: code, Exited: exited, Status: status}}}
}

func withAttribute(key string, v any) *emma.Instance {
	return &emma.Instance{Attributes: &[]broker.ProductAttributeValue{{AttributeKey: key, Value: v}}}
}

// The lease is the instance's timeoutSeconds when it is a positive number,
// else the runtime's default (0).
func TestLeaseOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   *emma.Instance
		want time.Duration
	}{
		{"JSON number", withAttribute("timeoutSeconds", float64(120)), 120 * time.Second},
		{"int", withAttribute("timeoutSeconds", 600), 600 * time.Second},
		{"numeric string", withAttribute("timeoutSeconds", "90"), 90 * time.Second},
		{"zero", withAttribute("timeoutSeconds", float64(0)), 0},
		{"negative", withAttribute("timeoutSeconds", float64(-5)), 0},
		{"fraction", withAttribute("timeoutSeconds", 1.5), 0},
		{"not a number", withAttribute("timeoutSeconds", "soon"), 0},
		{"null", withAttribute("timeoutSeconds", nil), 0},
		{"absent", withAttribute("name", "x"), 0},
		{"no attributes", &emma.Instance{}, 0},
	} {
		if got := leaseOf(tc.in); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// The refreshes follow the instance's lifetime, or the runtime's default:
// one every half of it.
func TestMicroVMExec_LeaseFromTheInstance(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(testutil.Fixture("instance-microvm.json"), &doc); err != nil {
		t.Fatal(err)
	}
	inst := doc["instance"].(map[string]any)
	inst["attributes"] = inst["attributes"].([]any)[:2]
	without, _ := json.Marshal(doc)
	for _, tc := range []struct {
		name, instance string
		cadence        time.Duration
	}{
		{"timeoutSeconds 120", "instance-microvm.json", fixtureCadence},
		{"no timeoutSeconds", string(without), 150 * time.Second},
	} {
		h, gw, rt, fc := clockedHarness(t)
		gw.On("GET", "{scope}/product-instances/"+microVMInstance, testutil.Reply(http.StatusOK, tc.instance))
		ch := runAsync(h, "microvm", "exec", microVMInstance, "--", "id")
		fc.AwaitTimer(t, tc.cadence)
		fc.Advance(tc.cadence)
		waitFor(t, func() bool { return len(rt.Refreshes()) == 1 }, "the refresh")
		rt.Push(endEvent(0, true, "exit status 0"))
		if r := awaitRun(t, ch); r.code != 0 || r.err != "" {
			t.Errorf("%s: code %d: %s", tc.name, r.code, r.err)
		}
		if a := rt.Admissions(); len(a) != 1 || a[0].Body != "" || rt.Refreshes()[0].Body != "" {
			t.Errorf("%s: admissions %v, refreshes %v", tc.name, a, rt.Refreshes())
		}
	}
}

// A refused refresh is a warning on stderr; the command runs on.
func TestMicroVMExec_RefreshWarning(t *testing.T) {
	h, _, rt, fc := clockedHarness(t)
	rt.OnRefresh(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--", "make")
	fc.AwaitTimer(t, fixtureCadence)
	fc.Advance(fixtureCadence)
	fc.AwaitCreated(t, fixtureRetry, 2) // the answer was taken
	rt.Push(endEvent(0, true, "exit status 0"))
	r := awaitRun(t, ch)
	if r.code != 0 || !strings.Contains(r.err, "Warning: the runtime refused to extend the microVM lifetime") || !strings.Contains(r.err, "429") {
		t.Errorf("code %d, stderr %q", r.code, r.err)
	}
	if len(rt.Signals()) != 0 {
		t.Errorf("signals %v", rt.Signals())
	}
}

// Under -o json the warnings go into the document: stderr holds nothing but
// an error document.
func TestMicroVMExec_RefreshWarningInTheDocument(t *testing.T) {
	h, _, rt, fc := clockedHarness(t)
	rt.OnRefresh(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", "json", "--", "make")
	fc.AwaitTimer(t, fixtureCadence)
	fc.Advance(fixtureCadence)
	fc.AwaitCreated(t, fixtureRetry, 2) // the answer was taken
	rt.Push(endEvent(0, true, "exit status 0"))
	r := awaitRun(t, ch)
	if r.code != 0 || r.err != "" {
		t.Fatalf("code %d, stderr %q", r.code, r.err)
	}
	w, _ := decode(t, r.out)["warnings"].([]any)
	if len(w) != 1 || !strings.Contains(w[0].(string), "refused to extend the microVM lifetime") || !strings.Contains(w[0].(string), "429") {
		t.Errorf("warnings %v", w)
	}
}

// Under -o json and -o yaml the warnings go into the error document too:
// the one document on stderr carries them in details.warnings.
func TestMicroVMExec_WarningsInTheErrorDocument(t *testing.T) {
	refused := func(answers ...int) http.HandlerFunc {
		ch := make(chan int, len(answers))
		for _, a := range answers {
			ch <- a
		}
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(<-ch) }
	}
	for _, tc := range []struct {
		name string
		args []string
		// run drives the command from its start to its end.
		run  func(t *testing.T, rt *testutil.MicroVMRuntime, fc *testutil.FakeClock)
		want string
		// warnings are the statuses the warnings name, in order.
		warnings []string
	}{
		{"unkilled", []string{"--timeout", "76s"}, func(t *testing.T, rt *testutil.MicroVMRuntime, fc *testutil.FakeClock) {
			rt.OnRefresh(refused(http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusInternalServerError))
			rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
			fc.AwaitTimer(t, fixtureCadence)
			fc.Advance(fixtureCadence)
			fc.AwaitCreated(t, fixtureRetry, 2) // the refusal was taken
			fc.Advance(fixtureRetry)
			fc.AwaitCreated(t, fixtureRetry, 4) // the second one too
			fc.Advance(time.Second)             // --timeout
			for _, d := range []time.Duration{microvm.KillGrace, microvm.KillConfirm} {
				fc.AwaitTimer(t, d)
				fc.Advance(d)
			}
		}, "--timeout ran out", []string{"429", "500"}},
		{"stream broke, lease granted again", nil, func(t *testing.T, rt *testutil.MicroVMRuntime, fc *testutil.FakeClock) {
			rt.OnRefresh(refused(http.StatusTooManyRequests, http.StatusNoContent))
			fc.AwaitTimer(t, fixtureCadence)
			fc.Advance(fixtureCadence)
			fc.AwaitCreated(t, fixtureRetry, 2)
			fc.Advance(fixtureRetry)
			fc.AwaitCreated(t, fixtureCadence, 2) // the grant was taken
			rt.Break(connect.NewError(connect.CodeUnavailable, errors.New("connection reset")))
		}, hintMaybePaused, []string{"429"}},
	} {
		for _, format := range []string{"json", "yaml"} {
			t.Run(tc.name+" "+format, func(t *testing.T) {
				h, _, rt, fc := clockedHarness(t)
				args := append([]string{"microvm", "exec", microVMInstance, "-o", format}, tc.args...)
				ch := runAsync(h, append(args, "--", "make")...)
				awaitStart(t, rt)
				tc.run(t, rt, fc)
				r := awaitRun(t, ch)
				var doc map[string]any
				if err := yaml.Unmarshal([]byte(r.err), &doc); err != nil { // JSON is YAML
					t.Fatalf("stderr %q: %v", r.err, err)
				}
				d, _ := doc["details"].(map[string]any)
				w, _ := d["warnings"].([]any)
				if r.code != exitcode.Unknown || doc["code"] != "OUTCOME_UNKNOWN" || !strings.Contains(doc["error"].(string), tc.want) {
					t.Errorf("code %d, document %v", r.code, doc)
				}
				if len(w) != len(tc.warnings) {
					t.Fatalf("warnings %v in %v", w, doc)
				}
				for i, status := range tc.warnings {
					if s, _ := w[i].(string); !strings.Contains(s, "refused to extend the microVM lifetime") || !strings.Contains(s, status) {
						t.Errorf("warning %d %q: want %s", i, s, status)
					}
				}
			})
		}
	}
}

// Warnings collected during the run stay in the error document when the
// final -o json or -o yaml document cannot be written: details.warnings
// beside the confirmed outcome or the write error alone.
func TestMicroVMExec_WarningsOnRenderFailure(t *testing.T) {
	refused := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }
	checkWarnings := func(t *testing.T, details map[string]any) {
		t.Helper()
		w, _ := details["warnings"].([]any)
		if len(w) != 1 {
			t.Fatalf("warnings %v in details %v: want the one refused refresh", w, details)
		}
		if s, _ := w[0].(string); !strings.Contains(s, "refused to extend the microVM lifetime") || !strings.Contains(s, "429") {
			t.Errorf("warning %q: want the 429 refusal", w[0])
		}
	}
	for _, format := range []string{"json", "yaml"} {
		t.Run("success "+format, func(t *testing.T) {
			h, _, rt, fc := clockedHarness(t)
			clock := h.configure
			h.configure = func(a *App) {
				clock(a)
				a.IO.Out = failingWriter{syscall.ENOSPC}
			}
			rt.OnRefresh(refused)
			ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", format, "--", "make")
			awaitStart(t, rt)
			fc.AwaitTimer(t, fixtureCadence)
			fc.Advance(fixtureCadence)
			fc.AwaitCreated(t, fixtureRetry, 2) // the refusal was taken
			rt.Push(endEvent(0, true, "exit status 0"))
			r := awaitRun(t, ch)
			doc := decodeDocument(t, r.err)
			d, _ := doc["details"].(map[string]any)
			msg, _ := doc["error"].(string)
			if r.code != exitcode.Usage || doc["code"] != "USAGE" || !strings.Contains(msg, "no space left on device") {
				t.Errorf("code %d, document %v", r.code, doc)
			}
			checkWarnings(t, d)
		})
		t.Run("timeout kill "+format, func(t *testing.T) {
			h, _, rt, fc := clockedHarness(t)
			clock := h.configure
			h.configure = func(a *App) {
				clock(a)
				a.IO.Out = failingWriter{syscall.ENOSPC}
			}
			rt.OnRefresh(refused)
			ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", format, "--timeout", "61s", "--", "make")
			awaitStart(t, rt)
			fc.AwaitTimer(t, fixtureCadence)
			fc.Advance(fixtureCadence)
			fc.AwaitCreated(t, fixtureRetry, 2) // the refusal was taken
			fc.Advance(time.Second)             // --timeout
			r := awaitRun(t, ch)
			doc := decodeDocument(t, r.err)
			d, _ := doc["details"].(map[string]any)
			msg, _ := doc["error"].(string)
			if r.code != exitcode.Timeout || doc["code"] != "TIMEOUT" || d["killed"] != true || d["status"] != "signal: terminated" ||
				!strings.Contains(msg, "--timeout 1m1s") || !strings.Contains(msg, "no space left on device") {
				t.Errorf("code %d, document %v", r.code, doc)
			}
			checkWarnings(t, d)
		})
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// failOnceWriter fails its first write with err, recording what was passed to
// it, and sends every later write to the real stdout behind it. The harness's
// stdout buffer stays in the path, so anything else the CLI writes to stdout
// lands there and is read back in the test result.
type failOnceWriter struct {
	w       io.Writer
	err     error
	failed  bool
	attempt []byte
}

func (w *failOnceWriter) Write(p []byte) (int, error) {
	if !w.failed {
		w.failed = true
		w.attempt = append([]byte(nil), p...)
		return 0, w.err
	}
	return w.w.Write(p)
}

// decodeDocument decodes an error document of any output format; JSON is
// YAML.
func decodeDocument(t *testing.T, s string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil {
		t.Fatalf("not a document: %v\n%s", err, s)
	}
	return doc
}

// Output the CLI cannot write ends the command: exit 5 OUTCOME_UNKNOWN naming
// the write error. A broken pipe (the reader gone, with SIGPIPE ignored) keeps
// its plain error: exit 1, nothing signalled.
func TestMicroVMExec_WriteErrorKills(t *testing.T) {
	for _, tc := range []struct {
		err     error
		code    int
		signals int
		msg     string
	}{
		{syscall.ENOSPC, exitcode.Unknown, 1, "could not write the command's output (no space left on device); the command was terminated"},
		{syscall.EPIPE, 1, 0, "broken pipe"}, // a plain error: exit 1
	} {
		h, _, rt, _ := clockedHarness(t)
		clock := h.configure
		h.configure = func(a *App) {
			clock(a)
			a.IO.Out = failingWriter{tc.err}
		}
		r := awaitRun(t, runAsync(h, "microvm", "exec", microVMInstance, "--", "make"))
		if r.code != tc.code || !strings.Contains(r.err, tc.msg) {
			t.Errorf("%v: code %d, stderr %q", tc.err, r.code, r.err)
		}
		if s := rt.Signals(); len(s) != tc.signals {
			t.Errorf("%v: signals %v", tc.err, s)
		}
	}
	h, _, _, _ := clockedHarness(t)
	clock := h.configure
	h.configure = func(a *App) {
		clock(a)
		a.IO.Out = failingWriter{syscall.ENOSPC}
	}
	r := awaitRun(t, runAsync(h, "microvm", "exec", microVMInstance, "-o", "name", "--", "make"))
	if r.code != exitcode.Unknown {
		t.Errorf("-o name: code %d, stderr %q", r.code, r.err)
	}
}

// cutWriter writes until cut, then fails with err.
type cutWriter struct {
	err    error
	writes *atomic.Int32
	cut    *atomic.Bool
}

func (w cutWriter) Write(p []byte) (int, error) {
	w.writes.Add(1)
	if w.cut.Load() {
		return 0, w.err
	}
	return len(p), nil
}

// A write error while a --timeout kill runs keeps exit 4, and stderr says
// the output was cut short.
func TestMicroVMExec_WriteErrorDuringATimeout(t *testing.T) {
	h, _, rt, fc := clockedHarness(t)
	var writes atomic.Int32
	var cut atomic.Bool
	clock := h.configure
	h.configure = func(a *App) {
		clock(a)
		a.IO.Out = cutWriter{syscall.ENOSPC, &writes, &cut}
	}
	rt.Ignore(process.Signal_SIGNAL_SIGTERM)
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--timeout", "2s", "--", "make")
	fc.AwaitTimer(t, 2*time.Second)
	waitFor(t, func() bool { return writes.Load() == 1 }, "the first output")
	cut.Store(true)
	fc.Advance(2 * time.Second)
	waitFor(t, func() bool { return len(rt.Signals()) == 1 }, "the SIGTERM")
	rt.Push(testutil.Run([]byte("cleaning up"), nil, 0)[1])
	waitFor(t, func() bool { return writes.Load() == 2 }, "the failed write")
	rt.Push(&process.ProcessEvent{Event: &process.ProcessEvent_End{End: &process.ProcessEvent_EndEvent{ExitCode: 143, Exited: true, Status: "exit status 143"}}})
	r := awaitRun(t, ch)
	if r.code != exitcode.Timeout || !strings.Contains(r.err, "Warning: could not write the command's output (no space left on device); the output is cut short") {
		t.Errorf("code %d, stderr %q", r.code, r.err)
	}
}

// A write failure of the final JSON/YAML document keeps the confirmed
// timeout: exit 4 TIMEOUT with details.killed; the write error is added to
// the message. No result document reaches stdout.
func TestMicroVMExec_RenderErrorDuringATimeout(t *testing.T) {
	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			h, _, rt, fc := clockedHarness(t)
			var out *failOnceWriter
			clock := h.configure
			h.configure = func(a *App) {
				clock(a)
				out = &failOnceWriter{w: a.IO.Out, err: syscall.ENOSPC}
				a.IO.Out = out
			}
			ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", format, "--timeout", "2s", "--", "make")
			fc.AwaitTimer(t, 2*time.Second)
			awaitStart(t, rt)
			fc.Advance(2 * time.Second)
			r := awaitRun(t, ch)
			if r.code != exitcode.Timeout {
				t.Fatalf("code %d: %s", r.code, r.err)
			}
			if r.out != "" {
				t.Errorf("stdout %q: want no result document", r.out)
			}
			if !out.failed || !strings.Contains(string(out.attempt), "instanceId") {
				t.Errorf("failed write %q: want the result document", out.attempt)
			}
			doc := decodeDocument(t, r.err)
			d, _ := doc["details"].(map[string]any)
			msg, _ := doc["error"].(string)
			if doc["code"] != "TIMEOUT" || d["killed"] != true || d["status"] != "signal: terminated" ||
				!strings.Contains(msg, "--timeout 2s") || !strings.Contains(msg, "no space left on device") {
				t.Errorf("stderr %v", doc)
			}
		})
	}
}

// A write failure of the final JSON/YAML document keeps the confirmed
// interrupt: exit 130/143 INTERRUPTED with details.killed; the write error is
// added to the message.
func TestMicroVMExec_RenderErrorDuringAnInterrupt(t *testing.T) {
	for _, tc := range []struct {
		name string
		sig  os.Signal
		code int
	}{
		{"SIGINT", os.Interrupt, exitcode.InterruptedSIGINT},
		{"SIGTERM", syscall.SIGTERM, exitcode.InterruptedSIGTERM},
	} {
		for _, format := range []string{"json", "yaml"} {
			t.Run(tc.name+" "+format, func(t *testing.T) {
				h, _, rt, fc := clockedHarness(t)
				clock := h.configure
				h.configure = func(a *App) {
					clock(a)
					a.IO.Out = failingWriter{syscall.ENOSPC}
				}
				ctx, cancel := context.WithCancelCause(context.Background())
				h.ctx = ctx
				ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", format, "--", "make")
				fc.AwaitTimer(t, fixtureCadence)
				cancel(&signalCause{sig: tc.sig})
				r := awaitRun(t, ch)
				if r.code != tc.code {
					t.Fatalf("code %d: %s", r.code, r.err)
				}
				doc := decodeDocument(t, r.err)
				d, _ := doc["details"].(map[string]any)
				msg, _ := doc["error"].(string)
				if doc["code"] != "INTERRUPTED" || d["killed"] != true ||
					!strings.Contains(msg, "terminated in the microVM") || !strings.Contains(msg, "no space left on device") {
					t.Errorf("stderr %v", doc)
				}
				if got := rt.Signals(); len(got) != 1 || got[0].Signal != process.Signal_SIGNAL_SIGTERM || got[0].Tag != rt.Starts()[0].GetTag() {
					t.Errorf("signals %v", got)
				}
			})
		}
	}
}

// Without a confirmed kill, a final document write failure is the error:
// exit 1 (USAGE) for a command that succeeded, exit 7 COMMAND_FAILED for one
// that failed, keeping its details.
func TestMicroVMExec_RenderErrorWithoutAKill(t *testing.T) {
	for _, tc := range []struct {
		name         string
		exit         int32
		code         int
		wantCode     string
		wantMsg      string
		wantExitCode bool
	}{
		{"success", 0, exitcode.Usage, "USAGE", "", false},
		{"command failed", 3, exitcode.CommandFailed, "COMMAND_FAILED", "the command exited with code 3", true},
	} {
		for _, format := range []string{"json", "yaml"} {
			t.Run(tc.name+" "+format, func(t *testing.T) {
				h, _, rt := microVMHarness(t)
				rt.Stream(testutil.Run([]byte("ok"), nil, tc.exit), nil)
				h.configure = func(a *App) { a.IO.Out = failingWriter{syscall.ENOSPC} }
				r := h.run("microvm", "exec", microVMInstance, "-o", format, "--", "make")
				if r.code != tc.code {
					t.Fatalf("code %d: %s", r.code, r.err)
				}
				doc := decodeDocument(t, r.err)
				msg, _ := doc["error"].(string)
				if doc["code"] != tc.wantCode || !strings.Contains(msg, "no space left on device") ||
					(tc.wantMsg != "" && !strings.Contains(msg, tc.wantMsg)) {
					t.Errorf("stderr %v", doc)
				}
				if tc.wantExitCode {
					d, _ := doc["details"].(map[string]any)
					got, ok := d["exitCode"].(int)
					if !ok || got != int(tc.exit) || d["status"] != "exit status 3" {
						t.Errorf("details %v", doc)
					}
				}
			})
		}
	}
}

// A stream that breaks after a refused refresh names the refusal; any other
// break says the microVM may have paused.
func TestMicroVMExec_PausedMidRunHint(t *testing.T) {
	h, _, rt, fc := clockedHarness(t)
	rt.OnRefresh(testutil.PausedOrTimeUp)
	ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", "json", "--", "make")
	fc.AwaitTimer(t, fixtureCadence)
	fc.Advance(fixtureCadence)
	fc.AwaitCreated(t, fixtureRetry, 2) // the refusal was taken
	rt.Break(connect.NewError(connect.CodeUnavailable, errors.New("paused")))
	r := awaitRun(t, ch)
	// The refusal's own code does not replace OUTCOME_UNKNOWN.
	if e := decode(t, r.err); r.code != exitcode.Unknown || e["code"] != exitcode.CodeOutcomeUnknown ||
		!strings.Contains(e["error"].(string), "the microVM is paused or has reached its maximum run time") || !strings.Contains(e["error"].(string), hintPaused) {
		t.Errorf("code %d, stderr %v", r.code, e)
	}

	// No refresh was refused: the break is the generic pause.
	h, _, rt, fc = clockedHarness(t)
	ch = runAsync(h, "microvm", "exec", microVMInstance, "--", "make")
	fc.AwaitTimer(t, fixtureCadence)
	rt.Break(connect.NewError(connect.CodeUnavailable, errors.New("paused")))
	if r = awaitRun(t, ch); r.code != exitcode.Unknown || !strings.Contains(r.err, hintMaybePaused) {
		t.Errorf("code %d, stderr %s", r.code, r.err)
	}
}

// --timeout must be a positive duration; 0 and no flag are none: the agent
// gets no deadline.
func TestMicroVMExec_TimeoutFlag(t *testing.T) {
	h, _, rt := microVMHarness(t)
	for _, bad := range []string{"-1s", "soon"} {
		if r := h.run("microvm", "exec", microVMInstance, "--timeout", bad, "--", "id"); r.code != exitcode.Usage {
			t.Errorf("--timeout %s: code %d: %s", bad, r.code, r.err)
		}
	}
	if r := h.run("microvm", "exec", microVMInstance, "--timeout", "0", "--", "id"); r.code != 0 {
		t.Fatalf("--timeout 0: code %d: %s", r.code, r.err)
	}
	if r := h.run("microvm", "exec", microVMInstance, "--", "id"); r.code != 0 {
		t.Fatalf("no --timeout: code %d: %s", r.code, r.err)
	}
	if got := rt.StartTimeouts(); len(got) != 2 || got[0] != "" || got[1] != "" {
		t.Errorf("Connect-Timeout-Ms %q", got)
	}
}

// --timeout's padded start deadline must fit the ten-digit Connect-Timeout-Ms
// header before anything is sent.
func TestMicroVMExec_TimeoutLimit(t *testing.T) {
	for _, tc := range []struct {
		timeout string
		header  string
	}{
		{"9999989998ms", "9999999998"},
		{"9999989999ms", "9999999999"},
		{"9999989999.999ms", "9999999999"},
	} {
		h, _, rt := microVMHarness(t)
		if r := h.run("microvm", "exec", microVMInstance, "--timeout", tc.timeout, "--", "id"); r.code != 0 {
			t.Errorf("--timeout %s: code %d: %s", tc.timeout, r.code, r.err)
			continue
		}
		if got := rt.StartTimeouts(); len(got) != 1 || got[0] != tc.header {
			t.Errorf("--timeout %s: Connect-Timeout-Ms %q, want %q", tc.timeout, got, tc.header)
		}
	}

	// One millisecond more pads to 1e10, an eleven-digit header: refused
	// before the API is called.
	h, gw, rt := microVMHarness(t)
	r := h.run("microvm", "exec", microVMInstance, "--timeout", "9999990000ms", "--", "id")
	if r.code != exitcode.Usage || !strings.Contains(r.err, "--timeout") || !strings.Contains(r.err, "9999999999") ||
		!strings.Contains(r.err, "kill's reserve") {
		t.Errorf("over the limit: code %d: %s", r.code, r.err)
	}
	if got := gw.Requests("GET", "{scope}/product-instances/"+microVMInstance); len(got) != 0 {
		t.Errorf("read the instance before refusing the timeout: %v", got)
	}
	if got := gw.UserAgents(); len(got) != 0 {
		t.Errorf("called the API before refusing the timeout: %d requests", len(got))
	}
	if got := rt.Admissions(); len(got) != 0 {
		t.Errorf("admitted before refusing the timeout: %v", got)
	}
	if got := rt.Starts(); len(got) != 0 {
		t.Errorf("started: %v", got)
	}
}

// --timeout terminates the command: exit 4, TIMEOUT, details.killed; the
// document keeps what the command wrote.
func TestMicroVMExec_TimeoutKills(t *testing.T) {
	h, _, rt, fc := clockedHarness(t)
	ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", "json", "--timeout", "2s", "--", "make")
	fc.AwaitTimer(t, 2*time.Second)
	awaitStart(t, rt)
	fc.Advance(2 * time.Second)
	r := awaitRun(t, ch)
	if r.code != exitcode.Timeout {
		t.Fatalf("code %d: %s", r.code, r.err)
	}
	if m := decode(t, r.out); m["stdout"] != "working" || m["exitCode"] != float64(-1) {
		t.Errorf("document %v", m)
	}
	e := decode(t, r.err)
	d, _ := e["details"].(map[string]any)
	if e["code"] != "TIMEOUT" || d["killed"] != true || d["status"] != "signal: terminated" || !strings.Contains(e["error"].(string), "--timeout 2s") ||
		!strings.Contains(e["error"].(string), "child processes may still run") {
		t.Errorf("stderr %v", e)
	}
	if got := rt.Signals(); len(got) != 1 || got[0].Signal != process.Signal_SIGNAL_SIGTERM || got[0].Tag != rt.Starts()[0].GetTag() {
		t.Errorf("signals %v", got)
	}
	if got := rt.StartTimeouts(); len(got) != 1 || got[0] != "12000" {
		t.Errorf("Connect-Timeout-Ms %q", got)
	}
}

// A --timeout kill that is not confirmed is exit 5: the command may run on.
func TestMicroVMExec_TimeoutNotConfirmed(t *testing.T) {
	h, _, rt, fc := clockedHarness(t)
	rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
	ch := runAsync(h, "microvm", "exec", microVMInstance, "--timeout", "2s", "--", "make")
	awaitStart(t, rt)
	for _, d := range []time.Duration{2 * time.Second, microvm.KillGrace, microvm.KillConfirm} {
		fc.AwaitTimer(t, d)
		fc.Advance(d)
	}
	r := awaitRun(t, ch)
	if r.code != exitcode.Unknown || !strings.Contains(r.err, "may still be running") {
		t.Errorf("code %d, stderr %q", r.code, r.err)
	}
}

// An interrupt while the admission is still unanswered starts nothing: exit
// 130 or 143, INTERRUPTED.
func TestMicroVMExec_InterruptedAtAdmission(t *testing.T) {
	for sig, want := range map[os.Signal]int{os.Interrupt: exitcode.InterruptedSIGINT, syscall.SIGTERM: exitcode.InterruptedSIGTERM} {
		h, gw, rt := microVMHarness(t)
		arrived := make(chan struct{})
		rt.OnAdmission(func(_ http.ResponseWriter, r *http.Request) {
			close(arrived)
			<-r.Context().Done()
		})
		ctx, cancel := context.WithCancelCause(context.Background())
		h.ctx = ctx
		ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", "json", "--", "make")
		<-arrived
		cancel(&signalCause{sig: sig})
		r := awaitRun(t, ch)
		if r.code != want || decode(t, r.err)["code"] != "INTERRUPTED" {
			t.Errorf("%v: code %d, stderr %s", sig, r.code, r.err)
		}
		if got := gw.Requests("POST", testutil.MicroVMStart); len(got) != 0 {
			t.Errorf("%v: started: %v", sig, got)
		}
	}
}

// Ctrl-C or SIGTERM while the command runs terminates it in the microVM:
// exit 130 or 143, INTERRUPTED with details.killed. When its end is not seen
// it may still be running: exit 5.
func TestMicroVMExec_Interrupted(t *testing.T) {
	for sig, want := range map[os.Signal]int{os.Interrupt: exitcode.InterruptedSIGINT, syscall.SIGTERM: exitcode.InterruptedSIGTERM} {
		h, _, rt, fc := clockedHarness(t)
		ctx, cancel := context.WithCancelCause(context.Background())
		h.ctx = ctx
		ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", "json", "--", "make")
		fc.AwaitTimer(t, fixtureCadence)
		cancel(&signalCause{sig: sig})
		r := awaitRun(t, ch)
		if r.code != want {
			t.Fatalf("%v: code %d: %s", sig, r.code, r.err)
		}
		e := decode(t, r.err)
		d, _ := e["details"].(map[string]any)
		if e["code"] != "INTERRUPTED" || d["killed"] != true || !strings.Contains(e["error"].(string), "terminated in the microVM") {
			t.Errorf("%v: stderr %v", sig, e)
		}
		if got := rt.Signals(); len(got) != 1 || got[0].Signal != process.Signal_SIGNAL_SIGTERM || got[0].Tag != rt.Starts()[0].GetTag() {
			t.Errorf("%v: signals %v", sig, got)
		}
	}

	h, _, rt, fc := clockedHarness(t)
	rt.Ignore(process.Signal_SIGNAL_SIGTERM, process.Signal_SIGNAL_SIGKILL)
	ctx, cancel := context.WithCancelCause(context.Background())
	h.ctx = ctx
	ch := runAsync(h, "microvm", "exec", microVMInstance, "-o", "json", "--", "make")
	fc.AwaitTimer(t, fixtureCadence)
	cancel(&signalCause{sig: os.Interrupt})
	for _, d := range []time.Duration{microvm.KillGrace, microvm.KillConfirm} {
		fc.AwaitTimer(t, d)
		fc.Advance(d)
	}
	if r := awaitRun(t, ch); r.code != exitcode.Unknown || !strings.Contains(r.err, "may still be running") || decode(t, r.err)["code"] != "OUTCOME_UNKNOWN" {
		t.Errorf("unconfirmed: code %d, stderr %s", r.code, r.err)
	}

	// Ctrl-C before anything ran: nothing to clean up, exit 130.
	h, _, _ = microVMHarness(t)
	ctx, cancel = context.WithCancelCause(context.Background())
	cancel(&signalCause{sig: os.Interrupt})
	h.ctx = ctx
	if r := h.run("microvm", "exec", microVMInstance, "--", "make"); r.code != exitcode.InterruptedSIGINT {
		t.Errorf("before start: code %d, stderr %s", r.code, r.err)
	}
}
