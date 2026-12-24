package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
	"github.com/emma-community/emma-go-sdk-v3/gen/ofs"
	"github.com/emma-community/emma-go-sdk-v3/gen/preset"

	"github.com/emma-community/emma-cli-v3/internal/cmdutil"
	"github.com/emma-community/emma-cli-v3/internal/config"
	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// TestListFilters checks the query strings the list filters send.
func TestListFilters(t *testing.T) {
	for _, tc := range []struct {
		route string
		args  []string
		want  []string
	}{
		{"{scope}/orders", []string{"order", "list", "--stage", "attention", "--source", "PLAN,api", "--plan", testutil.PlanID, "--query", "net",
			"--page", "2", "--size", "7"},
			[]string{"stage=ATTENTION", "source=PLAN", "source=API", "deploymentPlanId=" + testutil.PlanID, "q=net", "page=2", "size=7"}},
		{"{scope}/product-instances", []string{"instance", "list", "--product", "virtual-machine", "--status", "active", "--tag", "env:prod"},
			[]string{"productKey=virtual-machine", "status=ACTIVE", "__filter.tag=env%3Aprod"}},
		{"/v2/presets", []string{"preset", "list", "--type", "order_template", "--status", "DRAFT", "--key", "k1"},
			[]string{"presetType=ORDER_TEMPLATE", "lifecycleStatus=DRAFT", "presetKey=k1"}},
	} {
		h, gw := commerce(t)
		if r := h.run(tc.args...); r.code != 0 {
			t.Fatalf("%v: %d %s", tc.args, r.code, r.err)
		}
		q := gw.Requests("GET", tc.route)[0].Query
		for _, w := range tc.want {
			if !strings.Contains(q, w) {
				t.Errorf("%v: query %s lacks %s", tc.args, q, w)
			}
		}
	}
}

// TestInstanceAction_Body checks the inline order a day-2 operation places:
// one line naming the instance, its product key and the operation.
func TestInstanceAction_Body(t *testing.T) {
	for verb, op := range map[string]string{"pause": "PAUSE", "resume": "RESUME", "reboot": "REBOOT", "delete": "DELETE"} {
		h, gw := commerce(t)
		if r := h.run("instance", verb, testutil.VMID, "--yes"); r.code != 0 {
			t.Fatalf("%s: %d %s", verb, r.code, r.err)
		}
		reqs := gw.Requests("POST", "{scope}/orders")
		if len(reqs) != 1 {
			t.Fatalf("%s: %d orders", verb, len(reqs))
		}
		var body struct {
			Products []map[string]any `json:"products"`
		}
		if err := json.Unmarshal([]byte(reqs[0].Body), &body); err != nil {
			t.Fatal(err)
		}
		l := body.Products
		if len(l) != 1 || l[0]["productKey"] != "virtual-machine" || l[0]["productInstanceId"] != testutil.VMID || l[0]["operationType"] != op {
			t.Errorf("%s: body %s", verb, reqs[0].Body)
		}
	}
}

