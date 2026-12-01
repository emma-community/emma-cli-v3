package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// update rewrites the golden files: go test ./internal/cli -run Golden -update
var update = flag.Bool("update", false, "rewrite testdata/golden from the current output")

// commerce returns a harness whose credentials reach a fake gateway with the
// commerce happy path installed, minting predictable line ids and name
// suffixes and polling orders every few milliseconds.
func commerce(t *testing.T) (*harness, *testutil.Gateway) {
	t.Helper()
	gw := testutil.NewGateway(t)
	gw.Commerce()
	h := newHarness(t)
	h.env[emma.EnvAPIURL] = gw.URL()
	h.env[emma.EnvClientID] = testutil.ClientID
	h.env[emma.EnvClientSecret] = testutil.ClientSecret
	var n atomic.Int64
	h.configure = func(a *App) {
		a.mintID = func() uuid.UUID {
			return uuid.MustParse(fmt.Sprintf("00000000-0000-4000-8000-0000000e%04d", n.Add(1)))
		}
		a.randSuffix = func() string { return "a1b2c3" }
		a.waitOptions = emma.WaitOptions{Interval: 5 * time.Millisecond, MaxInterval: 5 * time.Millisecond}
	}
	return h, gw
}

// golden compares r with testdata/golden/name.golden, or writes it with
// -update.
func golden(t *testing.T, name string, r result) {
	t.Helper()
	got := fmt.Sprintf("exit: %d\n--- stdout\n%s--- stderr\n%s", r.code, r.out, r.err)
	path := filepath.Join("testdata", "golden", name+".golden")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden file (run with -update to accept):\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

// goldenCase is one command line, its golden file and its exit code.
type goldenCase struct {
	name  string
	args  []string
	code  int
	setup func(h *harness, gw *testutil.Gateway)
}

func runGolden(t *testing.T, cases []goldenCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, gw := commerce(t)
			if tc.setup != nil {
				tc.setup(h, gw)
			}
			r := h.run(tc.args...)
			if r.code != tc.code {
				t.Errorf("exit %d, want %d\nstdout %s\nstderr %s", r.code, tc.code, r.out, r.err)
			}
			golden(t, tc.name, r)
		})
	}
}

// formats returns one case per output format.
func formats(name string, code int, args []string, fs ...string) []goldenCase {
	out := make([]goldenCase, 0, len(fs))
	for _, f := range fs {
		out = append(out, goldenCase{name: name + "." + f, code: code, args: append(append([]string{}, args...), "-o", f)})
	}
	return out
}

