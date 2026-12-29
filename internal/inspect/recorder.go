package inspect

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"time"
)

// Limits keep the recorder's memory in bounds. Zero fields get default values.
type Limits struct {
	Exchanges int   // how many to keep
	Body      int64 // how much to keep of each body
	Total     int64 // how much to keep of all bodies together
}

// Recorder keeps the latest exchanges in memory. They never leave the agent.
type Recorder struct {
	limits Limits
	next   http.Handler

	mu        sync.Mutex
	exchanges []*Exchange // by ID
	lastID    int64
	held      int64 // bytes of recorded bodies
	followers map[chan Change]struct{}
}

// A Change tells a follower about one exchange that is new or different.
type Change struct {
	Exchange *Summary `json:"exchange,omitempty"`
	Oldest   int64    `json:"oldest"` // exchanges with a lower ID are gone
}

// NewRecorder returns a recorder that passes requests on to next.
func NewRecorder(next http.Handler, limits Limits) *Recorder {
	if limits.Exchanges <= 0 {
		limits.Exchanges = 1000
	}
	if limits.Body <= 0 {
		limits.Body = 1 << 20
	}
	if limits.Total <= 0 {
		limits.Total = 128 << 20
	}
	return &Recorder{limits: limits, next: next, followers: make(map[chan Change]struct{})}
}

// ServeHTTP passes a request on and records what happens.
func (rec *Recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec.serve(rec.begin(r, 0, false), w, r)
}

func (rec *Recorder) begin(r *http.Request, replayOf int64, edited bool) *Exchange {
	e := &Exchange{
		ReplayOf: replayOf, Edited: edited,
		Started: time.Now(),
		Client:  strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]),
		Method:  r.Method, Host: r.Host, Path: r.URL.RequestURI(),
		Request: Message{Header: r.Header.Clone()},
		Kind:    Plain,
		Open:    true,
	}
	if e.Request.Header.Get("Connection") == "close" {
		e.Request.Header.Del("Connection") // the server says this about its stream, the visitor didn't
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.lastID++
	e.ID = rec.lastID
	rec.exchanges = append(rec.exchanges, e)
	rec.trim()
	rec.publish(e)
	return e
}

func (rec *Recorder) serve(e *Exchange, w http.ResponseWriter, r *http.Request) {
	ctx := httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { rec.mark(e, &e.Times.Connected) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				rec.mark(e, &e.Times.Sent)
			}
		},
		GotFirstResponseByte: func() { rec.mark(e, &e.Times.Answered) },
	})
	r = r.WithContext(ctx)
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = &recordedBody{ReadCloser: r.Body, rec: rec, e: e}
	}
	answer := &answerWriter{ResponseWriter: w, rec: rec, e: e}

	finished := false
	defer func() {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		e.Open = false
		e.Times.Ended = time.Since(e.Started)
		switch {
		case e.Failed != "":
		case r.Context().Err() != nil && e.Kind != Plain:
			// Event streams and WebSockets have no end of their own.
		case errors.Is(r.Context().Err(), context.DeadlineExceeded):
			e.Failed = "The app did not finish its answer in time."
		case r.Context().Err() != nil:
			e.Failed = "The visitor left before the answer was complete."
		case !finished:
			e.Failed = "The app broke off in the middle of its answer."
		}
		rec.publish(e)
	}()
	rec.next.ServeHTTP(answer, r)
	finished = true
	if answer.status == 0 && e.Kind != WebSocket {
		answer.WriteHeader(http.StatusOK) // what net/http would do
	}
}

func (rec *Recorder) mark(e *Exchange, at *time.Duration) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	*at = time.Since(e.Started)
}

