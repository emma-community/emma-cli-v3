package planfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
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
	// Connector, when set, is the connectorName the platform orders
	// Location's provider through (`emma provider accounts`); else the
	// provider code, lower-cased.
	Connector string
	// Template, when set, fills templateId and driverProfile.
	Template *emma.Template
	// ID is the ephemeralId of the product's line, which the platform's
	// resolutions and the other lines' links name it by.
	ID uuid.UUID
}

// File is a starter plan file: a CREATE line of one product, its attributes
// in the product's order, and, once [File.AddTopology] ran, a line for each
// product the platform says it needs, linked to the lines they belong to.
type File struct {
	Name     string `json:"name"`
	Products []Line `json:"products"`

	product *emma.ProductDetail
	// meta describes Products[i]; reused are the instances lines link to
	// instead of creating them.
	meta   []lineMeta
	reused []Reuse
	loc    *emma.Location
	conn   string
}

// Line is one product line of a starter plan file. A one-line file leaves
// out the ephemeralId, which plan check mints.
type Line struct {
	ProductKey    string `json:"productKey"`
	OperationType string `json:"operationType"`
	EphemeralID   string `json:"ephemeralId,omitempty"`
	Quantity      int    `json:"quantity,omitempty"`
	Links         []Link `json:"links,omitempty"`
	Attributes    Attrs  `json:"attributes"`
}

// Link is one link of a [Line] to another line (counterpartEphemeralId) or
// to a running instance (counterpartProductInstanceId), named from the
// line's side of the relationship as the platform states it.
//
// A configuration link (a Kubernetes cluster's node group) names no line and
// no instance: it carries the configuration's own id
// (counterpartConfigurationId), the configured product
// (counterpartProductKey), its values (configuration) and the
// relationship's own attributes (linkAttributes), as the broker's LinkRef
// does, on the FROM side. Every field of it is left out when unset, so a
// file without one reads and writes as before.
type Link struct {
	Side                         string `json:"side"`
	CounterpartEphemeralID       string `json:"counterpartEphemeralId,omitempty"`
	CounterpartProductInstanceID string `json:"counterpartProductInstanceId,omitempty"`
	CounterpartConfigurationID   string `json:"counterpartConfigurationId,omitempty"`
	CounterpartProductKey        string `json:"counterpartProductKey,omitempty"`
	// Configuration and LinkAttributes are pointers, as in the SDK, so a
	// Link stays comparable.
	Configuration  *broker.LinkConfiguration `json:"configuration,omitempty"`
	LinkAttributes *map[string]any           `json:"linkAttributes,omitempty"`
}

// lineMeta is what the commented output says about a line.
type lineMeta struct {
	id     uuid.UUID
	detail *emma.ProductDetail
	filled map[string]string // attribute key → where its value came from
	// defs are definitions the line's comments use instead of the
	// product's: the attributes the platform made mandatory here.
	defs   map[string]broker.ProductAttributeDefinition
	member bool // created with the line it links to
}