func cases(groups ...[]goldenCase) []goldenCase {
	var out []goldenCase
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

const (
	netFile = "testdata/plans/network.yaml"
	planID  = testutil.PlanID
)

func TestGolden_Product(t *testing.T) {
	runGolden(t, cases(
		formats("product-list", 0, []string{"product", "list"}, "table", "json", "yaml", "name"),
		formats("product-get", 0, []string{"product", "get", "network"}, "table", "json", "name"),
		formats("product-get-unknown", exitcode.APIRefusal, []string{"product", "get", "nosuch"}, "table", "json"),
		formats("product-schema", 0, []string{"product", "schema", "virtual-machine"}, "table", "json", "yaml", "name"),
		formats("product-shapes", 0, []string{"product", "shapes", "virtual-machine", "-a", "cpuCount", "-a", "ramSizeMb", "--where", "cpuType=STANDARD"},
			"table", "json", "name"),
		formats("product-shapes-no-price-attrs", exitcode.Usage, []string{"product", "shapes", "network"}, "table"),
		formats("product-template-network", 0, []string{"product", "template", "network", "--name", "cli-net"}, "table", "json", "yaml", "name"),
		formats("product-template-vm-placed", 0, []string{"product", "template", "virtual-machine", "--provider", "aws", "--location", "af-south-1"},
			"table", "json"),
		formats("product-template-vm", 0, []string{"product", "template", "virtual-machine"}, "table"),
		formats("product-template-vm-template", 0, []string{"product", "template", "virtual-machine", "--provider", "AWS",
			"--location", "00000000-0000-4000-8000-000000000100", "--template", "36"}, "yaml"),
		formats("product-template-bad-location", exitcode.Usage, []string{"product", "template", "virtual-machine", "--provider", "AWS", "--location", "mars-1"},
			"table", "json"),
		formats("product-template-bad-provider", exitcode.Usage, []string{"product", "template", "virtual-machine", "--provider", "NOPE", "--location", "x"},
			"table"),
		formats("product-template-bad-template", exitcode.Usage, []string{"product", "template", "virtual-machine", "--provider", "AWS",
			"--location", "af-south-1", "--template", "999"}, "table"),
		formats("product-template-provider-alone", exitcode.Usage, []string{"product", "template", "virtual-machine", "--provider", "AWS"}, "table"),
	))
}

func TestGolden_Plan(t *testing.T) {
	blocked := func(_ *harness, gw *testutil.Gateway) {
		gw.On("POST", "{scope}/deployment-plans", testutil.Reply(201, "plan-blocked.json"))
		gw.On("GET", "{scope}/deployment-plans/"+planID, testutil.Reply(200, "plan-blocked.json"))
	}
	gone := func(_ *harness, gw *testutil.Gateway) {
		gw.On("GET", "{scope}/deployment-plans/"+planID, testutil.Reply(404, "plan-gone.json"))
	}
	tty := func(answer string) func(*harness, *testutil.Gateway) {
		return func(h *harness, _ *testutil.Gateway) { h.tty, h.stdin = true, answer }
	}
	runGolden(t, cases(
		formats("plan-check", 0, []string{"plan", "check", "-f", netFile}, "table", "json", "yaml", "name"),
		formats("plan-check-json-file", 0, []string{"plan", "check", "-f", "testdata/plans/network.json"}, "table"),
		formats("plan-check-placeholder", exitcode.Usage, []string{"plan", "check", "-f", "testdata/plans/placeholder.yaml"}, "table", "json"),
		formats("plan-check-typo", exitcode.Usage, []string{"plan", "check", "-f", "testdata/plans/typo.yaml"}, "table"),
		formats("plan-check-no-file", exitcode.Usage, []string{"plan", "check", "-f", "testdata/plans/nosuch.yaml"}, "table"),
		formats("plan-check-set-bad-index", exitcode.Usage, []string{"plan", "check", "-f", netFile, "--set", "products[3].attributes.name=x"}, "table", "json"),
		formats("plan-check-set-no-equals", exitcode.Usage, []string{"plan", "check", "-f", netFile, "--set", "name"}, "table"),
		formats("plan-check-set-bad-value", exitcode.Usage, []string{"plan", "check", "-f", netFile, "--set", "name=[x"}, "table"),
		formats("plan-check-set-into-scalar", exitcode.Usage, []string{"plan", "check", "-f", netFile, "--set", "name.first=x"}, "table"),
		formats("plan-check-set-bad-path", exitcode.Usage, []string{"plan", "check", "-f", netFile, "--set", "products[x]=1"}, "table"),
		formats("plan-create", 0, []string{"plan", "create", "-f", netFile}, "table", "json", "name"),
		[]goldenCase{{name: "plan-create-blocked.table", args: []string{"plan", "create", "-f", netFile}, setup: blocked}},
		formats("plan-get", 0, []string{"plan", "get", planID}, "table", "json", "yaml", "name"),
		formats("plan-get-not-uuid", exitcode.Usage, []string{"plan", "get", "plan-1"}, "table"),
		[]goldenCase{
			{name: "plan-get-gone.table", code: exitcode.APIRefusal, args: []string{"plan", "get", planID}, setup: gone},
			{name: "plan-get-gone.json", code: exitcode.APIRefusal, args: []string{"plan", "get", planID, "-o", "json"}, setup: gone},
		},
		formats("plan-list", 0, []string{"plan", "list", "--size", "5"}, "table", "json", "name"),
		formats("plan-list-bad-page", exitcode.Usage, []string{"plan", "list", "--page", "-1"}, "table"),
		formats("plan-delete", 0, []string{"plan", "delete", planID, "--yes"}, "table", "json", "name"),
		formats("plan-delete-no-tty", exitcode.Usage, []string{"plan", "delete", planID}, "table", "json"),
		[]goldenCase{
			{name: "plan-delete-tty-yes.table", args: []string{"plan", "delete", planID}, setup: tty("y\n")},
			{name: "plan-delete-tty-no.table", code: exitcode.Usage, args: []string{"plan", "delete", planID}, setup: tty("n\n")},
		},
	))
}

func TestGolden_Order(t *testing.T) {
	tty := func(answer string) func(*harness, *testutil.Gateway) {
		return func(h *harness, _ *testutil.Gateway) { h.tty, h.stdin = true, answer }
	}
	changed := func(answer string) func(*harness, *testutil.Gateway) {
		return func(h *harness, gw *testutil.Gateway) {
			if answer != "" {
				h.tty, h.stdin = true, answer
			}
			gw.On("POST", "{scope}/orders", testutil.Sequence(testutil.PlanChanged("plan-changed.json"), testutil.Reply(201, "order-accepted.json")))
		}
	}
	failed := func(_ *harness, gw *testutil.Gateway) {
		gw.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Sequence(
			testutil.Reply(200, "order-status-accepted.json"), testutil.Reply(200, "order-status-failed.json")))
	}
	running := func(_ *harness, gw *testutil.Gateway) {
		gw.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Reply(200, "order-status-accepted.json"))
	}
	unknown := func(_ *harness, gw *testutil.Gateway) {
		gw.On("POST", "{scope}/orders", testutil.Reply(503, `{"code":"UNAVAILABLE","message":"broker unavailable"}`))
	}
	blocked := func(_ *harness, gw *testutil.Gateway) {
		gw.On("POST", "{scope}/deployment-plans", testutil.Reply(201, "plan-blocked.json"))
		gw.On("GET", "{scope}/deployment-plans/"+planID, testutil.Reply(200, "plan-blocked.json"))
	}
	apply := []string{"apply", "-f", netFile}
	order := []string{"plan", "order", planID}
	with := func(base []string, more ...string) []string { return append(append([]string{}, base...), more...) }
	runGolden(t, cases(
		formats("plan-order", 0, with(order, "--yes"), "table", "json", "name"),
		formats("plan-order-wait", 0, with(order, "--yes", "--wait"), "table", "json"),
		formats("plan-order-token", 0, with(order, "--yes", "--projection-token", "fixture-token-v1"), "table"),
		formats("plan-order-no-tty", exitcode.Usage, order, "table", "json"),
		[]goldenCase{
			{name: "plan-order-tty-yes.table", args: order, setup: tty("y\n")},
			{name: "plan-order-tty-yes.json", args: with(order, "-o", "json"), setup: tty("y\n")},
			{name: "plan-order-blocked.json", code: exitcode.APIRefusal, args: with(order, "--yes", "-o", "json"), setup: blocked},
			// 409: the plan changed between the confirmation and the order.
			{name: "plan-order-changed-tty-yes.table", args: order, setup: changed("y\ny\n")},
			{name: "plan-order-changed-tty-no.table", code: exitcode.Usage, args: order, setup: changed("y\nn\n")},
			{name: "plan-order-changed-yes.table", code: exitcode.APIRefusal, args: with(order, "--yes"), setup: changed("")},
			{name: "plan-order-changed-yes.json", code: exitcode.APIRefusal, args: with(order, "--yes", "-o", "json"), setup: changed("")},
			{name: "plan-order-changed-tty-and-yes.table", code: exitcode.APIRefusal, args: with(order, "--yes"), setup: changed("y\n")},
		},
		formats("apply", 0, with(apply, "--yes"), "table", "json", "name"),
		formats("apply-wait", 0, with(apply, "--yes", "--wait"), "table", "json", "yaml"),
		formats("apply-dry-run", 0, with(apply, "--dry-run"), "table", "json"),
		formats("apply-no-tty", exitcode.Usage, apply, "table", "json"),
		[]goldenCase{
			{name: "apply-tty-yes.table", args: apply, setup: tty("y\n")},
			{name: "apply-tty-no.table", code: exitcode.Usage, args: apply, setup: tty("n\n")},
			{name: "apply-blocked.table", code: exitcode.APIRefusal, args: with(apply, "--yes"), setup: blocked},
			{name: "apply-blocked.json", code: exitcode.APIRefusal, args: with(apply, "--yes", "-o", "json"), setup: blocked},
			{name: "apply-changed-tty-yes.table", args: with(apply, "--wait"), setup: changed("y\ny\n")},
			{name: "apply-changed-yes.json", code: exitcode.APIRefusal, args: with(apply, "--yes", "-o", "json"), setup: changed("")},
			{name: "apply-failed.table", code: exitcode.OrderFailed, args: with(apply, "--yes", "--wait"), setup: failed},
			{name: "apply-failed.json", code: exitcode.OrderFailed, args: with(apply, "--yes", "--wait", "-o", "json"), setup: failed},
			{name: "apply-timeout.table", code: exitcode.Timeout, args: with(apply, "--yes", "--wait", "--timeout", "40ms"), setup: running},
			{name: "apply-timeout.json", code: exitcode.Timeout, args: with(apply, "--yes", "--wait", "--timeout", "40ms", "-o", "json"), setup: running},
			{name: "apply-unknown.table", code: exitcode.Unknown, args: with(apply, "--yes", "--wait"), setup: unknown},
			{name: "apply-unknown.json", code: exitcode.Unknown, args: with(apply, "--yes", "--wait", "-o", "json"), setup: unknown},
		},
	))
}

