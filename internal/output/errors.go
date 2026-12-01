package output

import (
	"fmt"
	"io"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
)

// RenderError writes err for a person or a program: under json and yaml it
// is the [exitcode.Report] {error, status, code, details}; otherwise one
// "Error: …" line.
func RenderError(w io.Writer, f Format, err error) error {
	switch f {
	case JSON:
		return writeJSON(w, exitcode.Describe(err))
	case YAML:
		return writeYAML(w, exitcode.Describe(err))
	default:
		_, werr := fmt.Fprintln(w, "Error:", err)
		return werr
	}
}
