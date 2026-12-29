// Package inspect records the requests that pass through an agent, together
// with their answers, and can send them again.
package inspect

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"strings"
	"time"
)

// Kind says what became of a request.
type Kind string

const (
	Plain     Kind = "http"
	Events    Kind = "events" // a stream of server-sent events
	WebSocket Kind = "websocket"
)

// An Exchange is one request and its answer. Values that are returned by a
// Recorder are copies and don't change any more.
type Exchange struct {
	ID       int64
	ReplayOf int64 // the exchange that this one repeats, or 0
	Edited   bool  // the repeated request was changed first

	Started time.Time
	Client  string // the visitor's address, as the server reported it
	Method  string
	Host    string
	Path    string // with the query
	Request Message

	Kind   Kind
	Status int // 0 as long as there is no answer
	Answer Message
	Open   bool // still going on
	Failed string

	Times Times
}

// Message is one direction of an exchange.
type Message struct {
	Header http.Header
	Body   []byte // the first part, up to the recorder's limit
	Size   int64  // of the whole body
}

// Complete reports whether Body is the whole body.
func (m Message) Complete() bool { return int64(len(m.Body)) == m.Size }

// Times are measured from the start. A zero means that it didn't happen.
type Times struct {
	Connected time.Duration // a connection to the app was there
	Sent      time.Duration // the app had the whole request
	Answered  time.Duration // the first byte of the answer came
	Ended     time.Duration
}

// maxDecoded keeps a small compressed body from filling the memory.
const maxDecoded = 8 << 20

// Decoded returns the body without its Content-Encoding. The second result is
// the name of the encoding if it is one that Go's standard library can't undo.
func (m Message) Decoded() (body []byte, unknown string) {
	encoding := strings.ToLower(strings.TrimSpace(m.Header.Get("Content-Encoding")))
	var r io.Reader
	var err error
	switch encoding {
	case "", "identity":
		return m.Body, ""
	case "gzip", "x-gzip":
		r, err = gzip.NewReader(bytes.NewReader(m.Body))
	case "deflate":
		r, err = zlib.NewReader(bytes.NewReader(m.Body))
	default:
		return m.Body, encoding
	}
	if err != nil {
		return m.Body, encoding
	}
	// An error here means that the recording was cut off. What came before it is
	// still worth showing.
	body, _ = io.ReadAll(io.LimitReader(r, maxDecoded))
	return body, ""
}

// Summary is what a list needs to know about an exchange.
type Summary struct {
	ID       int64  `json:"id"`
	ReplayOf int64  `json:"replayOf,omitempty"`
	Edited   bool   `json:"edited,omitempty"`
	Started  int64  `json:"started"` // milliseconds since 1970
	Method   string `json:"method"`
	Path     string `json:"path"`
	Kind     Kind   `json:"kind"`
	Status   int    `json:"status"`
	Open     bool   `json:"open,omitempty"`
	Failed   string `json:"failed,omitempty"`
	Size     int64  `json:"size"` // of the answer
	// Took is in milliseconds. While the exchange is open, it is how long it
	// has been.
	Took float64 `json:"took"`
}

func (e *Exchange) summary() Summary {
	took := e.Times.Ended
	if e.Open {
		took = time.Since(e.Started)
	}
	return Summary{
		ID: e.ID, ReplayOf: e.ReplayOf, Edited: e.Edited,
		Started: e.Started.UnixMilli(), Method: e.Method, Path: e.Path,
		Kind: e.Kind, Status: e.Status, Open: e.Open, Failed: e.Failed,
		Size: e.Answer.Size, Took: Milliseconds(took),
	}
}

// Milliseconds converts d to a number with two digits after the point.
func Milliseconds(d time.Duration) float64 {
	return float64(d.Round(10*time.Microsecond)) / float64(time.Millisecond)
}

func (e *Exchange) contains(needle []byte) bool {
	has := func(text []byte) bool { return bytes.Contains(bytes.ToLower(text), needle) }
	if has([]byte(e.Method + " " + e.Path)) {
		return true
	}
	for _, m := range []Message{e.Request, e.Answer} {
		for name, values := range m.Header {
			for _, value := range values {
				if has([]byte(name + ": " + value)) {
					return true
				}
			}
		}
		if body, _ := m.Decoded(); has(body) {
			return true
		}
	}
	return false
}
