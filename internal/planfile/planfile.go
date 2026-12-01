// Package planfile reads plan files: the YAML or JSON documents of product
// lines that `emma plan check`, `emma plan create` and `emma apply` send as a
// deployment plan.
//
//	file ──► Parse ──► document ──► Set (each --set) ──► Request ──► emma.PlanCheckRequest
//
// A plan file is the SDK's plan request with three conveniences:
//
//	name: my-network               # the plan's name (required)
//	description: …                 # optional
//	products:                      # the product lines (at least one)
//	  - productKey: network
//	    operationType: CREATE      # default CREATE
//	    ephemeralId: …             # optional: minted when absent
//	    attributes:                # a map of key: value, or the SDK's
//	      name: my-network         # [{attributeKey, value}] list
//
// Every other field of a line (quantity, productInstanceId, links,
// answeredRelations, linkOperations, operationAttributes, origin) is the
// SDK's PlanProductWrite field as is. Unknown fields are an error, so a typo
// never silently drops a value.
package planfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/google/uuid"
	"go.yaml.in/yaml/v3"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// Read reads a whole plan file from r and parses it.
func Read(r io.Reader) (map[string]any, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("reading the plan file: %w", err)
	}
	return Parse(data)
}

// Parse parses a plan file, YAML or JSON (JSON is YAML), into a document of
// maps, lists and scalars.
func Parse(data []byte) (map[string]any, error) { return ParseDocument(data, "plan file") }

// ParseDocument parses any YAML or JSON document that must be a mapping,
// such as a preset file, into maps, lists and scalars; what names the file
// in errors.
func ParseDocument(data []byte, what string) (map[string]any, error) {
	var v any
	if err := yaml.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if v == nil {
		return nil, fmt.Errorf("%s: empty", what)
	}
	doc, ok := normalize(v).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: not a mapping", what)
	}
	return doc, nil
}

// normalize turns the map[any]any a YAML mapping with non-string keys
// decodes to into map[string]any, recursively, so the document encodes as
// JSON.
func normalize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			t[k] = normalize(e)
		}
		return t
	case map[any]any:
		m := make(map[string]any, len(t))
		for k, e := range t {
			m[fmt.Sprint(k)] = normalize(e)
		}
		return m
	case []any:
		for i, e := range t {
			t[i] = normalize(e)
		}
		return t
	}
	return v
}

// Request turns a document into the SDK's plan check request: attribute maps
// become [{attributeKey, value}] lists sorted by key, a line without an
// ephemeralId gets one from mint, and one without an operationType is a
// CREATE. It refuses a document that still holds a placeholder, names no
// plan or no product line, or has a field the SDK does not know.
func Request(doc map[string]any, mint func() uuid.UUID) (emma.PlanCheckRequest, error) {
	var req emma.PlanCheckRequest
	if p, ok := findPlaceholder(doc, ""); ok {
		return req, fmt.Errorf("plan file: %s is still the placeholder %q: set it in the file or with --set %s=VALUE",
			p.path, p.value, byKey(doc, p.path))
	}
	lines, ok := doc["products"].([]any)
	if !ok || len(lines) == 0 {
		return req, errors.New("plan file: products must be a list of at least one product line")
	}
	for i, l := range lines {
		line, ok := l.(map[string]any)
		if !ok {
			return req, fmt.Errorf("plan file: products[%d] is not a mapping", i)
		}
		for _, k := range []string{"attributes", "operationAttributes"} {
			if m, ok := line[k].(map[string]any); ok {
				line[k] = attributeList(m)
			}
		}
		if _, ok := line["ephemeralId"]; !ok {
			line["ephemeralId"] = mint().String()
		}
		if _, ok := line["operationType"]; !ok {
			line["operationType"] = string(broker.StageableOperationTypeCREATE)
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return req, fmt.Errorf("plan file: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, fmt.Errorf("plan file: %w", err)
	}
	if strings.TrimSpace(req.Name) == "" {
		return req, errors.New("plan file: name is required (the plan's name)")
	}
	for i, p := range req.Products {
		if p.ProductKey == "" {
			return req, fmt.Errorf("plan file: products[%d].productKey is required", i)
		}
	}
	return req, nil
}

func attributeList(m map[string]any) []any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]any{"attributeKey": k, "value": m[k]})
	}
	return out
}

// PlanRequest is the request that saves the plan req checks.
func PlanRequest(req emma.PlanCheckRequest) emma.PlanRequest {
	products := req.Products
	return emma.PlanRequest{Name: req.Name, Description: req.Description, PresetId: req.PresetId, Products: &products}
}

// Load reads a plan file, applies the --set expressions in order and
// returns the plan check request.
func Load(r io.Reader, sets []string, mint func() uuid.UUID) (emma.PlanCheckRequest, error) {
	doc, err := Read(r)
	if err != nil {
		return emma.PlanCheckRequest{}, err
	}
	for _, s := range sets {
		if err := Set(doc, s); err != nil {
			return emma.PlanCheckRequest{}, err
		}
	}
	return Request(doc, mint)
}

// placeholderPrefix starts every value `emma product template` leaves for
// the user to fill in, for example "<required: string>".
const placeholderPrefix = "<required"

// IsPlaceholder reports whether v is a template placeholder.
func IsPlaceholder(v any) bool {
	s, ok := v.(string)
	return ok && strings.HasPrefix(s, placeholderPrefix) && strings.HasSuffix(s, ">")
}

type placeholder struct{ path, value string }

// byKey rewrites a path products[N]… as products[KEY]… when line N's
// productKey is the only line of that key, the form --set takes too.
func byKey(doc map[string]any, path string) string {
	var n int
	var rest string
	if _, err := fmt.Sscanf(path, "products[%d]", &n); err != nil {
		return path
	}
	rest = path[strings.IndexByte(path, ']')+1:]
	lines, _ := doc["products"].([]any)
	if n >= len(lines) {
		return path
	}
	line, _ := lines[n].(map[string]any)
	key, _ := line["productKey"].(string)
	if key == "" || strings.ContainsAny(key, ".[]*") {
		return path
	}
	if i, err := byProductKey(lines, key, ""); err != nil || i != n {
		return path
	}
	return "products[" + key + "]" + rest
}

// findPlaceholder walks v depth first, maps in key order, and returns the
// first placeholder with its --set path.
func findPlaceholder(v any, path string) (placeholder, bool) {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := k
			if path != "" {
				p = path + "." + k
			}
			if found, ok := findPlaceholder(t[k], p); ok {
				return found, true
			}
		}
	case []any:
		for i, e := range t {
			if found, ok := findPlaceholder(e, fmt.Sprintf("%s[%d]", path, i)); ok {
				return found, true
			}
		}
	default:
		if IsPlaceholder(v) {
			return placeholder{path: path, value: v.(string)}, true
		}
	}
	return placeholder{}, false
}