// TestPresetCreate_Body checks the request preset create sends: placed in
// the project and given a line id when the file names neither.
func TestPresetCreate_Body(t *testing.T) {
	h, gw := commerce(t)
	if r := h.run("preset", "create", "-f", "testdata/presets/network.yaml", "-o", "name"); r.code != 0 || r.out != testutil.CreatedPresetID+"\n" {
		t.Fatalf("%d %q %s", r.code, r.out, r.err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(gw.Requests("POST", "/v2/presets")[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	line := body["definition"].(map[string]any)["products"].([]any)[0].(map[string]any)
	if body["scopeLevel"] != "PROJECT" || body["scopeId"] != testutil.ProjectID.String() || line["ephemeralId"] != "00000000-0000-4000-8000-0000000e0001" {
		t.Errorf("body %v", body)
	}
	// A scope in the file is kept; the file may come from stdin.
	h, gw = commerce(t)
	h.stdin = `{"presetKey":"k","presetType":"ORDER_TEMPLATE","name":"n","scopeLevel":"COMPANY","scopeId":"c1",` +
		`"definition":{"products":[{"ephemeralId":"00000000-0000-4000-8000-0000000000aa","productKey":"network","scopeType":"project",` +
		`"productId":"00000000-0000-4000-8000-000000000304","nodeVersionIds":[]}]}}`
	if r := h.run("preset", "create", "-f", "-"); r.code != 0 {
		t.Fatalf("stdin: %d %s", r.code, r.err)
	}
	b := gw.Requests("POST", "/v2/presets")[0].Body
	if !strings.Contains(b, `"scopeLevel":"COMPANY"`) || !strings.Contains(b, `"scopeId":"c1"`) || !strings.Contains(b, "0000000000aa") {
		t.Errorf("body %s", b)
	}
	// Not a mapping, or not a preset.
	for _, in := range []string{"- a\n", `{"name": 3}`} {
		h, _ = commerce(t)
		h.stdin = in
		if r := h.run("preset", "create", "-f", "-"); r.code != exitcode.Usage {
			t.Errorf("%q: %d %s", in, r.code, r.err)
		}
	}
}

func TestDropped(t *testing.T) {
	for _, tc := range []struct {
		file, encoded, want string
	}{
		{`{"a":1}`, `{"a":1}`, ""},
		{`{"a":1,"b":null,"c":[],"d":{},"e":"","f":false,"g":0}`, `{"a":1}`, ""},
		{`{"a":{"x":1}}`, `{"a":{}}`, "a.x"},
		{`{"l":[{"x":1},{"y":2}]}`, `{"l":[{"x":1}]}`, "l[1].y"},
		{`{"l":[1]}`, `{"l":"s"}`, ""},
	} {
		var f, e any
		_ = json.Unmarshal([]byte(tc.file), &f)
		_ = json.Unmarshal([]byte(tc.encoded), &e)
		if got := dropped(f, e, ""); got != tc.want {
			t.Errorf("%s vs %s: %q, want %q", tc.file, tc.encoded, got, tc.want)
		}
	}
}

// TestDay2NeedCredentials checks that every B9 command fails with exit 6
// before any API call when there are no credentials.
func TestDay2NeedCredentials(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"order", "list"}, {"order", "get", orderID}, {"order", "changes", orderID}, {"order", "wait", orderID},
		{"instance", "list"}, {"instance", "get", vmID}, {"instance", "operations", vmID},
		{"instance", "pause", vmID}, {"instance", "delete", vmID, "--yes"},
		{"preset", "list"}, {"preset", "get", presetID}, {"preset", "create", "-f", "testdata/presets/network.yaml"},
		{"preset", "delete", presetID, "--yes"},
	} {
		if r := h.run(args...); r.code != exitcode.Auth {
			t.Errorf("%v: exit %d %s", args, r.code, r.err)
		}
	}
}

// TestDay2_APIRefusals checks that every B9 command passes an API refusal
// through with exit 2, and that bad ids exit 1.
func TestDay2_APIRefusals(t *testing.T) {
	refuse := testutil.Reply(400, `{"code":"BAD_REQUEST","message":"refused"}`)
	vm := "{scope}/product-instances/" + vmID
	tests := []struct {
		route [2]string
		args  []string
	}{
		{[2]string{"GET", "{scope}/orders"}, []string{"order", "list"}},
		{[2]string{"GET", "{scope}/orders/" + orderID + "/product-instance-changes"}, []string{"order", "changes", orderID}},
		{[2]string{"GET", "{scope}/product-instances"}, []string{"instance", "list"}},
		{[2]string{"GET", vm + "/operations"}, []string{"instance", "operations", vmID}},
		{[2]string{"POST", "{scope}/orders"}, []string{"instance", "reboot", vmID}},
		{[2]string{"GET", "{scope}/orders/" + testutil.OperateOrderID}, []string{"instance", "reboot", vmID, "--wait"}},
		{[2]string{"GET", "/v2/presets"}, []string{"preset", "list"}},
		{[2]string{"POST", "/v2/presets"}, []string{"preset", "create", "-f", "testdata/presets/network.yaml"}},
		{[2]string{"DELETE", "/v2/presets/" + presetID}, []string{"preset", "delete", presetID, "--yes"}},
	}
	for _, tc := range tests {
		h, gw := commerce(t)
		gw.On(tc.route[0], tc.route[1], refuse)
		if r := h.run(tc.args...); r.code != exitcode.APIRefusal {
			t.Errorf("%v with %v refused: exit %d %s", tc.args, tc.route, r.code, r.err)
		}
	}
	for _, args := range [][]string{{"order", "list", "--size", "0"}, {"order", "changes", "x"}, {"order", "wait", "x"},
		{"instance", "list", "--page", "-1"}, {"instance", "get", "x"}, {"instance", "operations", "x"}, {"instance", "delete", "x", "--yes"},
		{"preset", "list", "--size", "0"}, {"preset", "get", "x"}, {"preset", "delete", "x", "--yes"}} {
		h, _ := commerce(t)
		if r := h.run(args...); r.code != exitcode.Usage {
			t.Errorf("%v: exit %d %s", args, r.code, r.err)
		}
	}
	// The scope lookup before a preset create fails: no usable answer.
	h, gw := commerce(t)
	gw.FailProjects(500)
	if r := h.run("preset", "create", "-f", "testdata/presets/network.yaml"); r.code != exitcode.Unknown {
		t.Errorf("scope failure: exit %d %s", r.code, r.err)
	}
}

// TestDay2Views covers the table views' edge values.
func TestDay2Views(t *testing.T) {
	before := broker.ACTIVE
	ch := &emma.OrderChanges{Status: "completed", Steps: []broker.OrderStep{{Ordinal: 1, OrderType: "update", Status: "completed"}},
		ProductInstances: []broker.OrderProductInstanceChange{{ProductKey: "vm", StatusBefore: &before, StatusAfter: broker.PAUSED,
			Changes: broker.ProductInstanceChanges{
				Attributes: &map[string]broker.FieldChange{"b": {}, "a": {}}, Links: &broker.LinkChanges{},
				Price: &broker.FieldChange{}, ProductName: &broker.FieldChange{},
			}}}}
	v := changesView(ch)
	if got := fmt.Sprint(v.Title, v.Rows); !strings.Contains(got, "Step:     1 update completed") || !strings.Contains(got, "ACTIVE PAUSED a, b, links, price, productName") {
		t.Errorf("changes %s", got)
	}
	steps := []ofs.OrderStatusResponseStep{{Ordinal: 2, OrderType: "create", Status: "failed"}}
	if got := fmt.Sprint(progressView(&emma.OrderProgress{Steps: &steps}).Rows); !strings.Contains(got, "[Step: 2 create failed]") || !strings.Contains(got, "[Created: -]") {
		t.Errorf("progress %s", got)
	}
	in := &emma.Instance{Status: broker.DEGRADED}
	if stateOf(in) != "DEGRADED" || instanceName(in) != "-" || uuidText(nil) != "-" {
		t.Errorf("bare instance: %s %s", stateOf(in), instanceName(in))
	}
	five := 5.0
	in.CurrentPrice = &broker.CostDelta{Currency: "EUR", CurrentMonthlyAmount: &five}
	in.ParentLinks = []broker.ProductInstanceParentLink{{}}
	in.Attributes = &[]broker.ProductAttributeValue{{AttributeKey: "bad", Value: func() {}}, {AttributeKey: "name", Value: 3}}
	if got := fmt.Sprint(instanceView(in).Rows); !strings.Contains(got, "[Price: EUR 5.00/month]") || !strings.Contains(got, "[Parent:") ||
		!strings.Contains(got, "[Name: -]") || !strings.Contains(got, "bad = 0x") {
		t.Errorf("instance %s", got)
	}
	reason := preset.UndeployableReasonDELETED
	if got := fmt.Sprint(presetView(&emma.Preset{UndeployableReason: &reason}).Rows); !strings.Contains(got, "[Deployable: no (DELETED)]") ||
		!strings.Contains(got, "[Scope: -]") {
		t.Errorf("preset %s", got)
	}
	if !isEmpty(nil) || isEmpty(true) || isEmpty(json.Number("1")) {
		t.Error("isEmpty")
	}
}

// reads answers the instance route with the fixtures in turn (the last one
// repeats); an empty fixture is a 500.
func vmReads(fixtures ...string) http.HandlerFunc {
	hs := make([]http.HandlerFunc, 0, len(fixtures))
	for _, f := range fixtures {
		if f == "" {
			hs = append(hs, testutil.Reply(500, `{"code":"INTERNAL","message":"inventory down"}`))
			continue
		}
		hs = append(hs, testutil.Reply(200, f))
	}
	return testutil.Sequence(hs...)
}

// TestSettle_RetriesTransientRead (C9, M3): one failed read of the instance
// does not drop the verdict. The order failed but the instance is paused: the
// operation took effect (OFS #349), whatever one read in between said.
func TestSettle_RetriesTransientRead(t *testing.T) {
	h, gw := commerce(t)
	gw.On("GET", "{scope}/orders/"+testutil.OperateOrderID, testutil.Reply(200, "order-operate-failed.json"))
	// Do's read, the first settle read (fails), the second (paused).
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, vmReads("instance-vm-on.json", "", "instance-vm-off.json"))
	r := h.run("instance", "pause", testutil.VMID, "--wait", "-o", "json")
	if r.code != 0 {
		t.Fatalf("exit %d, want 0: %s", r.code, r.err)
	}
	if strings.Contains(r.err, "could not be read") {
		t.Errorf("a read that succeeded on retry still warned: %s", r.err)
	}
	if !strings.Contains(r.err, "took effect") || !strings.Contains(r.out, `"reached": true`) {
		t.Errorf("the settled verdict is missing:\n%s\n%s", r.out, r.err)
	}
}

// TestSettle_UnreadableForTheWholeWindow [guard]: a read that fails for the
// whole window keeps today's warning path.
func TestSettle_UnreadableForTheWholeWindow(t *testing.T) {
	h, gw := commerce(t)
	gw.On("GET", "{scope}/orders/"+testutil.OperateOrderID, testutil.Reply(200, "order-operate-completed.json"))
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, vmReads("instance-vm-on.json", ""))
	r := h.run("instance", "pause", testutil.VMID, "--wait")
	if r.code != 0 || !strings.Contains(r.err, "could not be read") {
		t.Errorf("exit %d: %s", r.code, r.err)
	}
}

