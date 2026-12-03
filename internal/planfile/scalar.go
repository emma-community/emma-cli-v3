package planfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// One scalar rule serves --set values, plan files and preset files (C17):
// a plain scalar is a number only when the JSON encoding of its value is the
// text itself (2, 4096, -3, 1.5); the words true and false are booleans and
// null is null; every other plain scalar is the string the user typed, so
// 1.10, 007, 0x1F, 1e3, ~, 2024-01-01 and #prod stay as written. A quoted
// scalar, or one tagged !!str, is a string. Flow collections ([..], {..})
// hold values of the same rule. A document that is valid JSON is read as
// JSON, whose numbers are numbers whatever their spelling.

// plainScalar is the value of unquoted text under the rule.
func plainScalar(text string) any {
	switch text {
	case "", "null":
		return nil
	case "true":
		return true
	case "false":
		return false
	}
	if i, err := strconv.ParseInt(text, 10, 64); err == nil && strconv.FormatInt(i, 10) == text {
		if int64(int(i)) == i {
			return int(i) // what the YAML library returned, so callers see no change
		}
		return i
	}
	if f, err := strconv.ParseFloat(text, 64); err == nil && !(f == 0 && math.Signbit(f)) {
		if b, err := json.Marshal(f); err == nil && string(b) == text {
			return f
		}
	}
	return text
}

// ParseValue reads the VALUE of a --set expression under the scalar rule.
func ParseValue(s string) (any, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return "", nil
	}
	switch t[0] {
	case '[', '{', '"', '\'':
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(t), &n); err != nil {
			return nil, fmt.Errorf("value %q is not a YAML value (quote it to make it a string): %w", s, err)
		}
		if len(n.Content) != 1 {
			return nil, fmt.Errorf("value %q is not a YAML value (quote it to make it a string)", s)
		}
		v, err := decodeNode(n.Content[0])
		if err != nil {
			return nil, fmt.Errorf("value %q: %w", s, err)
		}
		return v, nil
	}
	return plainScalar(t), nil
}

// ParseDocument parses any YAML or JSON document that must be a mapping,
// such as a preset file, into maps, lists and scalars under the scalar rule;
// what names the file in errors. A second document is an error.
func ParseDocument(data []byte, what string) (map[string]any, error) {
	if json.Valid(data) {
		return parseJSON(data, what)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var first yaml.Node
	if err := dec.Decode(&first); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: empty", what)
		}
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	var second yaml.Node
	switch err := dec.Decode(&second); {
	case errors.Is(err, io.EOF):
	case err != nil:
		return nil, fmt.Errorf("%s: %w", what, err)
	case !isEmptyDocument(&second):
		return nil, fmt.Errorf("%s: more than one document: the second document starts at line %d", what, second.Content[0].Line)
	}
	if isEmptyDocument(&first) {
		return nil, fmt.Errorf("%s: empty", what)
	}
	v, err := decodeNode(first.Content[0])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: not a mapping", what)
	}
	return doc, nil
}

// isEmptyDocument reports whether a decoded document has no content: a
// lone separator or only comments.
func isEmptyDocument(n *yaml.Node) bool {
	if n.Kind != yaml.DocumentNode || len(n.Content) == 0 {
		return true
	}
	c := n.Content[0]
	return c.Kind == yaml.ScalarNode && c.Tag == "!!null" && c.Value == "" && c.Style == 0
}

// parseJSON reads a JSON document: numbers are numbers in their JSON value.
func parseJSON(data []byte, what string) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if v == nil {
		return nil, fmt.Errorf("%s: empty", what)
	}
	doc, ok := jsonValue(v).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: not a mapping", what)
	}
	return doc, nil
}

// jsonValue turns the json.Number leaves into int64 or float64 (a number
// that is neither stays a json.Number, which encodes as it was written).
func jsonValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			t[k] = jsonValue(e)
		}
	case []any:
		for i, e := range t {
			t[i] = jsonValue(e)
		}
	case json.Number:
		if i, err := t.Int64(); err == nil {
			if int64(int(i)) == i {
				return int(i)
			}
			return i
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
	}
	return v
}

// decodeNode decodes a YAML node into maps, lists and scalars under the
// scalar rule. Aliases are followed, merge keys applied and a repeated key
// refused.
func decodeNode(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.AliasNode:
		return decodeNode(n.Alias)
	case yaml.ScalarNode:
		if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 || n.Tag == "!!str" && n.Style&yaml.TaggedStyle != 0 {
			return n.Value, nil
		}
		return plainScalar(n.Value), nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := decodeNode(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		return decodeMapping(n)
	}
	return nil, fmt.Errorf("line %d: unsupported YAML node", n.Line)
}

func decodeMapping(n *yaml.Node) (map[string]any, error) {
	out := make(map[string]any, len(n.Content)/2)
	seen := make(map[string]bool, len(n.Content)/2)
	var merges []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, val := n.Content[i], n.Content[i+1]
		if k.Kind == yaml.ScalarNode && k.Tag == "!!merge" {
			merges = append(merges, val)
			continue
		}
		if k.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("line %d: a mapping key must be a scalar", k.Line)
		}
		if seen[k.Value] {
			return nil, fmt.Errorf("line %d: mapping key %q already defined", k.Line, k.Value)
		}
		seen[k.Value] = true
		v, err := decodeNode(val)
		if err != nil {
			return nil, err
		}
		out[k.Value] = v
	}
	for _, m := range merges {
		sources := []*yaml.Node{m}
		if r := resolveAlias(m); r.Kind == yaml.SequenceNode {
			sources = r.Content
		}
		for _, s := range sources {
			v, err := decodeNode(s)
			if err != nil {
				return nil, err
			}
			from, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("line %d: a merge key needs a mapping", s.Line)
			}
			for k, e := range from {
				if !seen[k] {
					out[k] = e
				}
			}
		}
	}
	return out, nil
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// CheckKeys refuses a key of doc, at any depth, that equals a JSON field of
// the Go type of like only ignoring case: encoding/json would match it, the
// platform's own contract is case sensitive (C20). what names the file in
// errors. Values that are not shaped like the type, and maps of data such as
// attributes, are not descended into.
func CheckKeys(doc map[string]any, like any, what string) error {
	return checkKeys(doc, reflect.TypeOf(like), what, "")
}

func checkKeys(v any, t reflect.Type, what, path string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch val := v.(type) {
	case map[string]any:
		if t.Kind() != reflect.Struct {
			return nil
		}
		fields := jsonFields(t)
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, ok := fields[k]; ok {
				if err := checkKeys(val[k], fields[k], what, join(path, k)); err != nil {
					return err
				}
				continue
			}
			for name := range fields {
				if strings.EqualFold(name, k) {
					where := ""
					if path != "" {
						where = path + ": "
					}
					return fmt.Errorf("%s: %sfield %q must be written %q (field names are case sensitive)", what, where, k, name)
				}
			}
		}
	case []any:
		if t.Kind() != reflect.Slice && t.Kind() != reflect.Array {
			return nil
		}
		for i, e := range val {
			if err := checkKeys(e, t.Elem(), what, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// jsonFields maps the JSON names of t's exported fields to their types.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			if f.Anonymous && f.Type.Kind() == reflect.Struct {
				for k, ft := range jsonFields(f.Type) {
					out[k] = ft
				}
				continue
			}
			name = f.Name
		}
		out[name] = f.Type
	}
	return out
}
