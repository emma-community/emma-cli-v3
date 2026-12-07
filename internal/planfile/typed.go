package planfile

import (
	"encoding/json"
	"slices"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// attrString is the catalogue's value type of a text attribute.
const attrString = "string"

// NumberLines are the productKeys of the lines of req whose attributes hold
// a number: the only lines [Stringify] can change, so the only products
// whose definitions are worth reading.
func NumberLines(req emma.PlanCheckRequest) []string {
	var keys []string
	for _, p := range req.Products {
		if p.Attributes == nil || slices.Contains(keys, p.ProductKey) {
			continue
		}
		for _, at := range *p.Attributes {
			if isNumber(at.Value) {
				keys = append(keys, p.ProductKey)
				break
			}
		}
	}
	return keys
}

// Stringify sends as text a number written for an attribute the catalogue
// types as a string, such as an SSH key id (customerKey=20940): the scalar
// rule reads 20940 as a number and the platform refuses a number there. The
// text is the number's JSON encoding, which the scalar rule made the text
// typed. Lines whose product has no definition in defs are left as they are.
func Stringify(req *emma.PlanCheckRequest, defs map[string]*emma.ProductDetail) {
	for _, p := range req.Products {
		d := defs[p.ProductKey]
		if d == nil || p.Attributes == nil {
			continue
		}
		for j, at := range *p.Attributes {
			if !isNumber(at.Value) || !stringTyped(d, at.AttributeKey) {
				continue
			}
			(*p.Attributes)[j].Value = numberText(at.Value)
		}
	}
}

func stringTyped(d *emma.ProductDetail, key string) bool {
	for _, def := range d.Attributes {
		if def.AttributeKey == key {
			return def.ValueType == attrString
		}
	}
	return false
}

func isNumber(v any) bool {
	switch v.(type) {
	case float64, float32, int, int64, int32, json.Number:
		return true
	}
	return false
}

// numberText is the JSON encoding of the number v, the text the scalar rule
// read it from.
func numberText(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	return string(b)
}
