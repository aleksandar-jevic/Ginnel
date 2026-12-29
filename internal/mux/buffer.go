package mux

import "math/bits"

const (
	minBuffer  = 4 << 10
	keepBuffer = 64 << 10
)

// buffer is a queue of bytes in a ring that grows as needed. It has no limit of
// its own: flow control decides how much may be written.
type buffer struct {
	ring  []byte // the length is zero or a power of two
	start int
	size  int
}

func (b *buffer) len() int { return b.size }

func (b *buffer) write(p []byte) {
	if need := b.size + len(p); need > len(b.ring) {
		ring := make([]byte, max(minBuffer, 1<<bits.Len(uint(need-1))))
		b.copyTo(ring[:b.size])
		b.ring, b.start = ring, 0
	}
	end := (b.start + b.size) & (len(b.ring) - 1)
	n := copy(b.ring[end:], p)
	copy(b.ring, p[n:])
	b.size += len(p)
}

func (b *buffer) read(p []byte) int {
	n := min(len(p), b.size)
	if n == 0 {
		return 0
	}
	b.copyTo(p[:n])
	b.start = (b.start + n) & (len(b.ring) - 1)
	b.size -= n
	if b.size == 0 {
		b.start = 0
		if len(b.ring) > keepBuffer {
			b.ring = nil // one large burst should not hold memory for good
		}
	}
	return n
}

func (b *buffer) drop() { *b = buffer{} }

// copyTo fills p with the oldest bytes. There must be at least len(p) of them.
func (b *buffer) copyTo(p []byte) {
	if len(p) == 0 {
		return
	}
	n := copy(p, b.ring[b.start:])
	copy(p[n:], b.ring)
}
