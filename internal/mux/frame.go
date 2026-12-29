package mux

import (
	"encoding/binary"
	"fmt"
)

// Every frame starts with eight bytes: its kind (1), the length of its payload
// (3) and the stream it belongs to (4). Frames about the whole session use
// stream 0.
const (
	headerSize = 8
	maxPayload = 16 << 10
)

type kind uint8

const (
	kindOpen   kind = iota + 1 // starts a stream
	kindRefuse                 // the peer won't take the stream it was offered
	kindData                   // bytes of a stream
	kindCredit                 // the reader has room for this many more bytes (uint32)
	kindFin                    // the sender has no more bytes
	kindStop                   // the reader wants no more bytes
	kindPing                   // answered by a pong with the same 8 bytes
	kindPong
	kindGoAway // the sender takes no new streams; running ones may finish
)

type header struct {
	kind   kind
	length int
	stream uint32
}

func appendHeader(b []byte, k kind, stream uint32, length int) []byte {
	b = append(b, byte(k), byte(length>>16), byte(length>>8), byte(length))
	return binary.BigEndian.AppendUint32(b, stream)
}

// parseHeader refuses everything a correct peer never sends, so that the rest
// of the package can rely on the lengths.
func parseHeader(b []byte) (header, error) {
	h := header{
		kind:   kind(b[0]),
		length: int(b[1])<<16 | int(b[2])<<8 | int(b[3]),
		stream: binary.BigEndian.Uint32(b[4:headerSize]),
	}
	var length int
	session := false
	switch h.kind {
	case kindOpen, kindRefuse, kindFin, kindStop:
	case kindCredit:
		length = 4
	case kindPing, kindPong:
		length, session = 8, true
	case kindGoAway:
		session = true
	case kindData:
		if h.length < 1 || h.length > maxPayload {
			return h, fmt.Errorf("%w: data frame of %d bytes", ErrProtocol, h.length)
		}
		length = h.length
	default:
		return h, fmt.Errorf("%w: unknown frame kind %d", ErrProtocol, h.kind)
	}
	if h.length != length {
		return h, fmt.Errorf("%w: frame kind %d with %d bytes", ErrProtocol, h.kind, h.length)
	}
	if session != (h.stream == 0) {
		return h, fmt.Errorf("%w: frame kind %d on stream %d", ErrProtocol, h.kind, h.stream)
	}
	return h, nil
}