// runCtx is harness.run under ctx.
func (h *harness) runCtx(ctx context.Context, args ...string) result {
	h.t.Helper()
	var out, errBuf bytes.Buffer
	streams := &cmdutil.IOStreams{
		In: strings.NewReader(h.stdin), Out: &out, Err: &errBuf,
		InTTY:        func() bool { return h.tty },
		ReadPassword: func() (string, error) { return h.password, nil },
	}
	env := map[string]string{config.EnvConfig: h.cfgPath}
	for k, v := range h.env {
		env[k] = v
	}
	app := &App{IO: streams, Getenv: func(k string) string { return env[k] }, HTTPClient: h.http}
	if h.configure != nil {
		h.configure(app)
	}
	code := app.Run(ctx, args)
	return result{out: out.String(), err: errBuf.String(), code: code}
}

// TestInterrupt_SettleExits4 (C1, M4): an interrupt while the settle step
// waits for the instance ends with exit 4 and "do not order again", not
// with exit 3 and a state error.
func TestInterrupt_SettleExits4(t *testing.T) {
	h, gw := commerce(t)
	h.configure = func(a *App) {
		a.waitOptions = emma.WaitOptions{Interval: 5 * time.Millisecond, MaxInterval: 5 * time.Millisecond}
		a.settleWindow = time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var reads atomic.Int64
	gw.On("GET", "{scope}/orders/"+testutil.OperateOrderID, testutil.Reply(200, "order-operate-completed.json"))
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, func(w http.ResponseWriter, r *http.Request) {
		testutil.Reply(200, "instance-vm-on.json")(w, r)
		if reads.Add(1) >= 3 { // Do's read, then the settle reads
			cancel() // the user presses Ctrl-C while the instance has not settled
		}
	})
	r := h.runCtx(ctx, "instance", "pause", testutil.VMID, "--wait")
	if r.code != exitcode.Timeout {
		t.Fatalf("exit %d, want %d: %s", r.code, exitcode.Timeout, r.err)
	}
	for _, want := range []string{testutil.OperateOrderID, "do not order again"} {
		if !strings.Contains(r.err, want) {
			t.Errorf("stderr lacks %q: %s", want, r.err)
		}
	}
	if strings.Contains(r.err, "INSTANCE_NOT_IN_TARGET_STATE") {
		t.Errorf("an interrupt is not a state verdict: %s", r.err)
	}
}

// signalHelper is the CLI itself for TestSignal_SIGTERMDuringSettleExits4:
// the test binary re-executes with this variable set and runs Main.
const signalHelper = "EMMA_TEST_SIGNAL_HELPER"

func TestSignalHelperProcess(t *testing.T) {
	args := os.Getenv(signalHelper)
	if args == "" {
		t.Skip("helper of TestSignal_SIGTERMDuringSettleExits4")
	}
	os.Args = append([]string{"emma"}, strings.Fields(args)...)
	os.Exit(Main())
}

