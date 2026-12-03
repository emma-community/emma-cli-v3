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
	"sync/atomic"
	"syscall"
	"testing"
	"time"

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
	if r := h.run("preset", "create", "-f", "testdata/presets/network.yaml"); r.code == 0 {
		t.Errorf("scope failure: exit 0")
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