// TestApply_DeletesUnorderedPlan checks that apply deletes the plan it saved
// when the plan cannot be ordered or the user declines, and keeps it when
// the order went ahead or the plan changed under --yes.
func TestApply_DeletesUnorderedPlan(t *testing.T) {
	for _, tc := range []struct {
		name    string
		plan    string
		tty     bool
		stdin   string
		args    []string
		deleted string
	}{
		{"blocked", "plan-blocked.json", false, "", []string{"--yes"}, testutil.BlockedPlanID},
		{"declined", "plan-created.json", true, "n\n", nil, testutil.PlanID},
		{"ordered", "plan-created.json", false, "", []string{"--yes"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gw := commerce(t)
			h.tty, h.stdin = tc.tty, tc.stdin
			gw.On("POST", "{scope}/deployment-plans", testutil.Reply(201, tc.plan))
			h.run(append([]string{"apply", "-f", netFile}, tc.args...)...)
			for _, id := range []string{testutil.PlanID, testutil.BlockedPlanID} {
				n := len(gw.Requests("DELETE", "{scope}/deployment-plans/"+id))
				if want := id == tc.deleted; (n == 1) != want || n > 1 {
					t.Errorf("DELETE %s: %d calls, want deleted=%v", id, n, want)
				}
			}
		})
	}
	h, gw := commerce(t)
	gw.On("DELETE", "{scope}/deployment-plans/"+testutil.BlockedPlanID, testutil.Reply(500, `{"code":"BOOM","message":"down"}`))
	gw.On("POST", "{scope}/deployment-plans", testutil.Reply(201, "plan-blocked.json"))
	r := h.run("apply", "-f", netFile, "--yes")
	if r.code != exitcode.APIRefusal || !strings.Contains(r.err, "emma plan delete "+testutil.BlockedPlanID) {
		t.Errorf("failed delete: %d %s", r.code, r.err)
	}
}

