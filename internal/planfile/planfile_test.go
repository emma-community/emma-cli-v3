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
		{"unknown productKey", "products[a]=1", nil, `products has no element of productKey "a"`},
		{"bad index", "products[1x]=1", nil, `index "1x"`},
		{"empty selector", "products[]=1", nil, "empty []"},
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

// TestSet_Selectors addresses lines by productKey and all lines with [*].
// TestSet_KeepsStrings: a value that YAML would coerce stays what the user
// typed (CLI-3, C17; ported from the review's date, hash and colon tests).
func TestSet_KeepsStrings(t *testing.T) {
	for _, tc := range []struct{ expr, want string }{
		{"name=2024-01-01", `"2024-01-01"`},
		{"name=#prod", `"#prod"`},
		{"name=note: urgent", `"note: urgent"`},
		{"name=1.10", `"1.10"`},
		{"name=007", `"007"`},
		{"name=4096", "4096"},
	} {
		doc := mustParse(t, "name: x\nproducts:\n  - productKey: n\n")
		if err := Set(doc, tc.expr); err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(doc["name"]); string(got) != tc.want {
			t.Errorf("%s: got %s, want %s", tc.expr, got, tc.want)
		}
	}
}

// TestPlanfile_RejectsMultiDocument: a second YAML document is an error that
// names it, not silently ignored (C18).
func TestPlanfile_RejectsMultiDocument(t *testing.T) {
	_, err := Parse([]byte("name: p\nproducts:\n  - productKey: n\n---\nname: other\n"))
	if err == nil || !strings.Contains(err.Error(), "second document") || !strings.Contains(err.Error(), "line 5") {
		t.Errorf("err %v", err)
	}
	if _, err := ParseDocument([]byte("a: 1\n---\nb: 2\n"), "preset file"); err == nil || !strings.Contains(err.Error(), "preset file: more than one document") {
		t.Errorf("preset: %v", err)
	}
	// [guard] a lone separator or comment after the document is not a document.
	for _, ok := range []string{"a: 1\n---\n", "---\na: 1\n", "a: 1\n...\n", "a: 1\n# end\n"} {
		if _, err := Parse([]byte(ok)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

// TestPlanfile_RejectsNullEphemeralAndEmptyOperation: required fields that
// are present but null or empty are an error naming the field path (C19).
func TestPlanfile_RejectsNullEphemeralAndEmptyOperation(t *testing.T) {
	for in, want := range map[string]string{
		"name: p\nproducts:\n  - productKey: n\n    ephemeralId: null\n":                    "products[0].ephemeralId",
		"name: p\nproducts:\n  - productKey: n\n    ephemeralId: ''\n":                      "products[0].ephemeralId",
		"name: p\nproducts:\n  - productKey: n\n    operationType: ''\n":                    "products[0].operationType",
		"name: p\nproducts:\n  - productKey: n\n    operationType: null\n":                  "products[0].operationType",
		"name: p\nproducts:\n  - productKey: a\n  - productKey: n\n    operationType: ''\n": "products[1].operationType",
		"name: p\nproducts:\n  - productKey: null\n":                                        "products[0].productKey",
		"name: null\nproducts:\n  - productKey: n\n":                                        "name",
	} {
		_, err := Request(mustParse(t, in), mint)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", in, err, want)
		}
	}
}

// TestPlanfile_FieldNamesCaseSensitive: a key that equals a known field only
// ignoring case is refused, not matched by encoding/json (C20).
func TestPlanfile_FieldNamesCaseSensitive(t *testing.T) {
	for in, want := range map[string]string{
		"name: p\nproducts:\n  - productKey: n\n    EphemeralId: 00000000-0000-4000-8000-0000000000bb\n": `"EphemeralId"`,
		"name: p\nProducts:\n  - productKey: n\n":                                                        `"Products"`,
		"Name: p\nproducts:\n  - productKey: n\n":                                                        `"Name"`,
		"name: p\nproducts:\n  - productkey: n\n":                                                        `"productkey"`,
	} {
		_, err := Request(mustParse(t, in), mint)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "case") {
			t.Errorf("%q: err %v, want %s", in, err, want)
		}
	}
	// [guard] attribute names are data, not fields: any case is kept.
	req, err := Request(mustParse(t, "name: p\nproducts:\n  - productKey: n\n    attributes: {CpuCount: 2}\n"), mint)
	if err != nil || (*req.Products[0].Attributes)[0].AttributeKey != "CpuCount" {
		t.Errorf("%+v %v", req, err)
	}
}

func TestSet_Selectors(t *testing.T) {
	const file = `name: x
products:
  - productKey: vm
    attributes: {acc: '<required: string>', cpu: 1}
  - productKey: subnet
    attributes: {acc: '<required: string>', cidr: '<required: string>'}
  - productKey: network
    attributes: {name: n}
  - productKey: dup
  - productKey: dup
`
	tests := []struct {
		name, expr string
		want       string // the products after, as JSON
		err        string
	}{
		{"by key", "products[subnet].attributes.cidr=10.0.0.0/24", `"cidr":"10.0.0.0/24"`, ""},
		{"by key new attribute", "products[vm].attributes.customerKey=\"1\"", `"customerKey":"1"`, ""},
		{"every line that has it", "products[*].attributes.acc=a1",
			`{"acc":"a1","cpu":1},"productKey":"vm"},{"attributes":{"acc":"a1","cidr"`, ""},
		{"every line by key below", "products[*].productKey=k", `[{"attributes"`, ""},
		{"nobody has it", "products[*].attributes.nosuch=1", "", "no element of products has attributes.nosuch"},
		{"ambiguous key", "products[dup].quantity=2", "", `several elements of productKey "dup" (3 and 4)`},
		{"selector into map", "name[vm]=1", "", "name is a string"},
		{"selector on map", "products[vm].attributes[*]=1", "", "products[vm].attributes is a map: use .KEY, not [*]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := mustParse(t, file)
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
			got, _ := json.Marshal(doc["products"])
			if !strings.Contains(string(got), tt.want) {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
	// [*] over an empty list, and as the last step.
	doc := mustParse(t, "name: x\nproducts: []\nlist: [1, 2]\n")
	if err := Set(doc, "products[*].a=1"); err == nil || !strings.Contains(err.Error(), "products is empty") {
		t.Errorf("empty list: %v", err)
	}
	if err := Set(doc, "list[*]=0"); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(doc["list"]); string(got) != "[0,0]" {
		t.Errorf("list %s", got)
	}
	// exists: a path through lists and scalars.
	m := mustParse(t, "a: [{b: 1}]\nc: 1\nl: [{productKey: k, v: 1}]\n")
	for path, want := range map[string]bool{"a[0].b": true, "a[1].b": false, "a.b": false, "c.d": false, "l[k].v": true, "l[z].v": false, "a[*].b": false} {
		steps, err := parsePath(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := exists(m, steps); got != want {
			t.Errorf("exists(%s) = %v", path, got)
		}
	}
}

// TestRequest_PlaceholderHint names the line by productKey when that key is
// unique.
func TestRequest_PlaceholderHint(t *testing.T) {
	tests := map[string]string{
		"name: p\nproducts:\n  - {productKey: vm}\n  - {productKey: subnet, attributes: {cidr: '<required: string>'}}\n": "--set products[subnet].attributes.cidr=VALUE",
		"name: p\nproducts:\n  - {productKey: s, attributes: {a: '<required: x>'}}\n  - {productKey: s}\n":               "--set products[0].attributes.a=VALUE",
		"name: p\nproducts:\n  - {productKey: 'a.b', attributes: {a: '<required: x>'}}\n":                                "--set products[0].attributes.a=VALUE",
		"name: p\nproducts:\n  - {attributes: {a: '<required: x>'}}\n":                                                   "--set products[0].attributes.a=VALUE",
	}
	for in, want := range tests {
		_, err := Request(mustParse(t, in), mint)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", in, err, want)
		}
	}
	if got := byKey(map[string]any{}, "products[3].a"); got != "products[3].a" {
		t.Errorf("out of range: %s", got)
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