// Reuse is a running instance the plan links to instead of creating it.
type Reuse struct {
	ProductKey string
	InstanceID uuid.UUID
	// By is who chose it: "--use" or "the platform".
	By string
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
	filled := map[string]string{}
	f := &File{Name: in.Name, product: in.Product, loc: in.Location, conn: in.Connector,
		meta: []lineMeta{{id: in.ID, detail: in.Product, filled: filled}}}
	placed := placement(in)
	var attrs Attrs
	for _, d := range in.Product.Attributes {
		switch v, from, ok := placed(d.AttributeKey); {
		case ok:
			attrs = append(attrs, Attr{d.AttributeKey, v})
			filled[d.AttributeKey] = from
		case !d.IsMandatory:
			continue
		case d.AttributeKey == attrName && d.ValueType == "string":
			attrs = append(attrs, Attr{d.AttributeKey, in.Name})
		case d.DefaultValue != nil:
			attrs = append(attrs, Attr{d.AttributeKey, d.DefaultValue})
			filled[d.AttributeKey] = "default"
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
		conn := in.Connector
		if conn == "" {
			conn = strings.ToLower(l.ProviderCode)
		}
		vals[attrConnector], vals[attrDataCenter], vals[attrLocationID] = conn, l.Code, l.Id.String()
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

// Commented renders f as YAML for a person: a head comment saying what each
// line is for, how to use the file and which attributes are optional, a
// comment on each attribute saying what it is and where its value came
// from, and one on each link naming the line or instance it points at.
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
	for i, line := range mapValue(root, "products").Content {
		m := f.meta[i]
		attrs := mapValue(line, "attributes")
		for j := 0; j+1 < len(attrs.Content); j += 2 {
			key := attrs.Content[j].Value
			c := Describe(m.def(key))
			if from := m.filled[key]; from != "" && from != "default" {
				c += "; from " + from
			}
			attrs.Content[j+1].LineComment = c
		}
		if links := mapValue(line, "links"); links != nil {
			for j, l := range links.Content {
				l.Style = yaml.FlowStyle
				l.LineComment = f.linkComment(f.Products[i].Links[j])
			}
		}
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

// def is the definition of key the line's comments describe.
func (m lineMeta) def(key string) broker.ProductAttributeDefinition {
	if d, ok := m.defs[key]; ok {
		return d
	}
	for _, d := range m.detail.Attributes {
		if d.AttributeKey == key {
			return d
		}
	}
	return broker.ProductAttributeDefinition{AttributeKey: key, ValueType: "value"}
}

// linkComment names what l points at.
func (f *File) linkComment(l Link) string {
	if l.CounterpartConfigurationID != "" {
		return "configuration of " + l.CounterpartProductKey
	}
	if l.CounterpartProductInstanceID != "" {
		for _, r := range f.reused {
			if r.InstanceID.String() == l.CounterpartProductInstanceID {
				return "existing " + r.ProductKey + ", reused (" + r.By + ")"
			}
		}
		return "existing instance"
	}
	for i, m := range f.meta {
		if m.id.String() == l.CounterpartEphemeralID {
			return f.ref(i)
		}
	}
	return ""
}

// ref names line i: products[i] (KEY).
func (f *File) ref(i int) string {
	return fmt.Sprintf("products[%d] (%s)", i, f.Products[i].ProductKey)
}

func (f *File) head() string {
	p := f.product
	var lines []string
	if len(f.Products) == 1 && len(f.reused) == 0 {
		lines = append(lines,
			fmt.Sprintf("Plan file: one CREATE line of product %q (%s).", p.ProductKey, p.Name),
			"",
			"Check it:  emma plan check -f FILE      (saves nothing)",
			"Order it:  emma apply -f FILE           (saves the plan, shows the price, asks, orders)",
			"Change a value without editing:  --set products[0].attributes.KEY=VALUE",
			`A "<required: …>" value must be replaced before the plan is sent.`)
	} else {
		lines = append(lines, f.topologyHead()...)
	}
	if needsPlacement(p) && f.meta[0].filled[attrDataCenter] == "" && f.meta[0].filled[attrConnector] == "" {
		lines = append(lines, "Placement: pass --provider and --location to fill "+attrConnector+", "+attrDataCenter+" and "+attrLocationID+".")
	}
	var optional []string
	width := 0
	filled := f.meta[0].filled
	for _, d := range p.Attributes {
		if !d.IsMandatory && filled[d.AttributeKey] == "" && !f.Products[0].Attributes.has(d.AttributeKey) {
			width = max(width, len(d.AttributeKey))
		}
	}
	for _, d := range p.Attributes {
		if !d.IsMandatory && filled[d.AttributeKey] == "" && !f.Products[0].Attributes.has(d.AttributeKey) {
			optional = append(optional, fmt.Sprintf("  %-*s  %s", width, d.AttributeKey, Describe(d)))
		}
	}
	if len(optional) > 0 {
		head := "Optional attributes (add under attributes):"
		if len(f.Products) > 1 {
			head = fmt.Sprintf("Optional attributes of %s (add under its attributes):", f.ref(0))
		}
		lines = append(lines, "", head)
		lines = append(lines, optional...)
	}
	return strings.Join(lines, "\n")
}

// has reports whether a holds key.
func (a Attrs) has(key string) bool {
	for _, at := range a {
		if at.Key == key {
			return true
		}
	}
	return false
}

// topologyHead is the head of a file of several lines: what each line is
// for and which of its values are open, the reused instances, and how to
// use the file.
func (f *File) topologyHead() []string {
	p := f.product
	lines := []string{
		fmt.Sprintf("Plan file: %d CREATE lines: product %q (%s) and what the platform", len(f.Products), p.ProductKey, p.Name),
		"says it needs: the products created with it and its prerequisites, linked.",
		"",
	}
	kw := 0
	for _, l := range f.Products {
		kw = max(kw, len(l.ProductKey))
	}
	iw := len(fmt.Sprintf("products[%d]", len(f.Products)-1))
	for i, l := range f.Products {
		s := fmt.Sprintf("  %-*s  %-*s  %s", iw, fmt.Sprintf("products[%d]", i), kw, l.ProductKey, f.role(i))
		var open []string
		for _, at := range l.Attributes {
			if IsPlaceholder(at.Value) {
				open = append(open, at.Key)
			}
		}
		if len(open) > 0 {
			s += "; open: " + strings.Join(open, ", ")
		}
		lines = append(lines, s)
	}
	if len(f.reused) > 0 {
		lines = append(lines, "", "Reused, not created (the lines link to them):")
		for _, r := range f.reused {
			lines = append(lines, fmt.Sprintf("  %-*s  %s  (%s)", kw, r.ProductKey, r.InstanceID, r.By))
		}
	}
	return append(lines,
		"",
		"Check it:  emma plan check -f FILE      (saves nothing)",
		"Order it:  emma apply -f FILE           (saves the plan, shows the price, asks, orders)",
		"Change a value without editing:  --set 'products[KEY].attributes.ATTR=VALUE'",
		"  (KEY: the line's productKey, or its index); --set 'products[*].attributes.ATTR=VALUE'",
		"  sets ATTR on every line that has it.",
		`A "<required: …>" value must be replaced before the plan is sent.`,
		"Set "+p.ProductKey+"'s own values when templating, and the platform fills what it derives",
		"from them on the other lines (a volume's size from the machine's type):",
		"  emma product template "+p.ProductKey+" … --set 'products["+p.ProductKey+"].attributes.ATTR=VALUE'",
		"Reuse a running instance instead of a line (and what only it needed):",
		"  emma product template "+p.ProductKey+" … --use KEY=INSTANCE_ID")
}

// role says what line i is for.
func (f *File) role(i int) string {
	if i == 0 {
		return "the product asked for"
	}
	id := f.meta[i].id.String()
	var refs []string
	if f.meta[i].member {
		for _, l := range f.Products[i].Links {
			for j, m := range f.meta {
				if m.id.String() == l.CounterpartEphemeralID {
					refs = append(refs, fmt.Sprintf("products[%d]", j))
				}
			}
		}
		return "created with " + strings.Join(refs, ", ")
	}
	for j, l := range f.Products {
		for _, k := range l.Links {
			if k.CounterpartEphemeralID == id && !f.meta[j].member {
				refs = append(refs, fmt.Sprintf("products[%d]", j))
			}
		}
	}
	if len(refs) == 0 {
		return "added by the platform"
	}
	return "needed by " + strings.Join(refs, ", ")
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
