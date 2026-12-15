package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nodeGroupLink is a Kubernetes cluster's link to a node group
// configuration (broker v0.2.5 LinkRef), compact and with its keys in the
// order the SDK writes them.
const nodeGroupLink = `{"configuration":{"attributes":{"dataCenterName":"fsn1","providerComputeType":"cx22"},` +
	`"parts":{"virtualMachine.volume":[{"sizeGb":16,"type":"ssd"}]}},` +
	`"counterpartConfigurationId":"00000000-0000-4000-8000-0000000c0f01",` +
	`"counterpartProductKey":"kubernetes-node-group",` +
	`"linkAttributes":{"priority":1},"side":"FROM"}`

// nodeGroupPlan is a plan file of one cluster line with a node group
// configuration and a link to a running network.
const nodeGroupPlan = `{"name": "k8s", "products": [{"productKey": "kubernetes-cluster",
  "ephemeralId": "00000000-0000-4000-8000-0000000c0001",
  "attributes": {"name": "k8s"},
  "links": [` + nodeGroupLink + `,
    {"side": "TO", "counterpartProductInstanceId": "00000000-0000-4000-8000-0000000c0002"}]}]}`

// TestPlanFile_ConfigurationLink: plan check, plan create and apply send a
// plan file's configuration link to the broker byte for byte, beside its
// other links.
func TestPlanFile_ConfigurationLink(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		path string
	}{
		{"check", []string{"plan", "check"}, "{scope}/deployment-plan-checks"},
		{"create", []string{"plan", "create"}, "{scope}/deployment-plans"},
		{"apply", []string{"apply", "--yes"}, "{scope}/deployment-plans"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gw := commerce(t)
			file := filepath.Join(t.TempDir(), "k8s.json")
			if err := os.WriteFile(file, []byte(nodeGroupPlan), 0o600); err != nil {
				t.Fatal(err)
			}
			h.run(append(tc.args, "-f", file)...)
			reqs := gw.Requests("POST", tc.path)
			if len(reqs) != 1 {
				t.Fatalf("%d requests to %s", len(reqs), tc.path)
			}
			want := `"links":[` + nodeGroupLink + `,{"counterpartProductInstanceId":"00000000-0000-4000-8000-0000000c0002","side":"TO"}]`
			if b := reqs[0].Body; !strings.Contains(b, want) {
				t.Errorf("body lacks %s:\n%s", want, b)
			}
		})
	}
}
