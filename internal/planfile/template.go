package planfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// Placement attributes: the product attributes a chosen location and OS
// template fill in. connectorName takes the provider code lower-cased ("aws"),
// which is how the catalogue names a provider's connector.
const (
	attrConnector     = "connectorName"
	attrDataCenter    = "dataCenterName"
	attrLocationID    = "locationId"
	attrTemplateID    = "templateId"
	attrDriverProfile = "driverProfile"
	attrName          = "name"
)

// TemplateInput is what a starter plan file is built from.
type TemplateInput struct {
	// Product is the product's detail, with its attribute definitions.
	Product *emma.ProductDetail
	// Name names the plan and, when the product has a name attribute, the
	// product instance.
	Name string
	// Location, when set, fills the placement attributes.
	Location *emma.Location
	// Template, when set, fills templateId and driverProfile.
	Template *emma.Template
}

// File is a starter plan file: one CREATE line of one product, its
// attributes in the product's order.
type File struct {
	Name     string `json:"name"`
	Products []Line `json:"products"`

	product *emma.ProductDetail
	filled  map[string]string // attribute key → where its value came from
}

// Line is one product line of a starter plan file.
type Line struct {
	ProductKey    string `json:"productKey"`
	OperationType string `json:"operationType"`
	Attributes    Attrs  `json:"attributes"`
}

// Attr is one attribute value of a [Line].
type Attr struct {
	Key   string
	Value any
}

// Attrs are attribute values in order; they encode as a JSON object in that
// order.
type Attrs []Attr

