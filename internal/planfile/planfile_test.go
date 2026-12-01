package planfile

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

var fixedID = uuid.MustParse("00000000-0000-4000-8000-0000000000aa")

func mint() uuid.UUID { return fixedID }

func mustParse(t *testing.T, s string) map[string]any {
	t.Helper()
	doc, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestParse(t *testing.T) {
	for _, bad := range []string{"", "- a\n- b\n", "a: [", "42"} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	doc := mustParse(t, `{"name": "x", "products": [{"productKey": "network", "attributes": {1: one}}]}`)
	attrs := doc["products"].([]any)[0].(map[string]any)["attributes"].(map[string]any)
	if attrs["1"] != "one" {
		t.Errorf("non-string key not normalized: %v", attrs)
	}
}

func TestParseDocument(t *testing.T) {
	for bad, want := range map[string]string{"": "preset file: empty", "- a\n": "preset file: not a mapping", "a: [": "preset file: yaml"} {
		if _, err := ParseDocument([]byte(bad), "preset file"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %s", bad, err, want)
		}
	}
}

func TestRead_Error(t *testing.T) {
	if _, err := Read(errReader{}); err == nil || !strings.Contains(err.Error(), "reading the plan file") {
		t.Errorf("err %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestSet(t *testing.T) {
	tests := []struct {
		name, expr string
		want       any // the document after, as JSON
		err        string
	}{
		{"top-level string", "name=y", `{"name":"y","products":[{"attributes":{"a":1}}]}`, ""},
		{"typed int", "products[0].attributes.a=4", `{"name":"x","products":[{"attributes":{"a":4}}]}`, ""},
		{"quoted string", `products[0].attributes.a="4"`, `{"name":"x","products":[{"attributes":{"a":"4"}}]}`, ""},
		{"bool and new key", "products[0].attributes.b=true", `{"name":"x","products":[{"attributes":{"a":1,"b":true}}]}`, ""},
		{"null", "products[0].attributes.a=null", `{"name":"x","products":[{"attributes":{"a":null}}]}`, ""},
		{"empty is empty string", "products[0].attributes.a=", `{"name":"x","products":[{"attributes":{"a":""}}]}`, ""},
		{"flow list", "products[0].attributes.a=[x, 2]", `{"name":"x","products":[{"attributes":{"a":["x",2]}}]}`, ""},
		{"flow map", "products[0].attributes.a={k: v}", `{"name":"x","products":[{"attributes":{"a":{"k":"v"}}}]}`, ""},
		{"value with =", "name=a=b", `{"name":"a=b","products":[{"attributes":{"a":1}}]}`, ""},
		{"append line", "products[1].productKey=subnet",
			`{"name":"x","products":[{"attributes":{"a":1}},{"productKey":"subnet"}]}`, ""},
		{"append scalar", "products[0].attributes.tags[0]=t",
			`{"name":"x","products":[{"attributes":{"a":1,"tags":["t"]}}]}`, ""},
		{"create nested list", "extra[0][0]=1", `{"extra":[[1]],"name":"x","products":[{"attributes":{"a":1}}]}`, ""},
		{"replace line", "products[0]={productKey: n}", `{"name":"x","products":[{"productKey":"n"}]}`, ""},
		{"no =", "name", nil, `want PATH=VALUE`},
		{"empty path", "=1", nil, "empty path"},
		{"index first", "[0]=1", nil, "needs a key"},
		{"stray ]", "a]=1", nil, "needs a key"},
		{"bad index", "products[a]=1", nil, `index "a"`},
		{"negative index", "products[-1]=1", nil, `index "-1"`},
		{"unclosed", "products[0=1", nil, "unclosed ["},
		{"junk after index", "products[0]x.a=1", nil, `unexpected "x"`},
		{"past the end", "products[2].a=1", nil, "has 1 element(s): index 2 is past the end (use [1] to append)"},
		{"index into map", "name[0]=1", nil, "name is a string"},
		{"key into list", "products.a=1", nil, "products is a list: use [INDEX], not .a"},
		{"index into map value", "products[0].attributes[0]=1", nil, "products[0].attributes is a map: use .KEY, not [0]"},
		{"bad yaml value", "name=[x", nil, "is not a YAML value"},
		{"root index", "x.y[0].z=1", `{"name":"x","products":[{"attributes":{"a":1}}],"x":{"y":[{"z":1}]}}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := mustParse(t, "name: x\nproducts:\n  - attributes:\n      a: 1\n")
			err := Set(doc, tt.expr)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, _ := json.Marshal(doc)
			if string(got) != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestSet_NilIntermediates(t *testing.T) {
	doc := mustParse(t, "name: x\nlist: [null]\nmap: null\n")
	if err := Set(doc, "list[0].k=1"); err != nil {
		t.Fatal(err)
	}
	if err := Set(doc, "map.k=2"); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(doc)
	if string(got) != `{"list":[{"k":1}],"map":{"k":2},"name":"x"}` {
		t.Errorf("got %s", got)
	}
}

func TestRequest(t *testing.T) {
	doc := mustParse(t, `
name: p
description: d
products:
  - productKey: network
    attributes: {name: n, mtu: 1500}
    operationAttributes: {force: true}
  - productKey: subnet
    ephemeralId: 00000000-0000-4000-8000-0000000000bb
    operationType: DELETE
    productInstanceId: 00000000-0000-4000-8000-0000000000cc
    attributes: [{attributeKey: name, value: s}]
`)
	req, err := Request(doc, mint)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(req)
	want := `{"description":"d","name":"p","products":[` +
		`{"attributes":[{"attributeKey":"mtu","value":1500},{"attributeKey":"name","value":"n"}],"ephemeralId":"00000000-0000-4000-8000-0000000000aa",` +
		`"operationAttributes":[{"attributeKey":"force","value":true}],"operationType":"CREATE","productKey":"network"},` +
		`{"attributes":[{"attributeKey":"name","value":"s"}],"ephemeralId":"00000000-0000-4000-8000-0000000000bb","operationType":"DELETE",` +
		`"productInstanceId":"00000000-0000-4000-8000-0000000000cc","productKey":"subnet"}]}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	pr := PlanRequest(req)
	if pr.Name != "p" || pr.Description == nil || pr.Products == nil || len(*pr.Products) != 2 {
		t.Errorf("plan request %+v", pr)
	}
	b, _ := json.Marshal(pr)
	if !strings.Contains(string(b), `"name":"p"`) || !strings.Contains(string(b), `"products":[`) {
		t.Errorf("plan request JSON %s", b)
	}
}

func TestRequest_Refusals(t *testing.T) {
	tests := map[string]string{
		"products:\n  - productKey: n\n":            "name is required",
		"name: ' '\nproducts:\n  - productKey: n\n": "name is required",
		"name: p\n":                                                   "products must be a list",
		"name: p\nproducts: []\n":                                     "products must be a list",
		"name: p\nproducts: [x]\n":                                    "products[0] is not a mapping",
		"name: p\nproducts:\n  - attributes: {a: 1}\n":                "products[0].productKey is required",
		"name: p\nproducts:\n  - productKey: n\n    attribs: {}\n":    `unknown field "attribs"`,
		"name: p\nproducts:\n  - productKey: n\n    quantity: lots\n": "cannot unmarshal",
		"name: p\nproducts:\n  - {productKey: n, attributes: {a: '<required: string>'}}\n": "products[0].attributes.a is still the placeholder",
		"name: p\nlist: ['<required: x>']\nproducts:\n  - productKey: n\n":                 "list[0] is still the placeholder",
	}
	for in, want := range tests {
		_, err := Request(mustParse(t, in), mint)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", in, err, want)
		}
	}
	// A document JSON cannot encode.
	if _, err := Request(map[string]any{"name": "p", "products": []any{map[string]any{"productKey": "n", "x": func() {}}}}, mint); err == nil {
		t.Error("unencodable document accepted")
	}
}

func TestLoad(t *testing.T) {
	req, err := Load(strings.NewReader("name: p\nproducts:\n  - productKey: n\n"), []string{"products[0].attributes.a=1"}, mint)
	if err != nil || len(req.Products) != 1 || req.Products[0].Attributes == nil {
		t.Fatalf("%+v %v", req, err)
	}
	if _, err := Load(strings.NewReader("name: p\n"), []string{"bad"}, mint); err == nil {
		t.Error("bad --set accepted")
	}
	if _, err := Load(errReader{}, nil, mint); err == nil {
		t.Error("read error swallowed")
	}
}

func TestIsPlaceholder(t *testing.T) {
	for v, want := range map[any]bool{"<required: string>": true, "<required>": true, "<required": false, "required>": false, 4: false} {
		if IsPlaceholder(v) != want {
			t.Errorf("%v: want %v", v, want)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func vmProduct() *emma.ProductDetail {
	opts := []broker.SuppliedAttributeOption{{Value: "A"}, {Value: "B"}}
	return &emma.ProductDetail{
		ProductKey: "virtual-machine", Name: "Virtual Machine", Description: ptr("A machine."),
		Attributes: []broker.ProductAttributeDefinition{
			{AttributeKey: "connectorName", ValueType: "string", IsMandatory: true},
			{AttributeKey: "dataCenterName", ValueType: "string", IsMandatory: true},
			{AttributeKey: "locationId", ValueType: "string"},
			{AttributeKey: "name", ValueType: "string", IsMandatory: true, MaxLength: ptr(255), DisplayName: ptr("Name"), Description: ptr("The name.")},
			{AttributeKey: "cpuType", ValueType: "string", IsMandatory: true, PermittedValues: &opts, IsPriceDefining: ptr(true)},
			{AttributeKey: "cpuCount", ValueType: "integer", IsMandatory: true, ValueMin: ptr(1.0), ValueMax: ptr(8.0)},
			{AttributeKey: "ramSizeMb", ValueType: "integer", IsMandatory: true, ValueMin: ptr(512.0)},
			{AttributeKey: "diskGb", ValueType: "integer", ValueMax: ptr(100.0)},
			{AttributeKey: "templateId", ValueType: "integer"},
			{AttributeKey: "driverProfile", ValueType: "string", DefaultValue: "NONE"},
			{AttributeKey: "spot", ValueType: "boolean", IsMandatory: true, DefaultValue: false},
			{AttributeKey: "blob", ValueType: "custom"},
		},
	}
}

func TestTemplate(t *testing.T) {
	loc := &emma.Location{ProviderCode: "AWS", Code: "eu-west-3", Id: uuid.MustParse("00000000-0000-4000-8000-0000000000dd")}
	tpl := &emma.Template{TemplateId: 36, DriverProfile: "NONE", Name: ptr("Debian 11")}
	f := Template(TemplateInput{Product: vmProduct(), Name: "vm1", Location: loc, Template: tpl})
	got, _ := marshal(f)
	want := `{"name":"vm1","products":[{"productKey":"virtual-machine","operationType":"CREATE","attributes":{` +
		`"connectorName":"aws","dataCenterName":"eu-west-3","locationId":"00000000-0000-4000-8000-0000000000dd","name":"vm1",` +
		`"cpuType":"<required: string, one of A|B>","cpuCount":"<required: integer>","ramSizeMb":"<required: integer>",` +
		`"templateId":36,"driverProfile":"NONE","spot":false}}]}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	y, err := f.Commented()
	if err != nil {
		t.Fatal(err)
	}
	s := string(y)
	for _, part := range []string{
		`# Plan file: one CREATE line of product "virtual-machine" (Virtual Machine).`,
		"connectorName: aws # string, required; from --location AWS/eu-west-3",
		"templateId: 36 # integer; from --template 36 (Debian 11)",
		"spot: false # boolean, required, default false",
		"cpuCount: '<required: integer>' # integer, required, 1..8",
		"ramSizeMb: '<required: integer>' # integer, required, ≥ 512",
		"#   diskGb  integer, ≤ 100",
		"#   blob    custom",
	} {
		if !strings.Contains(s, part) {
			t.Errorf("commented YAML lacks %q:\n%s", part, s)
		}
	}
	if strings.Contains(s, "Placement:") {
		t.Error("placement hint although placed")
	}
	// The commented YAML reads back as the same document.
	doc, err := Parse(y)
	if err != nil {
		t.Fatal(err)
	}
	back, _ := json.Marshal(doc)
	var a, b any
	_ = json.Unmarshal(back, &a)
	_ = json.Unmarshal(got, &b)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("round trip\n got %s\nwant %s", back, got)
	}

	f = Template(TemplateInput{Product: vmProduct(), Name: "vm2"})
	y, _ = f.Commented()
	if !strings.Contains(string(y), "# Placement: pass --provider and --location") ||
		!strings.Contains(string(y), "connectorName: '<required: string>'") {
		t.Errorf("unplaced:\n%s", y)
	}

	empty := Template(TemplateInput{Product: &emma.ProductDetail{ProductKey: "x", Name: "X"}, Name: "x1"})
	if b, _ := json.Marshal(empty); !strings.Contains(string(b), `"attributes":{}`) {
		t.Errorf("no attributes: %s", b)
	}
	if _, err := empty.Commented(); err != nil {
		t.Error(err)
	}
}

func TestAttrs_MarshalError(t *testing.T) {
	if _, err := json.Marshal(Attrs{{Key: "f", Value: func() {}}}); err == nil {
		t.Error("unencodable value accepted")
	}
	if _, err := (&File{Products: []Line{{Attributes: Attrs{{Key: "f", Value: func() {}}}}}}).Commented(); err == nil {
		t.Error("Commented: unencodable value accepted")
	}
}

func TestHasTemplate(t *testing.T) {
	if !HasTemplate(vmProduct()) || HasTemplate(&emma.ProductDetail{}) {
		t.Error("HasTemplate")
	}
}

func TestDescribeAndPlaceholder(t *testing.T) {
	many := make([]broker.SuppliedAttributeOption, 11)
	for i := range many {
		many[i] = broker.SuppliedAttributeOption{Value: i}
	}
	d := broker.ProductAttributeDefinition{AttributeKey: "k", ValueType: "integer", IsMandatory: true, PermittedValues: &many}
	if got := Placeholder(d); got != "<required: integer>" {
		t.Errorf("many values: %q", got)
	}
	if got := Describe(broker.ProductAttributeDefinition{ValueType: "string"}); got != "string" {
		t.Errorf("plain: %q", got)
	}
}

func TestSchema(t *testing.T) {
	s := Schema(vmProduct())
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["$schema"] != JSONSchemaDialect || m["type"] != "object" || m["additionalProperties"] != false ||
		m["title"] != "Virtual Machine (virtual-machine) attributes" || m["description"] != "A machine." {
		t.Errorf("schema %v", m)
	}
	if want := []any{"connectorName", "dataCenterName", "name", "cpuType", "cpuCount", "ramSizeMb", "spot"}; !reflect.DeepEqual(m["required"], want) {
		t.Errorf("required %v", m["required"])
	}
	props := m["properties"].(map[string]any)
	name := props["name"].(map[string]any)
	if name["type"] != "string" || name["title"] != "Name" || name["description"] != "The name." || name["maxLength"] != 255.0 {
		t.Errorf("name %v", name)
	}
	cpu := props["cpuType"].(map[string]any)
	if !reflect.DeepEqual(cpu["enum"], []any{"A", "B"}) || cpu["x-emma-price-defining"] != true {
		t.Errorf("cpuType %v", cpu)
	}
	if c := props["cpuCount"].(map[string]any); c["minimum"] != 1.0 || c["maximum"] != 8.0 || c["type"] != "integer" {
		t.Errorf("cpuCount %v", c)
	}
	if sp := props["spot"].(map[string]any); sp["default"] != false || sp["type"] != "boolean" {
		t.Errorf("spot %v", sp)
	}
	if _, ok := props["blob"].(map[string]any)["type"]; ok {
		t.Error("unknown value type got a type")
	}
	if s := Schema(&emma.ProductDetail{ProductKey: "x", Name: "X"}); s.Description != "" || len(s.Required) != 0 {
		t.Errorf("empty %+v", s)
	}
}
