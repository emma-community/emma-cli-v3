package planfile

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseDocument_Refusals(t *testing.T) {
	for _, tc := range []struct {
		name, doc, want string
	}{
		{"second document unreadable", "a: 1\n---\n[unclosed\n", "preset file:"},
		{"comment only", "# nothing here\n", "empty"},
		{"separator only", "---\n", "empty"},
		{"json null", "null", "empty"},
		{"json list", "[1, 2]", "not a mapping"},
		{"yaml list", "- a\n- b\n", "not a mapping"},
		{"duplicate key in a value", "a:\n  b: 1\n  b: 2\n", "already defined"},
		{"key that is not a scalar", "? [a]\n: b\n", "must be a scalar"},
		{"merge of a scalar", "a: &x 5\nb:\n  <<: *x\n", "needs a mapping"},
		{"merge source with a repeated key", "b:\n  <<: {x: 1, x: 2}\n", "already defined"},
		{"unreadable", "a: [1\n", "preset file:"},
	} {
		_, err := ParseDocument([]byte(tc.doc), "preset file")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
}

func TestParseDocument_MergeKeys(t *testing.T) {
	doc := "base: &b {x: 1, y: 2}\nmore: &m {z: 3}\none:\n  <<: *b\n  y: 9\nmany:\n  <<: [*b, *m]\n"
	got, err := ParseDocument([]byte(doc), "f")
	if err != nil {
		t.Fatal(err)
	}
	if want := (map[string]any{"x": 1, "y": 9}); !reflect.DeepEqual(got["one"], want) {
		t.Errorf("one = %#v, want %#v", got["one"], want)
	}
	if want := (map[string]any{"x": 1, "y": 2, "z": 3}); !reflect.DeepEqual(got["many"], want) {
		t.Errorf("many = %#v, want %#v", got["many"], want)
	}
}

func TestParseDocument_JSONNested(t *testing.T) {
	got, err := ParseDocument([]byte(`{"a": [1, {"b": 2.5, "c": "007"}], "d": 12345678901234567890}`), "f")
	if err != nil {
		t.Fatal(err)
	}
	list, _ := got["a"].([]any)
	if len(list) != 2 || list[0] != 1 {
		t.Fatalf("a = %#v", got["a"])
	}
	if m, _ := list[1].(map[string]any); m["b"] != 2.5 || m["c"] != "007" {
		t.Errorf("a[1] = %#v", list[1])
	}
	if got["d"] != 1.2345678901234567e19 {
		t.Errorf("d = %#v, want a float beyond int64", got["d"])
	}
}

func TestParseValue_Refusals(t *testing.T) {
	for _, s := range []string{"{a: 1, a: 2}", "[{k: 1, k: 2}]", "[1", "'open"} {
		if v, err := ParseValue(s); err == nil {
			t.Errorf("ParseValue(%q) = %#v, want an error", s, v)
		}
	}
	if v, err := ParseValue("9223372036854775808"); err != nil || v != 9.223372036854775808e18 && v != "9223372036854775808" {
		t.Errorf("a number beyond int64 = %#v (%v)", v, err)
	}
}

type embedded struct {
	Inner string `json:"inner"`
}

type shaped struct {
	embedded
	Skipped string `json:"-"`
	Plain   string
	Name    string `json:"name,omitempty"`
	hidden  string
}

func TestCheckKeys_FieldKinds(t *testing.T) {
	_ = shaped{}.hidden
	like := shaped{}
	for _, tc := range []struct {
		name string
		doc  map[string]any
		want string // "" = accepted
	}{
		{"embedded field is promoted", map[string]any{"inner": "x"}, ""},
		{"embedded field in the wrong case", map[string]any{"Inner": "x"}, `must be written "inner"`},
		{"field without a tag is its Go name", map[string]any{"Plain": "x"}, ""},
		{"untagged field in the wrong case", map[string]any{"plain": "x"}, `must be written "Plain"`},
		{"skipped field is not a name", map[string]any{"Skipped": "x"}, ""},
		{"list where a string is declared is not descended", map[string]any{"name": []any{map[string]any{"NAME": 1}}}, ""},
	} {
		err := CheckKeys(tc.doc, like, "file")
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: error %v, want %q", tc.name, err, tc.want)
		}
	}
}