// TestPlanCheck_RequestBody checks what plan check sends: the --set
// overrides applied, the attribute map turned into the SDK's list, a minted
// line id and a default CREATE.
func TestPlanCheck_RequestBody(t *testing.T) {
	h, gw := commerce(t)
	r := h.run("plan", "check", "-f", netFile, "--set", "name=renamed", "--set", "products[0].attributes.mtu=9000",
		"--set", `products[0].attributes.description="007"`, "--set", "products[0].attributes.tags=[a, b]", "--set", "products[0].quantity=2")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	reqs := gw.Requests("POST", "{scope}/deployment-plan-checks")
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	want := `{"name":"renamed","products":[{"attributes":[{"attributeKey":"description","value":"007"},` +
		`{"attributeKey":"mtu","value":9000},{"attributeKey":"name","value":"cli-net"},{"attributeKey":"tags","value":["a","b"]}],` +
		`"ephemeralId":"00000000-0000-4000-8000-0000000e0001","operationType":"CREATE","productKey":"network","quantity":2}]}`
	if got := strings.TrimSpace(reqs[0].Body); got != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
}

// TestTemplateCheckRoundTrip prints a template, saves it, and checks it: the
// file template writes is a file plan check accepts, in every format.
func TestTemplateCheckRoundTrip(t *testing.T) {
	for _, f := range []string{"table", "yaml", "json"} {
		t.Run(f, func(t *testing.T) {
			h, gw := commerce(t)
			r := h.run("product", "template", "network", "--name", "round-trip", "-o", f)
			if r.code != 0 {
				t.Fatalf("template: %d %s", r.code, r.err)
			}
			path := filepath.Join(t.TempDir(), "plan."+f)
			if err := os.WriteFile(path, []byte(r.out), 0o600); err != nil {
				t.Fatal(err)
			}
			if r := h.run("plan", "check", "-f", path, "-o", "json"); r.code != 0 {
				t.Fatalf("check: %d %s", r.code, r.err)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(gw.Requests("POST", "{scope}/deployment-plan-checks")[0].Body), &body); err != nil {
				t.Fatal(err)
			}
			line := body["products"].([]any)[0].(map[string]any)
			if body["name"] != "round-trip" || line["productKey"] != "network" || line["operationType"] != "CREATE" {
				t.Errorf("body %v", body)
			}
		})
	}
	// A template with a placeholder is refused until it is set.
	h, gw := commerce(t)
	r := h.run("product", "template", "virtual-machine", "--provider", "AWS", "--location", "af-south-1", "-o", "yaml")
	path := filepath.Join(t.TempDir(), "vm.yaml")
	if err := os.WriteFile(path, []byte(r.out), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := h.run("plan", "check", "-f", path); r.code != exitcode.Usage || !strings.Contains(r.err, "is still the placeholder") {
		t.Fatalf("placeholder: %d %s", r.code, r.err)
	}
	r = h.run("plan", "check", "-f", path, "--set", "products[0].attributes.providerAccountId=acc-1",
		"--set", "products[0].attributes.cpuCount=2", "--set", "products[0].attributes.ramSizeMb=4096")
	if r.code != 0 {
		t.Fatalf("set: %d %s", r.code, r.err)
	}
	if n := len(gw.Requests("POST", "{scope}/deployment-plan-checks")); n != 1 {
		t.Errorf("%d checks", n)
	}
}

// TestPlanFileFromStdin reads the plan file from stdin with -f -.
func TestPlanFileFromStdin(t *testing.T) {
	h, _ := commerce(t)
	b, err := os.ReadFile(netFile)
	if err != nil {
		t.Fatal(err)
	}
	h.stdin = string(b)
	if r := h.run("plan", "check", "-f", "-", "-o", "name"); r.code != 0 || r.out != "sdk-b4-live\n" {
		t.Errorf("%d %q %s", r.code, r.out, r.err)
	}
}

// TestShapes_DefaultAttributes combines the price-defining attributes when
// none is named.
func TestShapes_DefaultAttributes(t *testing.T) {
	h, gw := commerce(t)
	if r := h.run("product", "shapes", "virtual-machine", "-o", "name"); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	body := gw.Requests("POST", "{scope}/attribute-combinations")[0].Body
	if !strings.Contains(body, `"attributeKeys":["cpuCount","ramSizeMb"]`) {
		t.Errorf("body %s", body)
	}
	if r := h.run("product", "shapes", "virtual-machine", "--where", "cpuCount"); r.code != exitcode.Usage {
		t.Errorf("--where without =: %d", r.code)
	}
	if r := h.run("product", "shapes", "virtual-machine", "--where", "cpuCount=[2"); r.code != exitcode.Usage {
		t.Errorf("--where bad value: %d", r.code)
	}
}

// TestWritesNeedCredentials checks that every new command fails with exit 6
// before any API call when there are no credentials.
func TestWritesNeedCredentials(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"product", "list"}, {"product", "get", "network"}, {"product", "schema", "network"},
		{"product", "shapes", "network"}, {"product", "template", "network"},
		{"plan", "check", "-f", netFile}, {"plan", "create", "-f", netFile}, {"plan", "get", planID},
		{"plan", "list"}, {"plan", "delete", planID, "--yes"}, {"plan", "order", planID},
		{"apply", "-f", netFile, "--yes"},
	} {
		if r := h.run(args...); r.code != exitcode.Auth {
			t.Errorf("%v: exit %d %s", args, r.code, r.err)
		}
	}
}

