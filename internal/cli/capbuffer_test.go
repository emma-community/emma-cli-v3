package cli

import (
	"bytes"
	"testing"
)

func TestCappedBuffer(t *testing.T) {
	for _, tc := range []struct {
		name      string
		limit     int64
		writes    []string
		want      string
		truncated bool
	}{
		{"under the cap", 8, []string{"abc"}, "abc", false},
		{"empty", 8, nil, "", false},
		{"exactly the cap", 4, []string{"abcd"}, "abcd", false},
		{"one byte over the cap", 4, []string{"abcde"}, "abcd", true},
		{"many small writes up to the cap", 4, []string{"a", "b", "c", "d"}, "abcd", false},
		{"many small writes over the cap", 4, []string{"a", "b", "c", "d", "e", "f"}, "abcd", true},
		{"a write that straddles the cap", 4, []string{"ab", "cdef", "gh"}, "abcd", true},
		{"zero cap", 0, []string{"x"}, "", true},
	} {
		b := newCappedBuffer(tc.limit)
		for _, w := range tc.writes {
			// Writing never fails and always reports the whole input
			// as consumed, so the producer is never stopped.
			if n, err := b.Write([]byte(w)); n != len(w) || err != nil {
				t.Fatalf("%s: Write(%q) = %d, %v", tc.name, w, n, err)
			}
		}
		if !bytes.Equal(b.Bytes(), []byte(tc.want)) || b.Truncated() != tc.truncated {
			t.Errorf("%s: %q truncated=%v, want %q truncated=%v", tc.name, b.Bytes(), b.Truncated(), tc.want, tc.truncated)
		}
	}
}

func TestCappedBuffer_LargeCap(t *testing.T) {
	const limit = 16 << 20
	b := newCappedBuffer(limit)
	chunk := bytes.Repeat([]byte("x"), 1<<20)
	for i := 0; i < 17; i++ {
		_, _ = b.Write(chunk)
	}
	if len(b.Bytes()) != limit || !b.Truncated() {
		t.Errorf("kept %d bytes, truncated=%v", len(b.Bytes()), b.Truncated())
	}
}
