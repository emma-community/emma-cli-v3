package cli

import (
	"bytes"
	"sync"
	"unicode/utf8"
)

// cappedBuffer keeps the first limit bytes written to it and drops the rest
// without an error, so the writer (a command's output stream) is never
// stopped. A cut inside a UTF-8 character backs off to its start, so the
// document does not end in a broken character. One stream writes to one
// buffer; it is read while a last write may still run (an exec that was
// terminated returns without waiting for a stalled write), so it locks.
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func newCappedBuffer(limit int64) *cappedBuffer { return &cappedBuffer{limit: limit} }

// Write keeps what fits and always reports all of p as written. Nothing is
// kept after a cut.
func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if b.truncated {
		return n, nil
	}
	room := b.limit - int64(b.buf.Len())
	if room >= int64(len(p)) {
		b.buf.Write(p)
		return n, nil
	}
	b.truncated = true
	b.buf.Write(p[:max(room, 0)])
	b.buf.Truncate(runeStart(b.buf.Bytes()))
	return n, nil
}

// runeStart is the length of p without a UTF-8 character cut at its end: the
// start of that character, or len(p). Bytes that are not UTF-8 count as whole.
func runeStart(p []byte) int {
	for i := len(p) - 1; i >= 0 && i >= len(p)-utf8.UTFMax; i-- {
		if utf8.RuneStart(p[i]) {
			if utf8.FullRune(p[i:]) {
				return len(p)
			}
			return i
		}
	}
	return len(p)
}

// Bytes returns a copy of what was kept.
func (b *cappedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// Truncated reports whether bytes past the limit were dropped.
func (b *cappedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}