// TestCommands_APIRefusals checks that every new command passes an API
// refusal through with exit 2, wherever in its flow the refusal comes.
func TestCommands_APIRefusals(t *testing.T) {
	refuse := testutil.Reply(400, `{"code":"BAD_REQUEST","message":"refused"}`)
	tests := []struct {
		route [2]string
		args  []string
	}{
		{[2]string{"GET", "/v2/products"}, []string{"product", "list"}},
		{[2]string{"GET", "/v2/products/virtual-machine"}, []string{"product", "schema", "virtual-machine"}},
		{[2]string{"GET", "/v2/products/virtual-machine"}, []string{"product", "shapes", "virtual-machine"}},
		{[2]string{"POST", "{scope}/attribute-combinations"}, []string{"product", "shapes", "virtual-machine", "-a", "cpuCount"}},
		{[2]string{"GET", "/v2/products/virtual-machine"}, []string{"product", "template", "virtual-machine"}},
		{[2]string{"GET", "/v2/orderable-locations"}, []string{"product", "template", "virtual-machine", "--provider", "AWS", "--location", "af-south-1"}},
		{[2]string{"GET", "/v2/orderable-templates"}, []string{"product", "template", "virtual-machine", "--provider", "AWS", "--location", "af-south-1"}},
		{[2]string{"POST", "{scope}/deployment-plan-checks"}, []string{"plan", "check", "-f", netFile}},
		{[2]string{"POST", "{scope}/deployment-plans"}, []string{"plan", "create", "-f", netFile}},
		{[2]string{"POST", "{scope}/deployment-plans"}, []string{"apply", "-f", netFile, "--yes"}},
		{[2]string{"GET", "{scope}/deployment-plans"}, []string{"plan", "list"}},
		{[2]string{"DELETE", "{scope}/deployment-plans/" + planID}, []string{"plan", "delete", planID, "--yes"}},
		{[2]string{"GET", "{scope}/deployment-plans/" + planID}, []string{"plan", "order", planID, "--yes"}},
		{[2]string{"POST", "{scope}/orders"}, []string{"plan", "order", planID, "--yes"}},
		{[2]string{"GET", "{scope}/orders/" + testutil.OrderID}, []string{"plan", "order", planID, "--yes", "--wait"}},
	}
	for _, tc := range tests {
		h, gw := commerce(t)
		gw.On(tc.route[0], tc.route[1], refuse)
		if r := h.run(tc.args...); r.code != exitcode.APIRefusal {
			t.Errorf("%v with %v refused: exit %d %s", tc.args, tc.route, r.code, r.err)
		}
	}
	for _, args := range [][]string{{"product", "list", "--size", "0"}, {"product", "shapes", "network", "--page", "-1"}, {"plan", "order", "x"},
		{"plan", "delete", "x", "--yes"}, {"apply", "-f", "testdata/plans/nosuch.yaml", "--yes"}, {"plan", "create", "-f", "testdata/plans/typo.yaml"},
		{"product", "template", "network", "--template", "3"}} {
		h, _ := commerce(t)
		if r := h.run(args...); r.code != exitcode.Usage {
			t.Errorf("%v: exit %d %s", args, r.code, r.err)
		}
	}
}

