package cli

import "bytes"

// cappedBuffer keeps the first limit bytes written to it and drops the rest
// without an error, so the writer (a command's output stream) is never
// stopped. It is not safe for concurrent use: one stream writes to one buffer.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func newCappedBuffer(limit int64) *cappedBuffer { return &cappedBuffer{limit: limit} }

// Write keeps what fits and always reports all of p as written.
func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	room := b.limit - int64(b.buf.Len())
	if room < int64(len(p)) {
		b.truncated = true
		p = p[:max(room, 0)]
	}
	b.buf.Write(p)
	return n, nil
}

// Bytes returns what was kept.
func (b *cappedBuffer) Bytes() []byte { return b.buf.Bytes() }

// Truncated reports whether bytes past the limit were dropped.
func (b *cappedBuffer) Truncated() bool { return b.truncated }
