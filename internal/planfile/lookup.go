package planfile

import (
	"slices"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// RootID is the ephemeralId of the product's line.
func (f *File) RootID() uuid.UUID { return f.meta[0].id }

// Value is the product line's value of key, when it has one that is not a
// placeholder.
func (f *File) Value(key string) (any, bool) {
	for _, at := range f.Products[0].Attributes {
		if at.Key == key && !IsPlaceholder(at.Value) {
			return at.Value, true
		}
	}
	return nil, false
}

// Unanswered reports whether the product line's key is a placeholder that
// names no value it could take: the platform neither settled it nor said
// what it may be.
func (f *File) Unanswered(key string) bool {
	for _, at := range f.Products[0].Attributes {
		if at.Key == key {
			return IsPlaceholder(at.Value) && len(permitted(f.meta[0].def(key))) == 0
		}
	}
	return false
}

// Given reports whether --set gave the product line's key its value.
func (f *File) Given(key string) bool { return f.meta[0].filled[key] == "--set" }

// SetRoot sets key on the product line to v, which came from from, adding
// it when the line lacks it.
func (f *File) SetRoot(key string, v any, from string) {
	attrs := &f.Products[0].Attributes
	if i := slices.IndexFunc(*attrs, func(a Attr) bool { return a.Key == key }); i >= 0 {
		(*attrs)[i].Value = v
	} else {
		*attrs = append(*attrs, Attr{key, v})
	}
	f.meta[0].filled[key] = from
}

// Require makes key a value the product line still needs when it has
// none: a placeholder that says what it wants, which plan check, plan
// create and apply refuse to send. A value already there is kept.
func (f *File) Require(key, want string) {
	if f.Products[0].Attributes.has(key) {
		return
	}
	f.Products[0].Attributes = append(f.Products[0].Attributes, Attr{key, placeholderPrefix + ": " + want + ">"})
}

// RequireOn makes key a value every line of productKey still needs when
// the line has none, as [File.Require] does for the product's line.
func (f *File) RequireOn(productKey, key, want string) {
	for i := range f.Products {
		if l := &f.Products[i]; l.ProductKey == productKey && !l.Attributes.has(key) {
			l.Attributes = append(l.Attributes, Attr{key, placeholderPrefix + ": " + want + ">"})
		}
	}
}

// Fill sets key on every line where it is a placeholder to v, which came
// from from.
func (f *File) Fill(key string, v any, from string) {
	for i := range f.Products {
		for j, at := range f.Products[i].Attributes {
			if at.Key == key && IsPlaceholder(at.Value) {
				f.Products[i].Attributes[j].Value = v
				f.meta[i].filled[key] = from
			}
		}
	}
}

// Offer makes key's placeholder on every line where it is one name the
// values it may take.
func (f *File) Offer(key string, values []string) {
	opts := make([]broker.SuppliedAttributeOption, 0, len(values))
	for _, v := range values {
		opts = append(opts, broker.SuppliedAttributeOption{Value: v})
	}
	for i := range f.Products {
		for j, at := range f.Products[i].Attributes {
			if at.Key == key && IsPlaceholder(at.Value) {
				d := f.meta[i].def(key)
				d.PermittedValues = &opts
				f.meta[i].setDef(d)
				f.Products[i].Attributes[j].Value = Placeholder(d)
			}
		}
	}
}

// PriceLines are f's lines as a price request's: each line's values but
// its placeholders, and the lines and instances it links to as its
// parents.
func (f *File) PriceLines() []emma.PriceLine {
	out := make([]emma.PriceLine, 0, len(f.Products))
	for i, l := range f.Products {
		line := emma.PriceLine{EphemeralId: f.meta[i].id, ProductKey: l.ProductKey}
		var attrs []broker.ProductAttributeValue
		for _, at := range l.Attributes {
			if !IsPlaceholder(at.Value) {
				attrs = append(attrs, broker.ProductAttributeValue{AttributeKey: at.Key, Value: at.Value})
			}
		}
		if attrs != nil {
			line.Attributes = &attrs
		}
		// A quote names what a line is attached to in parents, and only its
		// configurations in links: the broker refuses a link to a line or an
		// instance there.
		var parents []broker.PriceRequestParent
		var configs []broker.PriceRequest_Products_Links_Item
		for _, k := range l.Links {
			switch {
			case k.CounterpartConfigurationID != "":
				configs = append(configs, k.priceLink())
			case k.CounterpartEphemeralID != "":
				id := uuid.MustParse(k.CounterpartEphemeralID)
				parents = append(parents, broker.PriceRequestParent{ParentEphemeralId: &id})
			case k.CounterpartProductInstanceID != "":
				id := uuid.MustParse(k.CounterpartProductInstanceID)
				parents = append(parents, broker.PriceRequestParent{ParentProductInstanceId: &id})
			}
		}
		if parents != nil {
			line.Parents = &parents
		}
		if configs != nil {
			line.Links = &configs
		}
		if l.Quantity > 1 {
			q := l.Quantity
			line.Quantity = &q
		}
		out = append(out, line)
	}
	return out
}

// priceLink is configuration link l as a quote line's link.
func (l Link) priceLink() broker.PriceRequest_Products_Links_Item {
	out := broker.PriceRequest_Products_Links_Item{
		Side:                       broker.LinkSide(l.Side),
		CounterpartConfigurationId: uuid.MustParse(l.CounterpartConfigurationID),
		Configuration:              l.Configuration,
		LinkAttributes:             l.LinkAttributes,
	}
	if l.CounterpartProductKey != "" {
		key := l.CounterpartProductKey
		out.CounterpartProductKey = &key
	}
	return out
}

// HasAttribute reports whether the product has the attribute key.
func HasAttribute(p *emma.ProductDetail, key string) bool {
	return slices.ContainsFunc(p.Attributes, func(d broker.ProductAttributeDefinition) bool { return d.AttributeKey == key })
}

// PermittedValues are the values the product's attribute key may take.
func PermittedValues(p *emma.ProductDetail, key string) []string {
	for _, d := range p.Attributes {
		if d.AttributeKey == key {
			return permitted(d)
		}
	}
	return nil
}
