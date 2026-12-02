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
// ".", each optionally followed by list selectors in brackets:
//
//	name
//	products[0].attributes.cpuCount               index, 0-based
//	products[virtual-machine].attributes.cpuCount  the one line of that productKey
//	products[*].attributes.providerAccountId       every line that has the key
//	products[0].attributes.tags[1]
//
// A missing map key is created (as a map, or a list when an index follows).
// An index may name an existing element or the one just past the end, which
// appends. [KEY] (not a number) names the one element whose productKey is
// KEY; none or several is an error. [*] sets the value in every element
// where the rest of the path already exists, and is an error when there is
// none: it fills a key the lines have, it adds it to none. Keys cannot
// contain ".", "[" or "]".
//
// VALUE is read as one YAML value: 4 is a number, true a boolean, null a
// null, [a, b] a list, {k: v} a map, anything else a string. Quote it to
// force a string: name="007". An empty VALUE is the empty string.

// step is one step of a path: a map key, or a list selector: an index, a
// productKey (sel) or every element (all).
type step struct {
	key   string
	index int
	isIdx bool
	sel   string
	all   bool
}

// isList reports whether s selects in a list.
func (s step) isList() bool { return s.isIdx || s.sel != "" || s.all }

func (s step) String() string {
	switch {
	case s.all:
		return "[*]"
	case s.sel != "":
		return "[" + s.sel + "]"
	case s.isIdx:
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
			st, err := selector(rest[1:end])
			if err != nil {
				return nil, fmt.Errorf("path %q: %w", path, err)
			}
			steps = append(steps, st)
			rest = rest[end+1:]
		}
	}
	return steps, nil
}

// selector parses what stands between [ and ]: a number is an index, * every
// element, anything else a productKey.
func selector(s string) (step, error) {
	switch {
	case s == "*":
		return step{all: true}, nil
	case s == "":
		return step{}, errors.New("empty []")
	case s[0] == '-' || (s[0] >= '0' && s[0] <= '9'):
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return step{}, fmt.Errorf("index %q is not a number ≥ 0", s)
		}
		return step{index: n, isIdx: true}, nil
	}
	return step{sel: s}, nil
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
			if s.isList() {
				return fmt.Errorf("%s is a map: use .KEY, not %s", where, s)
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
			if !s.isList() {
				return fmt.Errorf("%s is a list: use [INDEX], not .%s", where, s.key)
			}
			if s.all {
				return setAll(c, steps, i, v)
			}
			if s.sel != "" {
				n, err := byProductKey(c, s.sel, where)
				if err != nil {
					return err
				}
				s = step{index: n, isIdx: true}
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

// byProductKey is the index of the one element of list whose productKey is
// key.
func byProductKey(list []any, key, where string) (int, error) {
	found := -1
	for i, e := range list {
		if m, ok := e.(map[string]any); ok && m["productKey"] == key {
			if found >= 0 {
				return 0, fmt.Errorf("%s has several elements of productKey %q (%d and %d): use the index", where, key, found, i)
			}
			found = i
		}
	}
	if found < 0 {
		return 0, fmt.Errorf("%s has no element of productKey %q", where, key)
	}
	return found, nil
}

// setAll sets v below every element of list, the steps[at] [*] of steps,
// where the rest of the path already exists.
func setAll(list []any, steps []step, at int, v any) error {
	rest := steps[at+1:]
	n := 0
	for i, e := range list {
		if len(rest) == 0 {
			list[i] = v
			n++
			continue
		}
		m, ok := e.(map[string]any)
		if !ok || !exists(m, rest) {
			continue
		}
		if err := setIn(m, rest, v); err != nil {
			return err
		}
		n++
	}
	switch {
	case n > 0:
	case len(list) == 0:
		return fmt.Errorf("%s is empty", pathString(steps[:at]))
	default:
		return fmt.Errorf("no element of %s has %s", pathString(steps[:at]), pathString(rest))
	}
	return nil
}

// exists reports whether every map key of steps is present below m; list
// steps must name existing elements.
func exists(m map[string]any, steps []step) bool {
	var cur any = m
	for _, s := range steps {
		switch c := cur.(type) {
		case map[string]any:
			next, ok := c[s.key]
			if s.isList() || !ok {
				return false
			}
			cur = next
		case []any:
			switch {
			case s.isIdx && s.index < len(c):
				cur = c[s.index]
			case s.sel != "":
				n, err := byProductKey(c, s.sel, "")
				if err != nil {
					return false
				}
				cur = c[n]
			default:
				return false
			}
		default:
			return false
		}
	}
	return true
}

// empty is the container a missing step is created as: a list when the
// step below it is an index, else a map.
func empty(next step) any {
	if next.isList() {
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
		if i > 0 && !s.isList() {
			b.WriteByte('.')
		}
		b.WriteString(s.String())
	}
	return b.String()
}