// TestPlanOrder_ChangedWithoutPlan re-reads the plan when the 409 carries
// none, and gives up after the plan changed too often.
func TestPlanOrder_ChangedWithoutPlan(t *testing.T) {
	h, gw := commerce(t)
	h.tty, h.stdin = true, "y\ny\ny\ny\ny\n"
	bare := testutil.Reply(409, `{"code":"CONFLICT","message":"reconfirm","details":{"reason":"ERR_PLAN_CHANGED_RECONFIRM"}}`)
	gw.On("POST", "{scope}/orders", bare)
	r := h.run("plan", "order", planID)
	if r.code != exitcode.APIRefusal || !strings.Contains(r.err, "changed 4 times while ordering") {
		t.Errorf("give up: %d %s", r.code, r.err)
	}
	if n := len(gw.Requests("POST", "{scope}/orders")); n != 4 {
		t.Errorf("%d orders placed, want 4", n)
	}
	// Each round sends the new token under a new idempotency key.
	h, gw = commerce(t)
	h.tty, h.stdin = true, "y\ny\n"
	gw.On("POST", "{scope}/orders", testutil.Sequence(testutil.PlanChanged("plan-changed.json"), testutil.Reply(201, "order-accepted.json")))
	if r := h.run("plan", "order", planID); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	reqs := gw.Requests("POST", "{scope}/orders")
	if len(reqs) != 2 || !strings.Contains(reqs[0].Body, "fixture-token-v1") || !strings.Contains(reqs[1].Body, "fixture-token-v2") {
		t.Errorf("tokens %v", reqs)
	}
	// The re-read fails: both errors are reported.
	h, gw = commerce(t)
	h.tty, h.stdin = true, "y\n"
	gw.On("POST", "{scope}/orders", bare)
	gw.On("GET", "{scope}/deployment-plans/"+planID, testutil.Sequence(testutil.Reply(200, "plan-created.json"), testutil.Reply(404, "plan-gone.json")))
	if r := h.run("plan", "order", planID); r.code != exitcode.APIRefusal || !strings.Contains(r.err, "the plan does not exist") {
		t.Errorf("re-read: %d %s", r.code, r.err)
	}
	// The changed plan cannot be ordered.
	h, gw = commerce(t)
	h.tty, h.stdin = true, "y\n"
	gw.On("POST", "{scope}/orders", testutil.PlanChanged("plan-blocked.json"))
	if r := h.run("plan", "order", planID); r.code != exitcode.APIRefusal || !strings.Contains(r.err, "cannot be ordered") {
		t.Errorf("blocked: %d %s", r.code, r.err)
	}
}

