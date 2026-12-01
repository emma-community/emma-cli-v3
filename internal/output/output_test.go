package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
)

type item struct {
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
	Count int    `json:"count"`
	Flag  string `json:"flag"`
}

var sample = View{
	Data:    NewList([]item{{ID: "a", Label: "first", Count: 1, Flag: "true"}, {ID: "b", Count: 2, Flag: "x"}}, 0, 20, 2),
	Headers: []string{"ID", "LABEL"},
	Rows:    [][]string{{"a", "first"}, {"bbbbbb", ""}},
	Names:   []string{"a", "b"},
}

func render(t *testing.T, f Format, v View) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Render(&buf, f, v); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestParseFormat(t *testing.T) {
	for _, s := range []string{"table", "json", "YAML", "name"} {
		f, err := ParseFormat(s)
		if err != nil || string(f) != strings.ToLower(s) {
			t.Errorf("%s: %v %v", s, f, err)
		}
	}
	if _, err := ParseFormat("wide"); err == nil {
		t.Error("wide accepted")
	}
	if !JSON.Structured() || !YAML.Structured() || Table.Structured() || Name.Structured() {
		t.Error("Structured")
	}
}

func TestRender_JSON(t *testing.T) {
	got := render(t, JSON, sample)
	var back struct {
		Items []item `json:"items"`
		Page  int    `json:"page"`
		Size  int    `json:"size"`
		Total int64  `json:"total"`
	}
	if err := json.Unmarshal([]byte(got), &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Items) != 2 || back.Size != 20 || back.Total != 2 || back.Items[1].ID != "b" {
		t.Errorf("round trip %+v", back)
	}
	for _, key := range []string{`"items"`, `"page": 0`, `"size": 20`, `"total": 2`} {
		if !strings.Contains(got, key) {
			t.Errorf("missing %s in %s", key, got)
		}
	}
}

func TestRender_EmptyListIsArray(t *testing.T) {
	got := render(t, JSON, View{Data: NewList[item](nil, 0, 20, 0)})
	if !strings.Contains(got, `"items": []`) {
		t.Errorf("nil items: %s", got)
	}
}

func TestRender_YAML(t *testing.T) {
	got := render(t, YAML, sample)
	want := `items:
  - id: a
    label: first
    count: 1
    flag: "true"
  - id: b
    count: 2
    flag: x
page: 0
size: 20
total: 2
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRender_YAMLError(t *testing.T) {
	var buf bytes.Buffer
	if err := Render(&buf, YAML, View{Data: func() {}}); err == nil {
		t.Error("unencodable data accepted")
	}
}

func TestRender_Name(t *testing.T) {
	if got := render(t, Name, sample); got != "a\nb\n" {
		t.Errorf("got %q", got)
	}
}

func TestRender_Table(t *testing.T) {
	got := render(t, Table, sample)
	want := "ID       LABEL\na        first\nbbbbbb   \n"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if got := render(t, Table, View{Headers: []string{"X"}}); got != "No items found.\n" {
		t.Errorf("empty: %q", got)
	}
	if got := render(t, Table, View{Rows: [][]string{{"k", "v"}}}); got != "k   v\n" {
		t.Errorf("headerless: %q", got)
	}
	if got := render(t, Table, View{Title: []string{"Product: x", ""}, Headers: []string{"A"}, Rows: [][]string{{"1"}}}); got != "Product: x\n\nA\n1\n" {
		t.Errorf("title: %q", got)
	}
	if got := render(t, JSON, View{Data: "<required: x> & y"}); got != "\"<required: x> & y\"\n" {
		t.Errorf("html escaped: %q", got)
	}
	if got := render(t, JSON, View{Title: []string{"not in json"}, Data: 1}); got != "1\n" {
		t.Errorf("title in json: %q", got)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestRender_WriteErrors(t *testing.T) {
	for _, f := range Formats {
		if err := Render(failWriter{}, f, sample); err == nil {
			t.Errorf("%s: write error swallowed", f)
		}
	}
	if err := Render(failWriter{}, Table, View{}); err == nil {
		t.Error("empty table: write error swallowed")
	}
	if err := Render(failWriter{}, Table, View{Rows: [][]string{{"x"}}}); err == nil {
		t.Error("headerless table: write error swallowed")
	}
	if err := Render(failWriter{}, Table, View{Title: []string{"t"}}); err == nil {
		t.Error("title: write error swallowed")
	}
}

func TestRenderError(t *testing.T) {
	apiErr := &emma.APIError{StatusCode: 404, Code: "NOT_FOUND", Message: "gone", Method: "GET", Path: "/v2/x",
		Details: json.RawMessage(`{"id":"1"}`)}

	var buf bytes.Buffer
	if err := RenderError(&buf, JSON, apiErr); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %s", buf.String())
	}
	if len(got) != 4 || got["status"] != float64(404) || got["code"] != "NOT_FOUND" || got["error"] != apiErr.Error() {
		t.Errorf("shape %v", got)
	}
	if d, _ := got["details"].(map[string]any); d["id"] != "1" {
		t.Errorf("details %v", got["details"])
	}

	buf.Reset()
	if err := RenderError(&buf, YAML, exitcode.Usagef("bad")); err != nil {
		t.Fatal(err)
	}
	if want := "error: bad\nstatus: null\ncode: USAGE\ndetails: null\n"; buf.String() != want {
		t.Errorf("yaml %q", buf.String())
	}

	for _, f := range []Format{Table, Name} {
		buf.Reset()
		if err := RenderError(&buf, f, errors.New("boom")); err != nil || buf.String() != "Error: boom\n" {
			t.Errorf("%s: %q %v", f, buf.String(), err)
		}
	}
}
