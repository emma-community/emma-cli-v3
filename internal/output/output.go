// Package output renders command results as a table, JSON, YAML or names.
//
//	View ──► format? ──► json  ──► Data as JSON (SDK types verbatim)
//	                 ├─► yaml  ──► the same JSON, as YAML (same keys, same order)
//	                 ├─► name  ──► Names, one per line
//	                 └─► table ──► Title lines, then Headers + Rows, column-aligned
//
// Lists are rendered as [List]: {items, page, size, total}.
package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"go.yaml.in/yaml/v3"
)

// Format is an output format, chosen with -o.
type Format string

// Output formats.
const (
	Table Format = "table"
	JSON  Format = "json"
	YAML  Format = "yaml"
	Name  Format = "name"
)

// Formats lists the formats -o accepts, the default first.
var Formats = []Format{Table, JSON, YAML, Name}

// ParseFormat returns the format called s.
func ParseFormat(s string) (Format, error) {
	for _, f := range Formats {
		if string(f) == strings.ToLower(s) {
			return f, nil
		}
	}
	return "", fmt.Errorf("unknown output format %q (want table, json, yaml or name)", s)
}

// Structured reports whether f is meant for programs (json or yaml).
func (f Format) Structured() bool { return f == JSON || f == YAML }

// View is a command's result in every form it can be rendered in.
type View struct {
	// Data is rendered by json and yaml.
	Data any
	// Title lines are rendered by table before the table, as they are.
	Title []string
	// Headers and Rows are rendered by table.
	Headers []string
	Rows    [][]string
	// Names are rendered by name, one per line: ids or names that another
	// command accepts.
	Names []string
}

// List is the JSON shape of every list: one page of items.
type List[T any] struct {
	Items []T   `json:"items"`
	Page  int   `json:"page"`
	Size  int   `json:"size"`
	Total int64 `json:"total"`
}

// NewList returns a page of items; a nil items renders as [].
func NewList[T any](items []T, page, size int, total int64) List[T] {
	if items == nil {
		items = []T{}
	}
	return List[T]{Items: items, Page: page, Size: size, Total: total}
}

// Render writes v to w in format f.
func Render(w io.Writer, f Format, v View) error {
	switch f {
	case JSON:
		return writeJSON(w, v.Data)
	case YAML:
		return writeYAML(w, v.Data)
	case Name:
		for _, n := range v.Names {
			if _, err := fmt.Fprintln(w, n); err != nil {
				return err
			}
		}
		return nil
	default:
		for _, l := range v.Title {
			if _, err := fmt.Fprintln(w, l); err != nil {
				return err
			}
		}
		return writeTable(w, v.Headers, v.Rows)
	}
}

func writeJSON(w io.Writer, data any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	// Values are printed for a terminal or a program, not embedded in HTML:
	// "<required: …>" stays as it is.
	enc.SetEscapeHTML(false)
	return enc.Encode(data)
}

// writeYAML renders the JSON encoding of data as YAML, so the keys are the
// JSON names in the JSON order, whatever yaml tags the types carry.
func writeYAML(w io.Writer, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encoding yaml: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("encoding yaml: %w", err)
	}
	blockStyle(&doc)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("encoding yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("encoding yaml: %w", err)
	}
	_, err = w.Write(buf.Bytes())
	return err
}

// blockStyle drops the flow and quoting styles JSON input leaves on the
// nodes; the encoder quotes again only the strings that need it.
func blockStyle(n *yaml.Node) {
	n.Style = 0
	for _, c := range n.Content {
		blockStyle(c)
	}
}

func writeTable(w io.Writer, headers []string, rows [][]string) error {
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "No items found.")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	if len(headers) > 0 {
		if _, err := fmt.Fprintln(tw, strings.Join(headers, "\t")); err != nil {
			return err
		}
	}
	for _, row := range rows {
		if _, err := fmt.Fprintln(tw, strings.Join(row, "\t")); err != nil {
			return err
		}
	}
	return tw.Flush()
}