func TestPlanInfo_Rows(t *testing.T) {
	two, closure, delta := 2, broker.PlanProductOriginCLOSURE, 3.0
	key, attr, reason := "network", "name", "over budget"
	p := planInfo{
		name:     "p",
		products: []broker.PlanProduct{{ProductKey: "vpc", Quantity: &two, Origin: &closure}},
		blockers: []broker.PlanBlocker{
			{BlockerKind: "ATTRIBUTE_ABSENT", ProductKey: &key, AttributeKey: &attr, Message: "m1"},
			{BlockerKind: "ATTRIBUTE_ABSENT", AttributeKey: &attr, Message: "m2"},
		},
		lastPrice: &broker.PlanLastPrice{Currency: "EUR", MonthlyAmount: 1.5, Confidence: "EXACT", PricedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		money:     &broker.MoneyLimitVerdict{Status: "BREACHED", Reason: &reason},
	}
	got := fmt.Sprint(p.rows())
	for _, want := range []string{"[Price: EUR 1.50/month (EXACT, last priced 2026-01-02T03:04:05Z)]", "[Limits: unknown]",
		"[Money limits: BREACHED: over budget]", "[Added: vpc ×2 (closure)]", "[Blocker: ATTRIBUTE_ABSENT network.name: m1]",
		"[Blocker: ATTRIBUTE_ABSENT name: m2]", "[Orderable: no (2 blockers)]"} {
		if !strings.Contains(got, want) {
			t.Errorf("rows lack %s: %s", want, got)
		}
	}
	p.lastPrice, p.money = nil, nil
	five := 5.0
	p.projection = &broker.DeploymentPlanProjection{CostDelta: &broker.CostDelta{Currency: "EUR", ProposedMonthlyAmount: &five, DeltaMonthlyAmount: &delta, Confidence: "ESTIMATED"}}
	got = fmt.Sprint(p.rows())
	for _, want := range []string{"[Price: EUR 5.00/month (ESTIMATED), change +3.00]", "[Money limits: unknown]", "[Limits: unknown]"} {
		if !strings.Contains(got, want) {
			t.Errorf("rows lack %s: %s", want, got)
		}
	}
	p.projection = nil
	if got := p.price(); got != "unknown" {
		t.Errorf("price %q", got)
	}
	b := broker.LimitHeadroom{LimitKey: "ram"}
	if got := breachText(b); got != "ram" {
		t.Errorf("breach %q", got)
	}
	o := OrderResult{Order: &emma.Order{}, Progress: &emma.OrderProgress{Status: "completed"}}
	if v := o.view(); len(v.Rows) != 3 {
		t.Errorf("rows %v", v.Rows)
	}
}

func TestShapeAttributes(t *testing.T) {
	yes := true
	def := func(key, typ string, priced bool) broker.ProductAttributeDefinition {
		d := broker.ProductAttributeDefinition{AttributeKey: key, ValueType: typ}
		if priced {
			d.IsPriceDefining = &yes
		}
		return d
	}
	d := &emma.ProductDetail{Attributes: []broker.ProductAttributeDefinition{def("type", "string", true), def("note", "string", false)}}
	if got := shapeAttributes(d); fmt.Sprint(got) != "[type]" {
		t.Errorf("no numeric: %v", got)
	}
	for i := range 10 {
		d.Attributes = append(d.Attributes, def(fmt.Sprint("n", i), "integer", true))
	}
	if got := shapeAttributes(d); len(got) != maxShapeAttributes || got[0] != "n0" {
		t.Errorf("capped: %v", got)
	}
}