// MarshalJSON writes the attributes as one object, keys in order.
func (a Attrs) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, at := range a {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := marshal(at.Key)
		if err != nil {
			return nil, err
		}
		v, err := marshal(at.Value)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// marshal is json.Marshal without HTML escaping, so a placeholder stays
// "<required: …>" in the file a person edits.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// Template builds a starter plan file for in.Product. It holds the
// product's mandatory attributes and the ones the location and template
// fill. Each value is, in this order of preference: the location or
// template's (placement), in.Name (the name attribute), the attribute's
// default, or a "<required: …>" placeholder that [Request] refuses to send.
// Optional attributes are left out; [File.Commented] lists them.
func Template(in TemplateInput) *File {
	f := &File{Name: in.Name, product: in.Product, filled: map[string]string{}}
	placed := placement(in)
	var attrs Attrs
	for _, d := range in.Product.Attributes {
		switch v, from, ok := placed(d.AttributeKey); {
		case ok:
			attrs = append(attrs, Attr{d.AttributeKey, v})
			f.filled[d.AttributeKey] = from
		case !d.IsMandatory:
			continue
		case d.AttributeKey == attrName && d.ValueType == "string":
			attrs = append(attrs, Attr{d.AttributeKey, in.Name})
		case d.DefaultValue != nil:
			attrs = append(attrs, Attr{d.AttributeKey, d.DefaultValue})
			f.filled[d.AttributeKey] = "default"
		default:
			attrs = append(attrs, Attr{d.AttributeKey, Placeholder(d)})
		}
	}
	if attrs == nil {
		attrs = Attrs{}
	}
	f.Products = []Line{{ProductKey: in.Product.ProductKey, OperationType: string(broker.StageableOperationTypeCREATE), Attributes: attrs}}
	return f
}

// placement returns the value the chosen location and template give an
// attribute, and where it came from.
func placement(in TemplateInput) func(key string) (any, string, bool) {
	vals := map[string]any{}
	from := map[string]string{}
	if l := in.Location; l != nil {
		where := "--location " + l.ProviderCode + "/" + l.Code
		vals[attrConnector], vals[attrDataCenter], vals[attrLocationID] = strings.ToLower(l.ProviderCode), l.Code, l.Id.String()
		from[attrConnector], from[attrDataCenter], from[attrLocationID] = where, where, where
	}
	if t := in.Template; t != nil {
		where := fmt.Sprintf("--template %d", t.TemplateId)
		if t.Name != nil {
			where += " (" + *t.Name + ")"
		}
		vals[attrTemplateID], vals[attrDriverProfile] = t.TemplateId, t.DriverProfile
		from[attrTemplateID], from[attrDriverProfile] = where, where
	}
	return func(key string) (any, string, bool) {
		v, ok := vals[key]
		return v, from[key], ok
	}
}

// needsPlacement reports whether p must be placed: a location fills one of
// its mandatory attributes.
func needsPlacement(p *emma.ProductDetail) bool {
	for _, d := range p.Attributes {
		if d.IsMandatory && (d.AttributeKey == attrDataCenter || d.AttributeKey == attrConnector) {
			return true
		}
	}
	return false
}

// HasTemplate reports whether p takes an OS template.
func HasTemplate(p *emma.ProductDetail) bool {
	for _, d := range p.Attributes {
		if d.AttributeKey == attrTemplateID {
			return true
		}
	}
	return false
}

// Placeholder is the value a template leaves for a mandatory attribute it
// cannot fill: "<required: TYPE>", with the permitted values when there are
// a few.
func Placeholder(d broker.ProductAttributeDefinition) string {
	s := placeholderPrefix + ": " + d.ValueType
	if vals := permitted(d); len(vals) > 0 && len(vals) <= 10 {
		s += ", one of " + strings.Join(vals, "|")
	}
	return s + ">"
}

func permitted(d broker.ProductAttributeDefinition) []string {
	if d.PermittedValues == nil {
		return nil
	}
	out := make([]string, 0, len(*d.PermittedValues))
	for _, o := range *d.PermittedValues {
		out = append(out, fmt.Sprint(o.Value))
	}
	return out
}

// Describe is a one-line description of an attribute definition: type,
// requiredness and constraints, for example "integer, 576..9000, default
// 1500".
func Describe(d broker.ProductAttributeDefinition) string {
	parts := []string{d.ValueType}
	if d.IsMandatory {
		parts = append(parts, "required")
	}
	if c := Constraints(d); c != "" {
		parts = append(parts, c)
	}
	if d.DefaultValue != nil {
		parts = append(parts, "default "+value(d.DefaultValue))
	}
	return strings.Join(parts, ", ")
}

// Constraints describes an attribute's range, length and permitted values,
// or "" when it has none.
func Constraints(d broker.ProductAttributeDefinition) string {
	var parts []string
	switch {
	case d.ValueMin != nil && d.ValueMax != nil:
		parts = append(parts, num(*d.ValueMin)+".."+num(*d.ValueMax))
	case d.ValueMin != nil:
		parts = append(parts, "≥ "+num(*d.ValueMin))
	case d.ValueMax != nil:
		parts = append(parts, "≤ "+num(*d.ValueMax))
	}
	if d.MaxLength != nil {
		parts = append(parts, fmt.Sprintf("max %d chars", *d.MaxLength))
	}
	if vals := permitted(d); len(vals) > 0 {
		parts = append(parts, "one of "+strings.Join(vals, "|"))
	}
	return strings.Join(parts, ", ")
}

// num formats a bound without an exponent: 2147483647, not 2.147483647e+09.
func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// value formats a default value; the empty string shows as "".
func value(v any) string {
	if s := fmt.Sprint(v); s != "" {
		return s
	}
	return `""`
}

// Commented renders f as YAML for a person: a head comment saying how to
// use the file and listing the optional attributes, and a comment on each
// attribute saying what it is and where its value came from.
func (f *File) Commented() ([]byte, error) {
	raw, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	blockStyle(&doc)
	root := doc.Content[0]
	root.Content[0].HeadComment = f.head()
	defs := map[string]broker.ProductAttributeDefinition{}
	for _, d := range f.product.Attributes {
		defs[d.AttributeKey] = d
	}
	attrs := mapValue(mapValue(root, "products").Content[0], "attributes")
	for i := 0; i+1 < len(attrs.Content); i += 2 {
		key := attrs.Content[i].Value
		c := Describe(defs[key])
		if from := f.filled[key]; from != "" && from != "default" {
			c += "; from " + from
		}
		attrs.Content[i+1].LineComment = c
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func (f *File) head() string {
	p := f.product
	lines := []string{
		fmt.Sprintf("Plan file: one CREATE line of product %q (%s).", p.ProductKey, p.Name),
		"",
		"Check it:  emma plan check -f FILE      (saves nothing)",
		"Order it:  emma apply -f FILE           (saves the plan, shows the price, asks, orders)",
		"Change a value without editing:  --set products[0].attributes.KEY=VALUE",
		`A "<required: …>" value must be replaced before the plan is sent.`,
	}
	if needsPlacement(p) && f.filled[attrDataCenter] == "" && f.filled[attrConnector] == "" {
		lines = append(lines, "Placement: pass --provider and --location to fill "+attrConnector+", "+attrDataCenter+" and "+attrLocationID+".")
	}
	var optional []string
	width := 0
	for _, d := range p.Attributes {
		if !d.IsMandatory && f.filled[d.AttributeKey] == "" {
			width = max(width, len(d.AttributeKey))
		}
	}
	for _, d := range p.Attributes {
		if !d.IsMandatory && f.filled[d.AttributeKey] == "" {
			optional = append(optional, fmt.Sprintf("  %-*s  %s", width, d.AttributeKey, Describe(d)))
		}
	}
	if len(optional) > 0 {
		lines = append(lines, "", "Optional attributes (add under attributes):")
		lines = append(lines, optional...)
	}
	return strings.Join(lines, "\n")
}

// mapValue returns the value node of key in mapping node m.
func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// blockStyle drops the flow and quoting styles JSON input leaves on the
// nodes.
func blockStyle(n *yaml.Node) {
	n.Style = 0
	for _, c := range n.Content {
		blockStyle(c)
	}
}
