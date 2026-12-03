package planfile

import (
	"encoding/json"
	"strings"
	"testing"
)

// stringy are the texts that the YAML library resolves to a non-string and
// that must stay the text the user typed (CLI-3, C17).
var stringy = []string{"1.10", "007", "0x1F", "1e3", "~", "2024-01-01", "#prod", "note: urgent", "+5", "1_000", "-0", "TRUE", "Null", "yes"}

// TestScalar_RoundTripRule checks the one scalar rule in --set, in a plan
// file and in a preset file: a plain scalar is a number only when its
// canonical re-encoding equals the text; everything else is a string.
func TestScalar_RoundTripRule(t *testing.T) {
	for _, s := range stringy {
		v, err := ParseValue(s)
		if err != nil || v != s {
			t.Errorf("--set value %q: got %#v (%v), want the string", s, v, err)
		}
		// In a file the same text, unquoted, is a plain scalar of a block
		// mapping; "#prod" and "note: urgent" need their own spelling there.
		if strings.ContainsAny(s, "#:") {
			continue
		}
		for _, parse := range []func([]byte) (map[string]any, error){
			Parse,
			func(b []byte) (map[string]any, error) { return ParseDocument(b, "preset file") },
		} {
			doc, err := parse([]byte("k: " + s + "\n"))
			if err != nil || doc["k"] != s {
				t.Errorf("file value %q: got %#v (%v), want the string", s, doc["k"], err)
			}
		}
	}
	// Old contract [guard]: what is a number, a bool or a null stays one.
	for text, want := range map[string]string{
		"2": "2", "4096": "4096", "-3": "-3", "1.5": "1.5", "true": "true", "false": "false", "null": "null",
		"[a, 2]": `["a",2]`, "[a, 2024-01-01]": `["a","2024-01-01"]`, "{k: 1.10}": `{"k":"1.10"}`, "[true, null, 1.5]": "[true,null,1.5]",
		`"007"`: `"007"`, "'1e3'": `"1e3"`,
	} {
		v, err := ParseValue(text)
		got, _ := json.Marshal(v)
		if err != nil || string(got) != want {
			t.Errorf("--set value %s: got %s (%v), want %s", text, got, err, want)
		}
	}
	doc, err := Parse([]byte("a: 2\nb: 1.5\nc: true\nd: null\ne: \"007\"\nf: 2024-01-01\ng: {h: 1.10}\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(doc)
	if want := `{"a":2,"b":1.5,"c":true,"d":null,"e":"007","f":"2024-01-01","g":{"h":"1.10"}}`; string(got) != want {
		t.Errorf("file: got %s want %s", got, want)
	}
	// A JSON file's numbers are JSON numbers, whatever their spelling.
	doc, err = Parse([]byte(`{"a": 1.0, "b": 0.50, "c": 12, "d": "1.10"}`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ = json.Marshal(doc)
	if want := `{"a":1,"b":0.5,"c":12,"d":"1.10"}`; string(got) != want {
		t.Errorf("json file: got %s want %s", got, want)
	}
}

// TestScalar_Files checks the quoting spellings and the other document
// shapes of the rule.
func TestScalar_Files(t *testing.T) {
	doc, err := Parse([]byte("a: '#prod'\nb: \"note: urgent\"\nc: !!str 5\nd: &x {k: 1.10}\ne: *x\nf:\n  <<: *x\n  z: 007\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(doc)
	want := `{"a":"#prod","b":"note: urgent","c":"5","d":{"k":"1.10"},"e":{"k":"1.10"},"f":{"k":"1.10","z":"007"}}`
	if string(got) != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	if _, err := Parse([]byte("a: 1\na: 2\n")); err == nil || !strings.Contains(err.Error(), "already defined") {
		t.Errorf("duplicate key: %v", err)
	}
}
