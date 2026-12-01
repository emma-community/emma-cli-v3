package cmdutil

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
)

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("broken pipe") }

func streams(in string, tty bool) (*IOStreams, *bytes.Buffer) {
	errBuf := &bytes.Buffer{}
	return &IOStreams{
		In: strings.NewReader(in), Out: &bytes.Buffer{}, Err: errBuf,
		InTTY:        func() bool { return tty },
		ReadPassword: func() (string, error) { return " s3cret \n", nil },
	}, errBuf
}

func TestConfirm(t *testing.T) {
	tests := []struct {
		name string
		in   string
		tty  bool
		yes  bool
		ok   bool
	}{
		{"yes flag, no tty", "", false, true, true},
		{"no tty never prompts", "y\n", false, false, false},
		{"answer y", "y\n", true, false, true},
		{"answer YES", " YES \n", true, false, true},
		{"answer n", "n\n", true, false, false},
		{"empty answer", "\n", true, false, false},
		{"eof", "", true, false, false},
		{"answer without newline", "y", true, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, errBuf := streams(tt.in, tt.tty)
			err := s.Confirm(tt.yes, "Delete it?")
			if (err == nil) != tt.ok {
				t.Fatalf("err %v, want ok=%v", err, tt.ok)
			}
			if err != nil && exitcode.Of(err) != exitcode.Usage {
				t.Errorf("exit code %d", exitcode.Of(err))
			}
			prompted := strings.Contains(errBuf.String(), "Delete it? [y/N]")
			if prompted != (tt.tty && !tt.yes) {
				t.Errorf("prompted=%v", prompted)
			}
		})
	}
	s, _ := streams("", false)
	if err := s.Confirm(false, "Delete it?"); !strings.Contains(err.Error(), "pass --yes") {
		t.Errorf("hint missing: %v", err)
	}
}

// TestConfirm_Twice reads one answer per prompt from the same stdin: a
// re-confirmation must not find its line swallowed by the first prompt.
func TestConfirm_Twice(t *testing.T) {
	s, _ := streams("y\nn\n", true)
	if err := s.Confirm(false, "Order it?"); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := s.Confirm(false, "Order the changed plan?"); err == nil || err.Error() != "aborted" {
		t.Fatalf("second: %v", err)
	}
}

func TestSecret(t *testing.T) {
	s, errBuf := streams("", true)
	v, err := s.Secret("Client secret", "--client-secret")
	if err != nil || v != "s3cret" || !strings.Contains(errBuf.String(), "Client secret: ") {
		t.Errorf("tty: %q %v %q", v, err, errBuf.String())
	}

	s, errBuf = streams("", false)
	_, err = s.Secret("Client secret", "--client-secret or --client-secret-stdin")
	if err == nil || exitcode.Of(err) != exitcode.Usage || !strings.Contains(err.Error(), "pass --client-secret") || errBuf.Len() != 0 {
		t.Errorf("no tty: %v, stderr %q", err, errBuf.String())
	}

	s, _ = streams("", true)
	s.ReadPassword = func() (string, error) { return "", errors.New("eof") }
	if _, err := s.Secret("Client secret", "--x"); err == nil {
		t.Error("read error swallowed")
	}
}

func TestReadLine(t *testing.T) {
	s, _ := streams("  abc  \nrest\n", false)
	if v, err := s.ReadLine(); err != nil || v != "abc" {
		t.Errorf("%q %v", v, err)
	}
	s, _ = streams("last", false)
	if v, err := s.ReadLine(); err != nil || v != "last" {
		t.Errorf("no newline: %q %v", v, err)
	}
	s, _ = streams("", false)
	s.In = errReader{}
	if _, err := s.ReadLine(); err == nil {
		t.Error("read error swallowed")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestPromptWriteErrors(t *testing.T) {
	s, _ := streams("y\n", true)
	s.Err = failWriter{}
	if err := s.Confirm(false, "q"); err == nil {
		t.Error("confirm: write error swallowed")
	}
	if _, err := s.Secret("q", "--x"); err == nil {
		t.Error("secret: write error swallowed")
	}
}

func TestSystem(t *testing.T) {
	s := System()
	if s.In == nil || s.Out == nil || s.Err == nil || s.InTTY == nil || s.ReadPassword == nil {
		t.Fatal("incomplete streams")
	}
	_ = s.InTTY() // under go test stdin is not a terminal; must not panic
}
