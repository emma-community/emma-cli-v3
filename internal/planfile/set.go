package planfile

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// A --set expression is PATH=VALUE.
//
// PATH is a dotted path from the top of the plan file: map keys separated by
// ".", each optionally followed by list indexes in brackets, 0-based:
//
//	name
//	products[0].attributes.cpuCount
//	products[0].attributes.tags[1]
//
// A missing map key is created (as a map, or a list when an index follows).
// An index may name an existing element or the one just past the end, which
// appends. Keys cannot contain ".", "[" or "]".
//
// VALUE is read as one YAML value: 4 is a number, true a boolean, null a
// null, [a, b] a list, {k: v} a map, anything else a string. Quote it to
// force a string: name="007". An empty VALUE is the empty string.

// step is one step of a path: a map key, or a list index.
type step struct {
	key   string
	index int
	isIdx bool
}

func (s step) String() string {
	if s.isIdx {
		return fmt.Sprintf("[%d]", s.index)
	}
	return s.key
}

// parsePath parses the PATH of a --set expression.
func parsePath(path string) ([]step, error) {
	if path == "" {
		return nil, errors.New("empty path")
	}
	var steps []step
	for _, seg := range strings.Split(path, ".") {
		key, rest, _ := strings.Cut(seg, "[")
		if key == "" || strings.Contains(key, "]") {
			return nil, fmt.Errorf("path %q: segment %q needs a key before any [index]", path, seg)
		}
		steps = append(steps, step{key: key})
		if rest == "" && !strings.Contains(seg, "[") {
			continue
		}
		rest = "[" + rest
		for rest != "" {
			if rest[0] != '[' {
				return nil, fmt.Errorf("path %q: unexpected %q after an index", path, rest)
			}
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return nil, fmt.Errorf("path %q: unclosed [", path)
			}
			n, err := strconv.Atoi(rest[1:end])
			if err != nil || n < 0 {
				return nil, fmt.Errorf("path %q: index %q is not a number ≥ 0", path, rest[1:end])
			}
			steps = append(steps, step{index: n, isIdx: true})
			rest = rest[end+1:]
		}
	}
	return steps, nil
}

// ParseValue reads the VALUE of a --set expression as one YAML value.
func ParseValue(s string) (any, error) {
	if s == "" {
		return "", nil
	}
	var v any
	if err := yaml.Unmarshal([]byte(s), &v); err != nil {
		return nil, fmt.Errorf("value %q is not a YAML value (quote it to make it a string): %w", s, err)
	}
	return normalize(v), nil
}

// Set applies one PATH=VALUE expression to doc.
func Set(doc map[string]any, expr string) error {
	path, raw, ok := strings.Cut(expr, "=")
	if !ok {
		return fmt.Errorf("--set %q: want PATH=VALUE", expr)
	}
	steps, err := parsePath(strings.TrimSpace(path))
	if err != nil {
		return fmt.Errorf("--set: %w", err)
	}
	v, err := ParseValue(raw)
	if err != nil {
		return fmt.Errorf("--set %s: %w", path, err)
	}
	if err := setIn(doc, steps, v); err != nil {
		return fmt.Errorf("--set %s: %w", path, err)
	}
	return nil
}

// setIn sets v at steps below the map root, creating what is missing.
func setIn(root map[string]any, steps []step, v any) error {
	var cur any = root
	// put replaces cur in its parent, for a list that grew by appending.
	put := func(any) {}
	for i, s := range steps {
		last := i == len(steps)-1
		where := pathString(steps[:i])
		switch c := cur.(type) {
		case map[string]any:
			if s.isIdx {
				return fmt.Errorf("%s is a map: use .KEY, not [%d]", where, s.index)
			}
			if last {
				c[s.key] = v
				return nil
			}
			next, ok := c[s.key]
			if !ok || next == nil {
				next = empty(steps[i+1])
				c[s.key] = next
			}
			key := s.key
			put = func(n any) { c[key] = n }
			cur = next
		case []any:
			if !s.isIdx {
				return fmt.Errorf("%s is a list: use [INDEX], not .%s", where, s.key)
			}
			if s.index > len(c) {
				return fmt.Errorf("%s has %d element(s): index %d is past the end (use [%d] to append)", where, len(c), s.index, len(c))
			}
			if s.index == len(c) {
				var n any
				if !last {
					n = empty(steps[i+1])
				}
				c = append(c, n)
				put(c)
			}
			if last {
				c[s.index] = v
				return nil
			}
			if c[s.index] == nil {
				c[s.index] = empty(steps[i+1])
			}
			list, idx := c, s.index
			put = func(n any) { list[idx] = n }
			cur = c[s.index]
		default:
			return fmt.Errorf("%s is a %T, not a map or a list", where, cur)
		}
	}
	return nil
}

// empty is the container a missing step is created as: a list when the
// step below it is an index, else a map.
func empty(next step) any {
	if next.isIdx {
		return []any{}
	}
	return map[string]any{}
}

func pathString(steps []step) string {
	if len(steps) == 0 {
		return "the plan file"
	}
	var b strings.Builder
	for i, s := range steps {
		if i > 0 && !s.isIdx {
			b.WriteByte('.')
		}
		b.WriteString(s.String())
	}
	return b.String()
}