// TestSignal_SIGTERMDuringSettleExits4 (C1, P14): a real SIGTERM, not only a
// cancelled context, ends the waiting CLI with exit 4.
func TestSignal_SIGTERMDuringSettleExits4(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX only: Windows cannot deliver SIGTERM to a child process")
	}
	h, gw := commerce(t)
	gw.On("GET", "{scope}/orders/"+testutil.OperateOrderID, testutil.Reply(200, "order-operate-completed.json"))
	settling := make(chan struct{}, 8)
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, func(w http.ResponseWriter, r *http.Request) {
		testutil.Reply(200, "instance-vm-on.json")(w, r)
		select {
		case settling <- struct{}{}:
		default:
		}
	})
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSignalHelperProcess$") //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), signalHelper+"=instance pause "+testutil.VMID+" --wait", config.EnvConfig+"="+h.cfgPath)
	for k, v := range h.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var out, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	// Do's read, then the settle read: the CLI is now waiting for the state.
	for i := 0; i < 2; i++ {
		select {
		case <-settling:
		case err := <-done:
			t.Fatalf("the CLI ended before settling: %v\n%s", err, errBuf.String())
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("the CLI never reached the settle step:\n%s", errBuf.String())
		}
	}
	time.Sleep(100 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the CLI did not end after SIGTERM:\n%s", errBuf.String())
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != exitcode.Timeout {
		t.Fatalf("exit: %v, want %d\n%s", err, exitcode.Timeout, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "do not order again") {
		t.Errorf("stderr: %s", errBuf.String())
	}
}

// withTotal answers a list route with fixture, its total set to total.
func withTotal(t *testing.T, fixture string, total int) http.HandlerFunc {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(testutil.Fixture(fixture), &doc); err != nil {
		t.Fatal(err)
	}
	if page, ok := doc["page"].(map[string]any); ok {
		page["totalElements"] = total
	} else {
		doc["totalElements"] = total
	}
	body, _ := json.Marshal(doc)
	return testutil.Reply(200, string(body))
}

// TestList_HintsWhenMoreThanShown (C15, N8): a table list that shows less
// than the total says so on stderr; JSON stays as it was; a complete list
// has no hint.
func TestList_HintsWhenMoreThanShown(t *testing.T) {
	for _, tc := range []struct {
		route, fixture string
		args           []string
		shown          int
	}{
		{"{scope}/orders", "orders.json", []string{"order", "list", "--size", "5"}, 5},
		{"{scope}/product-instances", "instances.json", []string{"instance", "list"}, 2},
		{"{scope}/deployment-plans", "plans.json", []string{"plan", "list"}, 5},
		{"/v2/presets", "presets.json", []string{"preset", "list"}, 5},
		{"/v2/products", "products.json", []string{"product", "list"}, 25},
	} {
		h, gw := commerce(t)
		gw.On("GET", tc.route, withTotal(t, tc.fixture, 500))
		r := h.run(tc.args...)
		want := fmt.Sprintf("Showing %d of 500", tc.shown)
		if r.code != 0 || !strings.Contains(r.err, want) || !strings.Contains(r.err, "--page") || !strings.Contains(r.err, "--size") {
			t.Errorf("%v: exit %d, stderr %q, want %q and the flags", tc.args, r.code, r.err, want)
		}
		if j := h.run(append(tc.args, "-o", "json")...); strings.Contains(j.err, "Showing") {
			t.Errorf("%v -o json: hint %q", tc.args, j.err)
		}
		gw.On("GET", tc.route, withTotal(t, tc.fixture, tc.shown))
		if r := h.run(tc.args...); strings.Contains(r.err, "Showing") {
			t.Errorf("%v: complete list hinted: %q", tc.args, r.err)
		}
	}
}

// TestOrderList_PagingFallsBackToTheRequest: a reply without the server's
// paging is still listed, paged by what was asked for.
func TestOrderList_PagingFallsBackToTheRequest(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(testutil.Fixture("orders.json"), &doc); err != nil {
		t.Fatal(err)
	}
	content, _ := doc["content"].([]any)
	if len(content) == 0 {
		t.Fatal("fixture has no orders")
	}
	for _, tc := range []struct {
		name string
		page map[string]any
		want string // "" = no hint
	}{
		{"no paging at all", nil, ""},
		{"only the total", map[string]any{"totalElements": 500}, fmt.Sprintf("Showing %d of 500 (page 0)", len(content))},
	} {
		reply := map[string]any{"content": content}
		if tc.page != nil {
			reply["page"] = tc.page
		}
		body, _ := json.Marshal(reply)
		h, gw := commerce(t)
		gw.On("GET", "{scope}/orders", testutil.Reply(200, string(body)))
		r := h.run("order", "list", "--size", "5")
		if r.code != 0 || !strings.Contains(r.out, content[0].(map[string]any)["orderId"].(string)) {
			t.Errorf("%s: exit %d, stdout %q", tc.name, r.code, r.out)
		}
		if tc.want == "" && strings.Contains(r.err, "Showing") || tc.want != "" && !strings.Contains(r.err, tc.want) {
			t.Errorf("%s: stderr %q, want %q", tc.name, r.err, tc.want)
		}
	}
}

// TestInstanceReboot_FailedOrderExits3 (C8, M2): a failed reboot order is a
// failure even when the machine reads POWERED_ON, which it did before the
// reboot too. The report names the order and the state read.
func TestInstanceReboot_FailedOrderExits3(t *testing.T) {
	h, gw := commerce(t)
	gw.On("GET", "{scope}/orders/"+testutil.OperateOrderID, testutil.Reply(200, "order-operate-failed.json"))
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, vmReads("instance-vm-on.json", "instance-vm-on.json"))
	r := h.run("instance", "reboot", testutil.VMID, "--wait", "-o", "json")
	if r.code != exitcode.OrderFailed {
		t.Fatalf("exit %d, want %d: %s", r.code, exitcode.OrderFailed, r.err)
	}
	var rep struct {
		Code    string
		Details map[string]any
	}
	if err := json.Unmarshal([]byte(r.err), &rep); err != nil {
		t.Fatalf("stderr is not the error document: %v: %s", err, r.err)
	}
	if rep.Code != "ORDER_FAILED" || rep.Details["state"] != "POWERED_ON" || rep.Details["orderId"] != testutil.OperateOrderID {
		t.Errorf("code %q, details %v: want ORDER_FAILED with the order and state POWERED_ON", rep.Code, rep.Details)
	}
	if strings.Contains(r.err, "took effect") {
		t.Errorf("a failed reboot still claims it took effect: %s", r.err)
	}
}

