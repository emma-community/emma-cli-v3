package cli

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

const forbidden = `{"code":"FORBIDDEN","message":"Missing permission ORDER_PRODUCTS"}`

func TestGolden_Lookups(t *testing.T) {
	deny := func(method, path string) func(*harness, *testutil.Gateway) {
		return func(_ *harness, gw *testutil.Gateway) { gw.On(method, path, testutil.Reply(403, forbidden)) }
	}
	refuse := func(method, path string) func(*harness, *testutil.Gateway) {
		return func(_ *harness, gw *testutil.Gateway) {
			gw.On(method, path, testutil.Reply(400, `{"code":"BAD_REQUEST","message":"refused","details":{"reason":"ERR_TEST"}}`))
		}
	}
	types := []string{"product", "types", "virtual-machine", "--provider", "aws", "--location", "af-south-1"}
	runGolden(t, cases(
		formats("provider-accounts", 0, []string{"provider", "accounts"}, "table", "json", "yaml", "name"),
		[]goldenCase{
			{name: "provider-accounts-forbidden.table", code: exitcode.Auth, args: []string{"provider", "accounts"},
				setup: deny("GET", "{scope}/orderable-providers")},
			{name: "provider-accounts-forbidden.json", code: exitcode.Auth, args: []string{"provider", "accounts", "-o", "json"},
				setup: deny("POST", "{scope}/configuration-resolutions")},
			{name: "provider-accounts-refused.json", code: exitcode.APIRefusal, args: []string{"provider", "accounts", "-o", "json"},
				setup: refuse("POST", "{scope}/configuration-resolutions")},
		},
		formats("product-types", 0, types, "table", "json", "name"),
		formats("product-types-no-location", exitcode.Usage, []string{"product", "types", "virtual-machine", "--provider", "AWS"}, "table"),
		formats("product-types-bad-location", exitcode.Usage, []string{"product", "types", "virtual-machine", "--provider", "AWS", "--location", "mars-1"}, "table"),
		formats("product-types-network", exitcode.Usage, []string{"product", "types", "network", "--provider", "AWS", "--location", "af-south-1"}, "table"),
		[]goldenCase{{name: "product-types-forbidden.json", code: exitcode.Auth, args: append(types, "-o", "json"),
			setup: deny("POST", "{scope}/attribute-combinations")}},
		formats("product-cheapest", 0, []string{"product", "cheapest", "virtual-machine"}, "table", "json", "yaml", "name"),
		formats("product-cheapest-limit", 0, []string{"product", "cheapest", "virtual-machine", "--limit", "2"}, "table"),
		formats("product-cheapest-standard", 0, []string{"product", "cheapest", "virtual-machine", "--cpu-type", "standard", "--cpu", "2",
			"--ram", "8192", "--provider", "gcp", "--location", "europe-west1"}, "table"),
		formats("product-cheapest-per-place", 0, []string{"product", "cheapest", "virtual-machine", "--per-place", "3"}, "table", "json", "name"),
		formats("product-cheapest-per-place-limit", 0, []string{"product", "cheapest", "virtual-machine", "--per-place", "2", "--limit", "5"}, "table"),
		formats("product-cheapest-bad-per-place", exitcode.Usage, []string{"product", "cheapest", "virtual-machine", "--per-place", "11"}, "table"),
		formats("product-cheapest-bad-cpu", exitcode.Usage, []string{"product", "cheapest", "virtual-machine", "--cpu", "0"}, "table"),
		formats("product-cheapest-network-cpu", exitcode.Usage, []string{"product", "cheapest", "network", "--cpu", "2"}, "table"),
		formats("product-cheapest-network-cpu-type", exitcode.Usage, []string{"product", "cheapest", "network", "--cpu-type", "HPC"}, "table"),
		formats("product-cheapest-bad-cpu-type", exitcode.Usage, []string{"product", "cheapest", "virtual-machine", "--cpu-type", "turbo"}, "table"),
		[]goldenCase{
			{name: "product-cheapest-refused.json", code: exitcode.APIRefusal, args: []string{"product", "cheapest", "virtual-machine", "-o", "json"},
				setup: refuse("POST", "{scope}/prices")},
			{name: "product-cheapest-forbidden.table", code: exitcode.Auth, args: []string{"product", "cheapest", "virtual-machine"},
				setup: deny("POST", "{scope}/prices")},
		},
	))
}

