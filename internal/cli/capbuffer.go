package cli

import "bytes"

// cappedBuffer is a stub; the cap is added with the fix.
type cappedBuffer struct{ buf bytes.Buffer }

func newCappedBuffer(limit int64) *cappedBuffer { return &cappedBuffer{} }

func (b *cappedBuffer) Write(p []byte) (int, error) { return b.buf.Write(p) }

func (b *cappedBuffer) Bytes() []byte { return b.buf.Bytes() }

func (b *cappedBuffer) Truncated() bool { return false }