// TestInstanceReboot_CompletedKeepsExit0 [guard]: the order and the machine
// agree.
func TestInstanceReboot_CompletedKeepsExit0(t *testing.T) {
	h, gw := commerce(t)
	gw.On("GET", "{scope}/orders/"+testutil.OperateOrderID, testutil.Reply(200, "order-operate-completed.json"))
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, vmReads("instance-vm-on.json", "instance-vm-on.json"))
	if r := h.run("instance", "reboot", testutil.VMID, "--wait", "-o", "json"); r.code != 0 {
		t.Errorf("exit %d: %s", r.code, r.err)
	}
}

// keyLog records the Idempotency-Key header of the requests it serves.
type keyLog struct {
	mu   sync.Mutex
	keys []string
}

func (k *keyLog) wrap(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		k.keys = append(k.keys, r.Header.Get("Idempotency-Key"))
		k.mu.Unlock()
		h(w, r)
	}
}

func (k *keyLog) all() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.keys...)
}

// errReport is the part of the -o json error document these tests read.
type errReport struct {
	Error   string         `json:"error"`
	Status  *int           `json:"status"`
	Code    string         `json:"code"`
	Details map[string]any `json:"details"`
}

func parseReport(t *testing.T, stderr string) errReport {
	t.Helper()
	var rep errReport
	if err := json.Unmarshal([]byte(stderr), &rep); err != nil {
		t.Fatalf("stderr is not an error document: %v\n%s", err, stderr)
	}
	return rep
}

const replayKey = "00000000-0000-4000-8000-00000000abcd"

var unavailable = testutil.Reply(503, `{"code":"UNAVAILABLE","message":"broker unavailable"}`)

// TestApply_Unknown_HasPlanIDAndToken (CLI-4 AC1): an order of unknown
// outcome reports what a replay needs: the plan, its token and the key.
func TestApply_Unknown_HasPlanIDAndToken(t *testing.T) {
	for _, args := range [][]string{
		{"apply", "-f", netFile, "--yes", "-o", "json"},
		{"plan", "order", testutil.PlanID, "--yes", "--projection-token", "fixture-token-v1", "-o", "json"},
	} {
		h, gw := commerce(t)
		gw.On("POST", "{scope}/orders", unavailable)
		r := h.run(args...)
		if r.code != exitcode.Unknown {
			t.Fatalf("%v: exit %d, want 5: %s", args, r.code, r.err)
		}
		rep := parseReport(t, r.err)
		if rep.Details["planId"] != testutil.PlanID || rep.Details["projectionToken"] != "fixture-token-v1" || rep.Details["idempotencyKey"] == nil {
			t.Errorf("%v: details %v", args, rep.Details)
		}
		for _, want := range []string{"plan order " + testutil.PlanID, "--idempotency-key " + rep.Details["idempotencyKey"].(string), "--projection-token fixture-token-v1"} {
			if !strings.Contains(rep.Error, want) {
				t.Errorf("%v: the replay command lacks %q: %s", args, want, rep.Error)
			}
		}
	}
}

// TestPlanOrder_ReplayAfterConsumedPlan (CLI-4 AC2): the replay sends the
// reported key and token, and never reads the plan, which the first order
// may have consumed.
func TestPlanOrder_ReplayAfterConsumedPlan(t *testing.T) {
	h, gw := commerce(t)
	var keys keyLog
	gw.On("POST", "{scope}/orders", keys.wrap(testutil.Reply(201, "order-accepted.json")))
	gw.On("GET", "{scope}/deployment-plans/"+testutil.PlanID, testutil.Reply(404, "plan-gone.json"))
	r := h.run("plan", "order", testutil.PlanID, "--idempotency-key", replayKey, "--projection-token", "fixture-token-v1", "--yes", "-o", "json")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	if got := keys.all(); len(got) != 1 || got[0] != replayKey {
		t.Errorf("Idempotency-Key %v, want [%s]", got, replayKey)
	}
	if n := len(gw.Requests("GET", "{scope}/deployment-plans/"+testutil.PlanID)); n != 0 {
		t.Errorf("the replay read the plan %d times", n)
	}
	reqs := gw.Requests("POST", "{scope}/orders")
	if len(reqs) != 1 || !strings.Contains(reqs[0].Body, "fixture-token-v1") || !strings.Contains(reqs[0].Body, testutil.PlanID) {
		t.Errorf("order body %v", reqs)
	}
	if !strings.Contains(r.out, testutil.OrderID) {
		t.Errorf("stdout lacks the order: %s", r.out)
	}
	// Without the flag every order gets a key of its own.
	h, gw = commerce(t)
	keys = keyLog{}
	gw.On("POST", "{scope}/orders", keys.wrap(testutil.Reply(201, "order-accepted.json")))
	if r := h.run("plan", "order", testutil.PlanID, "--yes"); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	if got := keys.all(); len(got) != 1 || got[0] == "" || got[0] == replayKey {
		t.Errorf("minted key %v", got)
	}
}

// TestPlanOrder_KeyReuseConflict: a key already used for another request is
// a refusal the user must see, once.
func TestPlanOrder_KeyReuseConflict(t *testing.T) {
	h, gw := commerce(t)
	gw.On("POST", "{scope}/orders", testutil.Reply(409, `{"code":"CONFLICT","message":"key used","details":{"reason":"ERR_IDEMPOTENCY_CONFLICT"}}`))
	r := h.run("plan", "order", testutil.PlanID, "--idempotency-key", replayKey, "--projection-token", "t", "--yes", "-o", "json")
	rep := parseReport(t, r.err)
	if r.code != exitcode.APIRefusal || rep.Code != "CONFLICT" {
		t.Errorf("exit %d, report %+v", r.code, rep)
	}
	if n := len(gw.Requests("POST", "{scope}/orders")); n != 1 {
		t.Errorf("%d orders sent", n)
	}
}

