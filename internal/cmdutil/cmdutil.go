// Package cmdutil holds what every command shares: the I/O streams with
// their terminal seam, and the rule that the CLI never prompts without a
// terminal.
package cmdutil

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
)

// IOStreams are a command's standard streams and what it may ask of the
// terminal behind them. Tests replace the terminal functions.
type IOStreams struct {
	In  io.Reader
	Out io.Writer
	Err io.Writer

	// InTTY reports whether In is an interactive terminal. Without one the
	// CLI never prompts.
	InTTY func() bool
	// ReadPassword reads a line from the terminal without echoing it.
	ReadPassword func() (string, error)

	// in buffers In once, so that successive prompts (a confirmation, then
	// a re-confirmation) each read their own line.
	in *bufio.Reader
}

// reader returns the one buffered reader over In.
func (s *IOStreams) reader() *bufio.Reader {
	if s.in == nil {
		s.in = bufio.NewReader(s.In)
	}
	return s.in
}

// System returns the process's streams, with the real terminal checks.
func System() *IOStreams {
	fd := int(os.Stdin.Fd()) //nolint:gosec // a file descriptor fits an int
	return &IOStreams{
		In:  os.Stdin,
		Out: os.Stdout,
		Err: os.Stderr,
		InTTY: func() bool {
			return term.IsTerminal(fd)
		},
		ReadPassword: func() (string, error) {
			b, err := term.ReadPassword(fd)
			return string(b), err
		},
	}
}

// NoTTY is the error for a prompt that cannot be shown: hint names the flag
// that answers it, for example "--yes".
func NoTTY(what, hint string) error {
	return exitcode.Usagef("%s needs an answer, but stdin is not a terminal: pass %s", what, hint)
}

// Confirm asks a yes/no question. It returns nil when yes is set or the user
// answers y or yes; a usage error when there is no terminal to ask on, or
// when the user declines.
func (s *IOStreams) Confirm(yes bool, question string) error {
	if yes {
		return nil
	}
	if !s.InTTY() {
		return NoTTY(question, "--yes")
	}
	if _, err := fmt.Fprintf(s.Err, "%s [y/N] ", question); err != nil {
		return err
	}
	line, err := s.reader().ReadString('\n')
	if err != nil && line == "" {
		return exitcode.Usagef("aborted: no answer")
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return exitcode.Usagef("aborted")
}

// Secret asks for a secret on the terminal without echoing it. Without a
// terminal it fails with a usage error naming hint, the flag to pass.
func (s *IOStreams) Secret(prompt, hint string) (string, error) {
	if !s.InTTY() {
		return "", NoTTY(prompt, hint)
	}
	if _, err := fmt.Fprint(s.Err, prompt+": "); err != nil {
		return "", err
	}
	v, err := s.ReadPassword()
	_, _ = fmt.Fprintln(s.Err)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", prompt, err)
	}
	return strings.TrimSpace(v), nil
}

// ReadLine reads the first line of In, trimmed, for --client-secret-stdin.
func (s *IOStreams) ReadLine() (string, error) {
	line, err := s.reader().ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("reading stdin: %w", err)
	}
	return strings.TrimSpace(line), nil
}
