//go:build live

package cli

import (
	"testing"
	"time"

	"github.com/emma-community/emma-cli-v3/internal/lookup"
)

// The lookups live suite runs ticket 26's lookups on dev. Each is a read
// (resolutions, combinations, prices): nothing is saved or ordered. Ids
// are logged truncated, prices as the platform answered them.

func shortID(id string) string { return id[:min(8, len(id))] + "…" }

// TestLive_ProviderAccounts lists the project's provider accounts and
// finds the Hetzner one derived; the machine template carries it.
func TestLive_ProviderAccounts(t *testing.T) {
	_, env := liveCommerceEnv(t)
	out, errOut, code := liveRunFor(t, time.Minute, env, "provider", "accounts", "-o", "json")
	if code != 0 {
		t.Fatalf("provider accounts: exit %d: %s", code, errOut)
	}
	var accounts struct {
		Items []lookup.ProviderAccount `json:"items"`
	}
	mustJSON(t, out, &accounts)
	hetzner := ""
	for _, a := range accounts.Items {
		t.Logf("%s/%s: %d account(s), derived %v", a.ProviderCode, a.ConnectorName, len(a.ProviderAccountIDs), a.ProviderAccountID != "")
		if a.ConnectorName == "hetzner" {
			hetzner = a.ProviderAccountID
		}
	}
	if hetzner == "" {
		t.Fatal("no derived hetzner account")
	}
	t.Logf("hetzner account %s", shortID(hetzner))

	out, errOut, code = liveRunFor(t, time.Minute, env, "product", "template", "virtual-machine", "--provider", "HETZNER", "--location", "hel1", "-o", "json")
	if code != 0 {
		t.Fatalf("product template: exit %d: %s", code, errOut)
	}
	var file struct {
		Products []struct {
			ProductKey string         `json:"productKey"`
			Attributes map[string]any `json:"attributes"`
		} `json:"products"`
	}
	mustJSON(t, out, &file)
	for _, p := range file.Products {
		if v, ok := p.Attributes["providerAccountId"]; ok && v != hetzner {
			t.Errorf("%s: providerAccountId is not the hetzner account", p.ProductKey)
		}
	}
}

// TestLive_ProductTypes lists the machines sold at Hetzner hel1, cx23 (the
// cheapest) first, with the cpu and ram each implies.
func TestLive_ProductTypes(t *testing.T) {
	_, env := liveCommerceEnv(t)
	out, errOut, code := liveRunFor(t, time.Minute, env, "product", "types", "virtual-machine", "--provider", "HETZNER", "--location", "hel1", "-o", "json")
	if code != 0 {
		t.Fatalf("product types: exit %d: %s", code, errOut)
	}
	var types struct {
		Items []struct {
			Values []struct {
				AttributeKey string `json:"attributeKey"`
				Value        any    `json:"value"`
			} `json:"values"`
		} `json:"items"`
		Total int64 `json:"total"`
	}
	mustJSON(t, out, &types)
	if len(types.Items) == 0 {
		t.Fatal("no compute types at hel1")
	}
	first := map[string]any{}
	for _, v := range types.Items[0].Values {
		first[v.AttributeKey] = v.Value
	}
	t.Logf("%d types; first %v", types.Total, first)
	if first["providerComputeType"] != "cx23" || first["cpuCount"] == nil || first["ramSizeMb"] == nil {
		t.Errorf("first type %v, want cx23 with its cpu and ram", first)
	}
}

// TestLive_ProductCheapest prices the cheapest machine anywhere: Hetzner
// hel1 cx23 (EUR 5.49 a month when researched).
func TestLive_ProductCheapest(t *testing.T) {
	_, env := liveCommerceEnv(t)
	out, errOut, code := liveRunFor(t, 2*time.Minute, env, "product", "cheapest", "virtual-machine", "--limit", "3", "-o", "json")
	if code != 0 {
		t.Fatalf("product cheapest: exit %d: %s", code, errOut)
	}
	var cheapest struct {
		Items []lookup.Variant `json:"items"`
		Total int64            `json:"total"`
	}
	mustJSON(t, out, &cheapest)
	if len(cheapest.Items) == 0 {
		t.Fatal("no variant")
	}
	for _, v := range cheapest.Items {
		t.Logf("%s %s %s %s %s/%s: %.2f %s", v.ProviderCode, v.DataCenterName, v.ProviderComputeType, v.CPUType, v.CPUCount, v.RAMSizeMb,
			v.MonthlyAmount, v.Currency)
	}
	t.Logf("%d places priced", cheapest.Total)
	if v := cheapest.Items[0]; v.ProviderCode != "HETZNER" || v.DataCenterName != "hel1" || v.ProviderComputeType != "cx23" {
		t.Errorf("cheapest %s %s %s, want HETZNER hel1 cx23", v.ProviderCode, v.DataCenterName, v.ProviderComputeType)
	}
}