// TestPlanOrder_UserKeyNoReconfirm (CLI-4 AC3): a changed plan under a key
// the user chose is never re-asked and re-sent under that key.
func TestPlanOrder_UserKeyNoReconfirm(t *testing.T) {
	h, gw := commerce(t)
	h.tty, h.stdin = true, "y\ny\ny\n"
	var keys keyLog
	gw.On("POST", "{scope}/orders", keys.wrap(testutil.PlanChanged("plan-changed.json")))
	r := h.run("plan", "order", testutil.PlanID, "--idempotency-key", replayKey, "--projection-token", "t")
	if r.code != exitcode.APIRefusal || !strings.Contains(r.err, "the plan changed; order again with a new key") {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	if got := keys.all(); len(got) != 1 || got[0] != replayKey {
		t.Errorf("keys %v: one order under the user's key only", got)
	}
	if strings.Contains(r.err, "Order the changed plan") {
		t.Errorf("a changed plan was asked about under a user key: %s", r.err)
	}
}

// TestKeyFlag_RejectsNonUUID: a bad key is a usage error before any call.
func TestKeyFlag_RejectsNonUUID(t *testing.T) {
	for _, bad := range []string{"nope", "00000000-0000-0000-0000-000000000000", "123"} {
		h, gw := commerce(t)
		for _, args := range [][]string{
			{"plan", "order", testutil.PlanID, "--idempotency-key", bad, "--yes"},
			{"instance", "pause", testutil.VMID, "--idempotency-key", bad, "--yes"},
		} {
			r := h.run(args...)
			if r.code != exitcode.Usage || !strings.Contains(r.err, "is not a UUID") {
				t.Errorf("%v: exit %d: %s", args, r.code, r.err)
			}
		}
		if n := len(gw.Requests("POST", "{scope}/orders")) + len(gw.Requests("GET", "{scope}/deployment-plans/"+testutil.PlanID)) +
			len(gw.Requests("GET", "{scope}/product-instances/"+testutil.VMID)); n != 0 {
			t.Errorf("%q: %d calls before the key was checked", bad, n)
		}
	}
}

// TestInstanceAction_KeyFlag: the key of an instance action is the user's.
func TestInstanceAction_KeyFlag(t *testing.T) {
	h, gw := commerce(t)
	var keys keyLog
	gw.On("POST", "{scope}/orders", keys.wrap(testutil.Reply(201, "order-operate-accepted.json")))
	if r := h.run("instance", "reboot", testutil.VMID, "--idempotency-key", replayKey, "--yes"); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	if r := h.run("instance", "reboot", testutil.VMID, "--yes"); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	got := keys.all()
	if len(got) != 2 || got[0] != replayKey || got[1] == "" || got[1] == replayKey {
		t.Errorf("keys %v", got)
	}
}

// TestInstanceDelete_GoneWithUserKey (CLI-4 AC4): a delete replayed under a
// key finds the instance gone; that is not "nothing was ordered".
func TestInstanceDelete_GoneWithUserKey(t *testing.T) {
	h, gw := commerce(t)
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, testutil.Reply(404, "instance-gone.json"))
	r := h.run("instance", "delete", testutil.VMID, "--yes", "--idempotency-key", replayKey, "-o", "json")
	rep := parseReport(t, r.err)
	if r.code != exitcode.APIRefusal || rep.Details["idempotencyKey"] != replayKey ||
		!strings.Contains(rep.Error, "possibly deleted by the earlier order under key "+replayKey) {
		t.Errorf("exit %d, report %+v", r.code, rep)
	}
	if n := len(gw.Requests("POST", "{scope}/orders")); n != 0 {
		t.Errorf("%d orders sent for a gone instance", n)
	}
	// Without a key it is what it was: nothing was ordered.
	r = h.run("instance", "delete", testutil.VMID, "--yes", "-o", "json")
	rep = parseReport(t, r.err)
	if r.code != exitcode.APIRefusal || !strings.Contains(rep.Error, "nothing was ordered") || strings.Contains(rep.Error, "possibly deleted") {
		t.Errorf("exit %d, report %+v", r.code, rep)
	}
}

// TestPlanCreate_InProgressExits5WithKey: a plan create that could not be
// settled (the plan's hold outlasted the replay) says the plan may exist.
func TestPlanCreate_InProgressExits5WithKey(t *testing.T) {
	h, gw := commerce(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	busy := func(w http.ResponseWriter, r *http.Request) {
		testutil.Reply(409, `{"code":"CONFLICT","message":"hold","details":{"reason":"ERR_PLAN_IN_PROGRESS"}}`)(w, r)
		cancel() // the SDK would now wait 5 s: the user gives up instead
	}
	gw.On("POST", "{scope}/deployment-plans", testutil.Sequence(unavailable, busy))
	r := h.runCtx(ctx, "plan", "create", "-f", netFile, "-o", "json")
	if r.code != exitcode.Unknown {
		t.Fatalf("exit %d, want 5: %s", r.code, r.err)
	}
	rep := parseReport(t, r.err)
	if rep.Details["idempotencyKey"] == nil || !strings.Contains(rep.Error, "emma plan list") {
		t.Errorf("report %+v", rep)
	}
}

// presetFixture is the preset create answers, as a list page with one
// preset created now.
func presetListOf(t *testing.T, created time.Time) http.HandlerFunc {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(testutil.Fixture("preset-created.json"), &p); err != nil {
		t.Fatal(err)
	}
	p["createdAt"] = created.UTC().Format(time.RFC3339Nano)
	body, _ := json.Marshal(map[string]any{"content": []any{p}, "first": true, "last": true, "number": 0, "numberOfElements": 1,
		"size": 20, "totalElements": 1, "totalPages": 1})
	return testutil.Reply(200, string(body))
}

var keyExists = testutil.Reply(409, `{"code":"CONFLICT","message":"exists","details":{"reason":"ERR_PRESET_KEY_EXISTS"}}`)

// TestPresetCreate_ReplayRecoveredExits0: the first create got no answer,
// the replay meets the key it created: the SDK finds the preset and the CLI
// succeeds.
func TestPresetCreate_ReplayRecoveredExits0(t *testing.T) {
	h, gw := commerce(t)
	gw.On("POST", "/v2/presets", testutil.Sequence(unavailable, keyExists))
	gw.On("GET", "/v2/presets", presetListOf(t, time.Now()))
	r := h.run("preset", "create", "-f", "testdata/presets/network.yaml", "-o", "name")
	if r.code != 0 || r.out != testutil.CreatedPresetID+"\n" {
		t.Fatalf("exit %d, stdout %q: %s", r.code, r.out, r.err)
	}
}

// hangUp closes the connection without an answer, as a proxy that loses it.
func hangUp(w http.ResponseWriter, _ *http.Request) {
	if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
		_ = conn.Close()
	}
}

