package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emma-community/emma-cli-v3/internal/testutil"
)

// vmPlan is a machine plan whose customerKey (a string attribute) is
// written as a number.
const vmPlan = `name: vm
products:
  - productKey: virtual-machine
    attributes: {name: vm, cpuCount: 2, customerKey: 20940}
`

// TestStringify_PlanCommands: plan check, plan create and apply send a
// number given for a string attribute as text, and a number attribute as a
// number, after reading the product's definition once.
func TestStringify_PlanCommands(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		path string
	}{
		{"check", []string{"plan", "check"}, "{scope}/deployment-plan-checks"},
		{"create", []string{"plan", "create"}, "{scope}/deployment-plans"},
		{"apply dry run", []string{"apply", "--dry-run"}, "{scope}/deployment-plan-checks"},
		{"apply", []string{"apply", "--yes"}, "{scope}/deployment-plans"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gw := commerce(t)
			file := filepath.Join(t.TempDir(), "vm.yaml")
			if err := os.WriteFile(file, []byte(vmPlan), 0o600); err != nil {
				t.Fatal(err)
			}
			h.run(append(tc.args, "-f", file, "--set", "products[0].attributes.customerKey=20941")...)
			reqs := gw.Requests("POST", tc.path)
			if len(reqs) != 1 {
				t.Fatalf("%d requests to %s", len(reqs), tc.path)
			}
			if b := reqs[0].Body; !strings.Contains(b, `{"attributeKey":"customerKey","value":"20941"}`) ||
				!strings.Contains(b, `{"attributeKey":"cpuCount","value":2}`) {
				t.Errorf("body %s", b)
			}
			if n := len(gw.Requests("GET", "/v2/products/virtual-machine")); n != 1 {
				t.Errorf("%d product reads, want 1", n)
			}
		})
	}
}

// TestStringify_NoDefinition: a product whose definition cannot be read is
// sent as written; the platform says what is wrong.
func TestStringify_NoDefinition(t *testing.T) {
	h, gw := commerce(t)
	gw.On("GET", "/v2/products/virtual-machine", testutil.Reply(404, `{"code":"NOT_FOUND","message":"gone"}`))
	file := filepath.Join(t.TempDir(), "vm.yaml")
	if err := os.WriteFile(file, []byte(vmPlan), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := h.run("plan", "check", "-f", file); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	if b := gw.Requests("POST", "{scope}/deployment-plan-checks")[0].Body; !strings.Contains(b, `{"attributeKey":"customerKey","value":20940}`) {
		t.Errorf("body %s", b)
	}
}

// TestStringify_NoNumbers: a plan without numbers reads no definition.
func TestStringify_NoNumbers(t *testing.T) {
	h, gw := commerce(t)
	if r := h.run("plan", "check", "-f", netFile); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	if n := len(gw.Requests("GET", "/v2/products/network")); n != 0 {
		t.Errorf("%d product reads, want 0", n)
	}
}
