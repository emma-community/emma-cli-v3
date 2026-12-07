package planfile

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

func typedRequest(t *testing.T, sets ...string) emma.PlanCheckRequest {
	t.Helper()
	plan := "name: p\nproducts:\n  - productKey: virtual-machine\n    attributes: {cpuCount: 2, name: vm}\n" +
		"  - productKey: network\n    attributes: {name: net}\n"
	req, err := Load(strings.NewReader(plan), sets, uuid.New)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func attrValue(req emma.PlanCheckRequest, line int, key string) any {
	for _, at := range *req.Products[line].Attributes {
		if at.AttributeKey == key {
			return at.Value
		}
	}
	return nil
}

// TestStringify sends as text a number written for a string attribute, and
// leaves numbers of number attributes, attributes the definition lacks,
// strings, and lines of products without a definition as they are.
func TestStringify(t *testing.T) {
	req := typedRequest(t, "products[0].attributes.customerKey=20940", "products[0].attributes.ratio=1.5",
		`products[0].attributes.label="7"`, "products[1].attributes.description=42")
	if got := NumberLines(req); strings.Join(got, ",") != "virtual-machine,network" {
		t.Fatalf("NumberLines %v", got)
	}
	vm := &emma.ProductDetail{ProductKey: "virtual-machine", Attributes: []broker.ProductAttributeDefinition{
		{AttributeKey: "cpuCount", ValueType: "integer"},
		{AttributeKey: "customerKey", ValueType: "string"},
		{AttributeKey: "label", ValueType: "string"},
	}}
	Stringify(&req, map[string]*emma.ProductDetail{"virtual-machine": vm})
	for _, c := range []struct {
		line int
		key  string
		want any
	}{
		{0, "customerKey", "20940"},
		{0, "cpuCount", 2.0},
		{0, "ratio", 1.5},
		{0, "label", "7"},
		{1, "description", 42.0},
	} {
		if got := attrValue(req, c.line, c.key); got != c.want {
			t.Errorf("products[%d].%s = %#v, want %#v", c.line, c.key, got, c.want)
		}
	}
}

// TestNumberLines_None reads no definition for a plan without numbers.
func TestNumberLines_None(t *testing.T) {
	plan := "name: p\nproducts:\n  - productKey: network\n    attributes: {name: net}\n  - productKey: subnet\n"
	req, err := Load(strings.NewReader(plan), nil, uuid.New)
	if err != nil {
		t.Fatal(err)
	}
	if got := NumberLines(req); len(got) != 0 {
		t.Errorf("NumberLines %v", got)
	}
}

// TestFile_SetStringTyped: a template's --set of a number for a string
// attribute writes the text, as plan check would send it.
func TestFile_SetStringTyped(t *testing.T) {
	f := Template(TemplateInput{Product: fixture[emma.ProductDetail](t, "product-vm.json"), Name: "web", ID: uuid.New()})
	for _, s := range []string{"products[0].attributes.customerKey=20940", "products[0].attributes.cpuCount=4"} {
		if _, err := f.Set(s, false); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]any{}
	for _, at := range f.Products[0].Attributes {
		got[at.Key] = at.Value
	}
	if got["customerKey"] != "20940" || got["cpuCount"] != 4 {
		t.Errorf("customerKey %#v, cpuCount %#v", got["customerKey"], got["cpuCount"])
	}
}

// TestTemplate_Connector: a connector the platform named wins over the
// lower-cased provider code, on the product's line and the lines the
// topology adds.
func TestTemplate_Connector(t *testing.T) {
	loc := &emma.Location{ProviderCode: "DO", Code: "ams3", Id: uuid.New()}
	for conn, want := range map[string]string{"digitalocean": "digitalocean", "": "do"} {
		f := Template(TemplateInput{Product: fixture[emma.ProductDetail](t, "product-vm.json"), Name: "web", ID: uuid.New(),
			Location: loc, Connector: conn})
		if got, _ := f.Value("connectorName"); got != want {
			t.Errorf("Connector %q: connectorName %v, want %s", conn, got, want)
		}
		if got, _, _ := placement(TemplateInput{Location: f.loc, Connector: f.conn})("connectorName"); got != want {
			t.Errorf("Connector %q: topology placement %v, want %s", conn, got, want)
		}
	}
}