// TestPresetCreate_TransportResendRecoveredExits0: the answer to the first
// create is lost on a reused connection and net/http sends the POST again on
// its own; that send meets the key the first one created. From
// emma-go-sdk-v3 v0.2.1 the SDK settles it as a replay and finds the preset,
// so the CLI succeeds (v0.2.0 exited 2 "already exists" for its own preset).
func TestPresetCreate_TransportResendRecoveredExits0(t *testing.T) {
	h, gw := commerce(t)
	gw.On("POST", "/v2/presets", testutil.Sequence(hangUp, keyExists))
	gw.On("GET", "/v2/presets", presetListOf(t, time.Now()))
	r := h.run("preset", "create", "-f", "testdata/presets/network.yaml", "-o", "name")
	if r.code != 0 || r.out != testutil.CreatedPresetID+"\n" {
		t.Fatalf("exit %d, stdout %q: %s", r.code, r.out, r.err)
	}
	if n := len(gw.Requests("POST", "/v2/presets")); n != 2 {
		t.Errorf("preset POSTs %d, want 2 (the lost send and the resend)", n)
	}
}

// TestPresetCreate_LookupFailsExits5WithPresetKey (CLI-4 AC5): when the
// lookup after the key conflict fails too, the error names the presetKey to
// look for.
func TestPresetCreate_LookupFailsExits5WithPresetKey(t *testing.T) {
	h, gw := commerce(t)
	gw.On("POST", "/v2/presets", testutil.Sequence(unavailable, keyExists))
	gw.On("GET", "/v2/presets", testutil.Reply(500, `{"code":"INTERNAL","message":"down"}`))
	r := h.run("preset", "create", "-f", "testdata/presets/network.yaml", "-o", "json")
	if r.code != exitcode.Unknown {
		t.Fatalf("exit %d, want 5: %s", r.code, r.err)
	}
	rep := parseReport(t, r.err)
	if rep.Details["presetKey"] != "cli-preset" || rep.Details["idempotencyKey"] == nil || !strings.Contains(rep.Error, "emma preset list --key cli-preset") {
		t.Errorf("report %+v", rep)
	}
}

// TestInstanceAction_AcceptFailedPastGrace (CLI-2 AC4, D3): an order stuck
// in accept_failed past the grace exits 4 with its own code; the instance is
// not judged, and a recovery within the grace is followed.
func TestInstanceAction_AcceptFailedPastGrace(t *testing.T) {
	stuck := testutil.Reply(200, `{"orderId":"`+testutil.OperateOrderID+`","status":"accept_failed"}`)
	h, gw := commerce(t)
	h.configure = func(a *App) {
		a.mintID = func() uuid.UUID { return uuid.MustParse("00000000-0000-4000-8000-0000000e0001") }
		a.waitOptions = emma.WaitOptions{Interval: 2 * time.Millisecond, MaxInterval: 2 * time.Millisecond, AcceptFailedGrace: 30 * time.Millisecond}
		a.settleWindow = 40 * time.Millisecond
	}
	gw.On("GET", "{scope}/orders/"+testutil.OperateOrderID, stuck)
	r := h.run("instance", "reboot", testutil.VMID, "--yes", "--wait", "-o", "json")
	rep := parseReport(t, r.err)
	if r.code != exitcode.Timeout || rep.Code != "ORDER_ACCEPT_STALLED" || rep.Details["orderId"] != testutil.OperateOrderID || rep.Details["status"] != "accept_failed" {
		t.Fatalf("exit %d, report %+v", r.code, rep)
	}
	if !strings.Contains(rep.Error, "do not order again") || !strings.Contains(rep.Error, "emma order get "+testutil.OperateOrderID) {
		t.Errorf("message %s", rep.Error)
	}
	if strings.Contains(r.err, "INSTANCE_NOT_IN_TARGET_STATE") {
		t.Errorf("a stalled order is no state verdict: %s", r.err)
	}
	// accept_failed that recovers within the grace is followed to its end.
	h, gw = commerce(t)
	h.configure = func(a *App) {
		a.waitOptions = emma.WaitOptions{Interval: 2 * time.Millisecond, MaxInterval: 2 * time.Millisecond, AcceptFailedGrace: time.Minute}
		a.settleWindow = 40 * time.Millisecond
	}
	gw.On("GET", "{scope}/orders/"+testutil.OperateOrderID, testutil.Sequence(stuck, stuck, testutil.Reply(200, "order-operate-completed.json")))
	gw.On("GET", "{scope}/product-instances/"+testutil.VMID, testutil.Reply(200, "instance-vm-on.json"))
	if r := h.run("instance", "reboot", testutil.VMID, "--yes", "--wait"); r.code != 0 {
		t.Errorf("a recovery within the grace exits %d: %s", r.code, r.err)
	}
}