// Fail notes that the app gave no answer and why. The proxy behind the recorder
// calls it with the writer that it was given.
func Fail(w http.ResponseWriter, reason string) {
	for {
		if a, ok := w.(*answerWriter); ok {
			a.rec.mu.Lock()
			a.e.Failed = reason
			a.rec.mu.Unlock()
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// keep adds p to a body, as far as the limit allows. It needs rec.mu.
//
// Bodies only ever grow by appending. A copy of the Message that was handed out
// earlier therefore stays as it was, although it shares the memory.
func (rec *Recorder) keep(e *Exchange, m *Message, p []byte) {
	m.Size += int64(len(p))
	n := min(int64(len(p)), rec.limits.Body-int64(len(m.Body)))
	if n <= 0 {
		return
	}
	m.Body = append(m.Body, p[:n]...)
	if rec.holds(e) {
		rec.held += n
		rec.trim()
	}
}

func (rec *Recorder) holds(e *Exchange) bool {
	return len(rec.exchanges) > 0 && e.ID >= rec.exchanges[0].ID
}

// trim forgets the oldest exchanges until the limits are met. The latest one
// always stays.
func (rec *Recorder) trim() {
	drop := 0
	for len(rec.exchanges)-drop > 1 && (len(rec.exchanges)-drop > rec.limits.Exchanges || rec.held > rec.limits.Total) {
		e := rec.exchanges[drop]
		rec.held -= int64(len(e.Request.Body) + len(e.Answer.Body))
		drop++
	}
	if drop > 0 {
		rec.exchanges = slices.Delete(rec.exchanges, 0, drop)
	}
}

func (rec *Recorder) oldest() int64 {
	if len(rec.exchanges) == 0 {
		return rec.lastID + 1
	}
	return rec.exchanges[0].ID
}

func (rec *Recorder) find(id int64) *Exchange {
	i, ok := slices.BinarySearchFunc(rec.exchanges, id, func(e *Exchange, id int64) int {
		return int(e.ID - id)
	})
	if !ok {
		return nil
	}
	return rec.exchanges[i]
}

// Get returns one exchange as it is now.
func (rec *Recorder) Get(id int64) (Exchange, bool) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	e := rec.find(id)
	if e == nil {
		return Exchange{}, false
	}
	return *e, true
}

// Replays returns the exchanges that repeat the one with the given id.
func (rec *Recorder) Replays(id int64) []Summary {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var list []Summary
	for _, e := range rec.exchanges {
		if e.ReplayOf == id {
			list = append(list, e.summary())
		}
	}
	return list
}

// Search returns the exchanges that contain text in the address, a header or a
// body, in any case.
func (rec *Recorder) Search(text string) []int64 {
	rec.mu.Lock()
	copies := make([]Exchange, len(rec.exchanges))
	for i, e := range rec.exchanges {
		copies[i] = *e
	}
	rec.mu.Unlock()

	needle := bytes.ToLower([]byte(text))
	found := []int64{}
	for i := range copies {
		if copies[i].contains(needle) {
			found = append(found, copies[i].ID)
		}
	}
	return found
}

// Clear forgets everything.
func (rec *Recorder) Clear() {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.exchanges, rec.held = nil, 0
	rec.publish(nil)
}

// Follow returns all exchanges and a channel with everything that changes from
// this moment on. A follower that can't keep up finds the channel closed and
// should start again. The channel is also closed when ctx ends.
func (rec *Recorder) Follow(ctx context.Context) ([]Summary, <-chan Change) {
	c := make(chan Change, 256)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	list := make([]Summary, len(rec.exchanges))
	for i, e := range rec.exchanges {
		list[i] = e.summary()
	}
	rec.followers[c] = struct{}{}
	context.AfterFunc(ctx, func() {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.unfollow(c)
	})
	return list, c
}

func (rec *Recorder) unfollow(c chan Change) {
	if _, ok := rec.followers[c]; ok {
		delete(rec.followers, c)
		close(c)
	}
}

// publish tells the followers about e, or about removed exchanges if e is nil.
// It never waits for them.
func (rec *Recorder) publish(e *Exchange) {
	if len(rec.followers) == 0 || e != nil && !rec.holds(e) {
		return
	}
	change := Change{Oldest: rec.oldest()}
	if e != nil {
		change.Exchange = new(e.summary())
	}
	for c := range rec.followers {
		select {
		case c <- change:
		default:
			rec.unfollow(c)
		}
	}
}

// recordedBody notes the request body while the proxy reads it.
type recordedBody struct {
	io.ReadCloser
	rec *Recorder
	e   *Exchange
}

func (b *recordedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.rec.mu.Lock()
		b.rec.keep(b.e, &b.e.Request, p[:n])
		b.rec.mu.Unlock()
	}
	return n, err
}

// answerWriter notes the answer while the proxy writes it.
type answerWriter struct {
	http.ResponseWriter
	rec       *Recorder
	e         *Exchange
	status    int
	published time.Time
}

// Unwrap lets http.ResponseController flush through this writer.
func (w *answerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *answerWriter) WriteHeader(status int) {
	if status >= 200 && w.status == 0 { // before that come notes like "100 Continue"
		w.status = status
		w.rec.mu.Lock()
		w.e.Status = status
		w.e.Answer.Header = w.Header().Clone()
		if t, _, _ := mime.ParseMediaType(w.Header().Get("Content-Type")); t == "text/event-stream" {
			w.e.Kind = Events
		}
		w.publish()
		w.rec.mu.Unlock()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *answerWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	w.note(p[:n])
	return n, err
}

func (w *answerWriter) note(p []byte) {
	w.rec.mu.Lock()
	defer w.rec.mu.Unlock()
	w.rec.keep(w.e, &w.e.Answer, p)
	if time.Since(w.published) > 250*time.Millisecond {
		w.publish()
	}
}

func (w *answerWriter) publish() {
	w.published = time.Now()
	w.rec.publish(w.e)
}

// Hijack hands over the connection when the app has agreed to a WebSocket. The
// messages are counted but not kept.
func (w *answerWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	w.rec.mu.Lock()
	w.e.Kind = WebSocket
	w.e.Status = http.StatusSwitchingProtocols
	w.e.Answer.Header = w.Header().Clone()
	w.publish()
	w.rec.mu.Unlock()
	return &countedConn{Conn: conn, w: w}, rw, nil
}

type countedConn struct {
	net.Conn
	w *answerWriter
}

func (c *countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.w.rec.mu.Lock()
	c.w.e.Request.Size += int64(n)
	c.w.rec.mu.Unlock()
	return n, err
}

func (c *countedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.w.rec.mu.Lock()
	defer c.w.rec.mu.Unlock()
	c.w.e.Answer.Size += int64(n)
	if time.Since(c.w.published) > 250*time.Millisecond {
		c.w.publish()
	}
	return n, err
}

func (c *countedConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return errors.ErrUnsupported
}