// TestProviderAccounts_Request checks the lookup (the SDK's): one machine
// line per orderable connector, only its connectorName fixed.
func TestProviderAccounts_Request(t *testing.T) {
	h, gw := commerce(t)
	if r := h.run("provider", "accounts", "-o", "name"); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	reqs := gw.Requests("POST", "{scope}/configuration-resolutions")
	if len(reqs) != 1 {
		t.Fatalf("%d resolutions", len(reqs))
	}
	var body emma.ConfigurationRequest
	if err := json.Unmarshal([]byte(reqs[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	var conns []string
	for i, a := range deref(body.Attributes) {
		if a.AttributeKey != "connectorName" || a.Mode != "FIXED" || a.EphemeralId != body.Products[i].EphemeralId ||
			body.Products[i].ProductKey != "virtual-machine" {
			t.Errorf("attribute %d: %+v of %+v", i, a, body.Products[i])
		}
		conns = append(conns, a.Value.(string))
	}
	if want := []string{"aws", "azure", "gcp", "megaport", "ovh"}; !slices.Equal(conns, want) {
		t.Errorf("connectors %v, want %v", conns, want)
	}
}

// TestProductTypes_Request checks the combination asked: the compute type
// and the shape it implies, at the location's provider and data centre.
func TestProductTypes_Request(t *testing.T) {
	h, gw := commerce(t)
	if r := h.run("product", "types", "virtual-machine", "--provider", "aws", "--location", "00000000-0000-4000-8000-000000000100"); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	body := gw.Requests("POST", "{scope}/attribute-combinations")[0].Body
	for _, want := range []string{`"attributeKeys":["providerComputeType","cpuType","cpuCount","ramSizeMb"]`,
		`"attributeKey":"providerCode"`, `"value":"AWS"`, `"attributeKey":"dataCenterName"`, `"value":"af-south-1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
}

// priceLine is what TestProductCheapest_Requests reads of a price line.
type priceLine struct {
	EphemeralID string `json:"ephemeralId"`
	ProductKey  string `json:"productKey"`
	Attributes  []struct {
		AttributeKey string `json:"attributeKey"`
		Value        any    `json:"value"`
	} `json:"attributes"`
	Parents []struct {
		ParentEphemeralID string `json:"parentEphemeralId"`
	} `json:"parents"`
}

// TestProductCheapest_Requests checks the price requests: the machine and
// the volume the platform creates with it, linked as its parent, once per
// CPU type, bounded by --provider and --location.
func TestProductCheapest_Requests(t *testing.T) {
	h, gw := commerce(t)
	if r := h.run("product", "cheapest", "virtual-machine", "--provider", "aws", "--location", "af-south-1", "--ram", "4096"); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.err)
	}
	reqs := gw.Requests("POST", "{scope}/prices")
	if len(reqs) != 3 {
		t.Fatalf("%d price requests, want one per CPU type", len(reqs))
	}
	var cpuTypes []string
	for _, req := range reqs {
		var body struct {
			Products   []priceLine `json:"products"`
			Candidates struct {
				ProviderCodes []string `json:"providerCodes"`
				LocationCodes []string `json:"locationCodes"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal([]byte(req.Body), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Products) != 2 || body.Products[0].ProductKey != "virtual-machine" || body.Products[1].ProductKey != "volume" ||
			len(body.Products[1].Parents) != 1 || body.Products[1].Parents[0].ParentEphemeralID != body.Products[0].EphemeralID {
			t.Fatalf("lines: %s", req.Body)
		}
		vals := map[string]any{}
		for _, a := range body.Products[0].Attributes {
			vals[a.AttributeKey] = a.Value
		}
		if vals["cpuCount"] != float64(1) || vals["ramSizeMb"] != float64(4096) || vals["providerComputeType"] != nil {
			t.Errorf("machine values %v", vals)
		}
		cpuTypes = append(cpuTypes, vals["cpuType"].(string))
		if !slices.Equal(body.Candidates.ProviderCodes, []string{"AWS"}) || !slices.Equal(body.Candidates.LocationCodes, []string{"af-south-1"}) {
			t.Errorf("candidates %+v", body.Candidates)
		}
		if strings.Contains(req.Body, "<required") {
			t.Errorf("a placeholder was sent: %s", req.Body)
		}
	}
	slices.Sort(cpuTypes)
	if !slices.Equal(cpuTypes, []string{"HPC", "SHARED", "STANDARD"}) {
		t.Errorf("cpu types %v", cpuTypes)
	}
	for _, req := range reqs {
		if strings.Contains(req.Body, `"perPlace":`) && !strings.Contains(req.Body, `"perPlace":null`) {
			t.Errorf("perPlace sent without --per-place: %s", req.Body)
		}
	}
	h, gw = commerce(t)
	if r := h.run("product", "cheapest", "virtual-machine", "--per-place", "4"); r.code != 0 {
		t.Fatalf("--per-place: %d %s", r.code, r.err)
	}
	for _, req := range gw.Requests("POST", "{scope}/prices") {
		if !strings.Contains(req.Body, `"perPlace":4`) {
			t.Errorf("perPlace not sent: %s", req.Body)
		}
	}
	h, _ = commerce(t)
	if r := h.run("product", "cheapest", "virtual-machine", "--cpu-type", "hpc"); r.code != 0 || r.out != "No items found.\n" {
		t.Errorf("no HPC variant: %d %q %s", r.code, r.out, r.err)
	}
	if r := h.run("product", "cheapest", "nosuch"); r.code != exitcode.APIRefusal {
		t.Errorf("unknown product: %d", r.code)
	}
}

// vmResolution answers the machine's configuration resolution with the
// fixture, its providerAccountId changed by edit.
func vmResolution(t *testing.T, edit func(cfg map[string]any)) http.HandlerFunc {
	t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal(testutil.Fixture("configuration-resolution-vm.json"), &cfg); err != nil {
		t.Fatal(err)
	}
	edit(cfg)
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return testutil.Reply(200, string(b))
}

// dropRootAccount removes the machine line's derived providerAccountId.
func dropRootAccount(cfg map[string]any) {
	var auto []any
	for _, a := range cfg["autoResolvedAttributes"].([]any) {
		m := a.(map[string]any)
		if m["attributeKey"] == "providerAccountId" && m["ephemeralId"] == "00000000-0000-4000-8000-0000000e0001" {
			continue
		}
		auto = append(auto, a)
	}
	cfg["autoResolvedAttributes"] = auto
}

// TestTemplate_Accounts covers the provider account of a template's
// machine: open with candidates in the resolution, the placeholder names
// them; not answered, the account lookup fills it (one account) or names
// the candidates (several).
func TestTemplate_Accounts(t *testing.T) {
	vm := []string{"product", "template", "virtual-machine", "--provider", "AWS", "--location", "af-south-1"}
	t.Run("open", func(t *testing.T) {
		h, gw := commerce(t)
		gw.On("POST", "{scope}/configuration-resolutions", vmResolution(t, func(cfg map[string]any) {
			dropRootAccount(cfg)
			cfg["openAttributes"] = append(cfg["openAttributes"].([]any), map[string]any{
				"ephemeralId": "00000000-0000-4000-8000-0000000e0001", "attributeKey": "providerAccountId", "displayName": "Provider Account",
				"isMandatory": true, "isPriceDefining": false, "isDisabled": false,
				"permittedValues": []string{"00000000-0000-4000-8000-000000000701", "00000000-0000-4000-8000-000000000705"}})
		}))
		r := h.run(vm...)
		golden(t, "product-template-vm-accounts-open.table", r)
		if n := len(gw.Requests("POST", "{scope}/configuration-resolutions")); n != 1 {
			t.Errorf("%d resolutions: the open account named its candidates, no lookup needed", n)
		}
	})
	t.Run("lookup", func(t *testing.T) {
		h, gw := commerce(t)
		gw.On("POST", "{scope}/configuration-resolutions", testutil.Sequence(vmResolution(t, dropRootAccount),
			testutil.AccountResolution(testutil.Accounts)))
		r := h.run(append(vm, "-o", "json")...)
		if r.code != 0 || !strings.Contains(r.out, `"providerAccountId": "00000000-0000-4000-8000-000000000701"`) {
			t.Errorf("%d %s %s", r.code, r.out, r.err)
		}
		reqs := gw.Requests("POST", "{scope}/configuration-resolutions")
		if len(reqs) != 2 || !strings.Contains(reqs[1].Body, `"value":"aws"`) {
			t.Errorf("lookup: %+v", reqs)
		}
		h, gw = commerce(t)
		gw.On("POST", "{scope}/configuration-resolutions", testutil.Sequence(vmResolution(t, dropRootAccount),
			testutil.AccountResolution(map[string][]string{"aws": {"00000000-0000-4000-8000-000000000701", "00000000-0000-4000-8000-000000000705"}})))
		golden(t, "product-template-vm-accounts-lookup.table", h.run(vm...))
		h, gw = commerce(t)
		gw.On("POST", "{scope}/configuration-resolutions", testutil.Sequence(vmResolution(t, dropRootAccount),
			testutil.Reply(403, forbidden)))
		if r := h.run(vm...); r.code != exitcode.Auth {
			t.Errorf("lookup refused: %d %s", r.code, r.err)
		}
		h, gw = commerce(t)
		gw.On("GET", "{scope}/orderable-providers", testutil.Reply(200, `{"providers":[{"providerCode":"GCP","connectorNames":["gcp"],"accountRequired":true}]}`))
		gw.On("POST", "{scope}/configuration-resolutions", testutil.Sequence(vmResolution(t, dropRootAccount),
			testutil.AccountResolution(testutil.Accounts)))
		if r := h.run(vm...); r.code != 0 || !strings.Contains(r.out, "providerAccountId: '<required: string>'") {
			t.Errorf("connector not orderable: %d %s", r.code, r.out)
		}
		h, gw = commerce(t)
		gw.On("POST", "{scope}/configuration-resolutions", testutil.Sequence(vmResolution(t, dropRootAccount),
			testutil.AccountResolution(map[string][]string{})))
		if r := h.run(vm...); r.code != 0 || !strings.Contains(r.out, "providerAccountId: '<required: string>'") {
			t.Errorf("no account: %d %s", r.code, r.out)
		}
	})
}

// TestLookups_Exits checks the lookups' exit codes wherever in their flow
// the failure comes: no credentials (6), a refusal (2).
func TestLookups_Exits(t *testing.T) {
	h := newHarness(t)
	lookups := [][]string{{"provider", "accounts"}, {"product", "types", "virtual-machine", "--provider", "AWS", "--location", "af-south-1"},
		{"product", "cheapest", "virtual-machine"}}
	for _, args := range lookups {
		if r := h.run(args...); r.code != exitcode.Auth {
			t.Errorf("%v without credentials: exit %d %s", args, r.code, r.err)
		}
	}
	refuse := testutil.Reply(400, `{"code":"BAD_REQUEST","message":"refused"}`)
	for _, tc := range []struct {
		route [2]string
		args  []string
	}{
		{[2]string{"GET", "{scope}/orderable-providers"}, lookups[0]},
		{[2]string{"GET", "/v2/products/virtual-machine"}, lookups[1]},
		{[2]string{"GET", "/v2/orderable-locations"}, lookups[1]},
		{[2]string{"POST", "{scope}/configuration-resolutions"}, lookups[2]},
		{[2]string{"GET", "/v2/products/volume"}, lookups[2]},
	} {
		h, gw := commerce(t)
		gw.On(tc.route[0], tc.route[1], refuse)
		if r := h.run(tc.args...); r.code != exitcode.APIRefusal {
			t.Errorf("%v with %v refused: exit %d %s", tc.args, tc.route, r.code, r.err)
		}
	}
	h, _ = commerce(t)
	for _, args := range [][]string{{"product", "types", "virtual-machine", "--provider", "AWS", "--location", "af-south-1", "--size", "0"},
		{"product", "cheapest", "virtual-machine", "--limit", "-1"}} {
		if r := h.run(args...); r.code != exitcode.Usage {
			t.Errorf("%v: exit %d %s", args, r.code, r.err)
		}
	}
}