// TestApp_DefaultAcceptGrace (D3): with no override, an order is followed
// through accept_failed for 3 minutes before it is reported as stalled. Every
// wait (order wait, --wait, day-2 actions) reads its options here.
func TestApp_DefaultAcceptGrace(t *testing.T) {
	if got := (&App{}).waitOpts().AcceptFailedGrace; got != 3*time.Minute {
		t.Errorf("default accept grace %v, want 3m", got)
	}
	a := &App{waitOptions: emma.WaitOptions{AcceptFailedGrace: time.Second, Interval: time.Millisecond}}
	if got := a.waitOpts(); got.AcceptFailedGrace != time.Second || got.Interval != time.Millisecond {
		t.Errorf("an override must be kept: %+v", got)
	}
}

// TestDelete_UnknownOutcome (F3): a delete is a write. A
// 503 on it is OUTCOME_UNKNOWN with the id, and the message says how to check.
func TestDelete_UnknownOutcome(t *testing.T) {
	for _, tc := range []struct {
		kind, route, id string
		args            []string
	}{
		{"plan", "{scope}/deployment-plans/" + testutil.PlanID, testutil.PlanID, []string{"plan", "delete", testutil.PlanID, "--yes", "-o", "json"}},
		{"preset", "/v2/presets/" + presetID, presetID, []string{"preset", "delete", presetID, "--yes", "-o", "json"}},
	} {
		h, gw := commerce(t)
		gw.On("DELETE", tc.route, unavailable)
		r := h.run(tc.args...)
		rep := parseReport(t, r.err)
		if r.code != exitcode.Unknown || rep.Code != "OUTCOME_UNKNOWN" || rep.Details[tc.kind+"Id"] != tc.id {
			t.Fatalf("%s: exit %d, report %+v", tc.kind, r.code, rep)
		}
		for _, want := range []string{"may have been processed", "emma " + tc.kind + " get " + tc.id, "harmless", "404"} {
			if !strings.Contains(rep.Error, want) {
				t.Errorf("%s: message lacks %q: %s", tc.kind, want, rep.Error)
			}
		}
		if strings.Contains(rep.Error, "nothing was written") {
			t.Errorf("%s: a delete may have run: %s", tc.kind, rep.Error)
		}
		for _, f := range []string{"table", "json"} {
			h, gw := commerce(t)
			gw.On("DELETE", tc.route, unavailable)
			golden(t, tc.kind+"-delete-unknown."+f, h.run(tc.args[0], tc.args[1], tc.args[2], "--yes", "-o", f))
		}
		// 429 was refused before it ran: still "retrying is safe".
		h, gw = commerce(t)
		gw.On("DELETE", tc.route, testutil.Reply(429, `{"code":"TOO_MANY_REQUESTS","message":"slow"}`))
		if r := h.run(tc.args...); r.code != exitcode.Unknown || parseReport(t, r.err).Code == "OUTCOME_UNKNOWN" {
			t.Errorf("%s 429: exit %d %s", tc.kind, r.code, r.err)
		}
		// A refusal stays exit 2.
		h, gw = commerce(t)
		gw.On("DELETE", tc.route, testutil.Reply(404, `{"code":"NOT_FOUND","message":"gone"}`))
		if r := h.run(tc.args...); r.code != exitcode.APIRefusal {
			t.Errorf("%s 404: exit %d %s", tc.kind, r.code, r.err)
		}
	}
}

// TestDelete_RefusalIsNotUnknown: a delete the API answered (404, 403) was
// not left in doubt; the report is the refusal's, never "may have been
// processed".
func TestDelete_RefusalIsNotUnknown(t *testing.T) {
	for _, tc := range []struct {
		kind, route string
		args        []string
	}{
		{"plan", "{scope}/deployment-plans/" + testutil.PlanID, []string{"plan", "delete", testutil.PlanID, "--yes", "-o", "json"}},
		{"preset", "/v2/presets/" + presetID, []string{"preset", "delete", presetID, "--yes", "-o", "json"}},
	} {
		for status, want := range map[int]struct {
			exit int
			code string
		}{404: {exitcode.APIRefusal, "NOT_FOUND"}, 403: {exitcode.Auth, "FORBIDDEN"}} {
			h, gw := commerce(t)
			gw.On("DELETE", tc.route, testutil.Reply(status, fmt.Sprintf(`{"code":%q,"message":"refused"}`, want.code)))
			r := h.run(tc.args...)
			rep := parseReport(t, r.err)
			if r.code != want.exit || rep.Code != want.code {
				t.Errorf("%s %d: exit %d code %s, want %d %s", tc.kind, status, r.code, rep.Code, want.exit, want.code)
			}
			if rep.Code == "OUTCOME_UNKNOWN" || strings.Contains(rep.Error, "may have been processed") || rep.Details["planId"] != nil || rep.Details["presetId"] != nil {
				t.Errorf("%s %d: reported as unknown: %+v", tc.kind, status, rep)
			}
		}
	}
}

// TestApply_DropFailsWithUnknownDelete: apply saved a plan it cannot order
// (blocked), then the delete of that plan gets a 503. The refusal of the
// order still decides the exit code (2); the report says that the delete may
// have been processed and names the plan.
func TestApply_DropFailsWithUnknownDelete(t *testing.T) {
	h, gw := commerce(t)
	gw.On("POST", "{scope}/deployment-plans", testutil.Reply(201, "plan-blocked.json"))
	gw.On("DELETE", "{scope}/deployment-plans/"+testutil.BlockedPlanID, unavailable)
	r := h.run("apply", "-f", netFile, "--yes", "-o", "json")
	rep := parseReport(t, r.err)
	if r.code != exitcode.APIRefusal {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	for _, want := range []string{"emma plan delete " + testutil.BlockedPlanID, "may have been processed", "emma plan get " + testutil.BlockedPlanID} {
		if !strings.Contains(rep.Error, want) {
			t.Errorf("message lacks %q: %s", want, rep.Error)
		}
	}
	if n := len(gw.Requests("DELETE", "{scope}/deployment-plans/"+testutil.BlockedPlanID)); n != 1 {
		t.Errorf("%d delete calls", n)
	}
}
