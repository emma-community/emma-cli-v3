//go:build live

package cli

import (
	"math"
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
// hel1 cx23 (EUR 5.49 a month when researched), or a place tied with it
// (AWS ap-south-1 t3a.micro, also 5.49, ranks first since 2026-12).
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
	if !amongCheapest(cheapest.Items, "cx23") {
		v := cheapest.Items[0]
		t.Errorf("cheapest %s %s %s, want HETZNER hel1 cx23 or a place tied with it", v.ProviderCode, v.DataCenterName, v.ProviderComputeType)
	}
}

// amongCheapest reports whether HETZNER hel1 (as computeType, when not
// empty) is one of the rows tied, to the cent, for the cheapest price.
func amongCheapest(rows []lookup.Variant, computeType string) bool {
	cents := func(v lookup.Variant) float64 { return math.Round(v.MonthlyAmount * 100) }
	for _, v := range rows {
		if cents(v) != cents(rows[0]) {
			return false
		}
		if v.ProviderCode == "HETZNER" && v.DataCenterName == "hel1" && (computeType == "" || v.ProviderComputeType == computeType) {
			return true
		}
	}
	return false
}

// TestLive_ProductCheapestPerPlace lists up to three machines per place,
// ranked by price: Hetzner hel1 is still among the cheapest; how many
// machines dev answers there is logged, not asserted (the price source
// decides).
func TestLive_ProductCheapestPerPlace(t *testing.T) {
	_, env := liveCommerceEnv(t)
	out, errOut, code := liveRunFor(t, 2*time.Minute, env, "product", "cheapest", "virtual-machine", "--per-place", "3", "--limit", "0", "-o", "json")
	if code != 0 {
		t.Fatalf("product cheapest --per-place 3: exit %d: %s", code, errOut)
	}
	var cheapest struct {
		Items []lookup.Variant `json:"items"`
	}
	mustJSON(t, out, &cheapest)
	if len(cheapest.Items) == 0 {
		t.Fatal("no variant")
	}
	hel1 := [2]string{"HETZNER", "hel1"}
	perPlace := map[[2]string]int{}
	for i, v := range cheapest.Items {
		k := [2]string{v.ProviderCode, v.DataCenterName}
		perPlace[k]++
		if perPlace[k] > 3 {
			t.Errorf("%s %s: more than 3 machines", v.ProviderCode, v.DataCenterName)
		}
		if i > 0 && v.MonthlyAmount < cheapest.Items[i-1].MonthlyAmount {
			t.Errorf("row %d is cheaper than the row before it", i)
		}
		if k == hel1 {
			t.Logf("%s %s %s %s %s/%s: %.2f %s", v.ProviderCode, v.DataCenterName, v.ProviderComputeType, v.CPUType, v.CPUCount, v.RAMSizeMb,
				v.MonthlyAmount, v.Currency)
		}
	}
	t.Logf("%d rows at %d places; %d machine(s) at HETZNER hel1; first row %s %s %s", len(cheapest.Items), len(perPlace), perPlace[hel1],
		cheapest.Items[0].ProviderCode, cheapest.Items[0].DataCenterName, cheapest.Items[0].ProviderComputeType)
	if !amongCheapest(cheapest.Items, "") {
		t.Errorf("HETZNER hel1 is not among the cheapest rows")
	}
}
