// Package mux carries many independent streams over one connection.
//
// Both ends may open streams. A [Stream] is a [net.Conn] and a [Session] is a
// [net.Listener], so whatever works with TCP works on top of a session, the
// HTTP server and client of the standard library included.
//
// Each stream has its own flow control. A reader that is slow, or has stopped,
// holds up its own stream only and never the connection.
package mux

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

var (
	// ErrProtocol means the peer broke the protocol. The session ends.
	ErrProtocol = errors.New("mux: protocol error")
	// ErrDisconnected means the peer closed the connection. The session ends.
	ErrDisconnected = errors.New("mux: the other side closed the connection")
	// ErrTimeout means the peer went silent. The session ends.
	ErrTimeout = errors.New("mux: the other side stopped answering")
	// ErrRefused means the peer did not take the stream.
	ErrRefused = errors.New("mux: stream refused")
	// ErrTooManyStreams means that Config.MaxStreams are open already.
	ErrTooManyStreams = errors.New("mux: too many streams")
	// ErrGoingAway means the peer is shutting down and takes no new streams.
	ErrGoingAway = errors.New("mux: the other side is shutting down")
	// ErrStopped is returned by Write after the peer closed the stream.
	ErrStopped = errors.New("mux: stream closed by the other side")
)

const (
	// window is how many bytes may be on their way on one stream before the
	// reader has to catch up. It is part of the protocol.
	window = 256 << 10
	// sendBuffer is how much Write takes per stream before it waits.
	sendBuffer = 64 << 10
	// batchSize is about how much one write to the connection carries.
	batchSize = 64 << 10
	// maxControl ends sessions whose peer asks for answers but reads none.
	maxControl = 1 << 20
)

// Config adjusts a session. Zero fields get default values.
type Config struct {
	// MaxStreams limits the open streams, for each side's streams separately.
	MaxStreams int
	// PingEvery is the time between two checks that the peer is still there.
	PingEvery time.Duration
	// PingTimeout is how long a peer may stay silent after a check.
	PingTimeout time.Duration
}

func (c Config) withDefaults() Config {
	if c.MaxStreams <= 0 {
		c.MaxStreams = 512
	}
	if c.PingEvery <= 0 {
		c.PingEvery = 10 * time.Second
	}
	if c.PingTimeout <= 0 {
		c.PingTimeout = 10 * time.Second
	}
	return c
}

// A Session is one end of a multiplexed connection.
//
// Three goroutines serve it: one reads frames, one writes them, one checks that
// the peer is alive. The reading one never writes to the connection. It only
// leaves work for the writing one, so two sides that both have a lot to say
// can't wait for each other forever.
type Session struct {
	conn    net.Conn
	cfg     Config
	started time.Time
	done    chan struct{} // closed when the session has ended
	leaving chan struct{} // closed when the peer said it is going away

	mu        sync.Mutex
	err       error // why the session ended; nil while it runs
	streams   map[uint32]*Stream
	nextID    uint32 // for the next stream opened here
	lastID    uint32 // of the last stream the peer opened
	opened    int    // streams in the map that were opened here
	accepting []*Stream
	control   []byte    // finished frames that go out before any data
	ready     []*Stream // streams with something to send, served in turn
	writing   bool      // a batch is on its way to the connection
	goingAway bool      // this side takes no new streams
	heard     bool      // a frame arrived since the last check
	rtt       time.Duration

	work       sync.Cond // the writer has something to do
	acceptable sync.Cond // Accept has something to return
	settled    sync.Cond // a stream ended or a batch was written
}

// Client starts a session on the end of conn that made the connection.
func Client(conn net.Conn, cfg Config) *Session { return newSession(conn, cfg, 1) }

// Server starts a session on the end of conn that accepted the connection.
func Server(conn net.Conn, cfg Config) *Session { return newSession(conn, cfg, 2) }

func newSession(conn net.Conn, cfg Config, firstID uint32) *Session {
	s := &Session{
		conn:    conn,
		cfg:     cfg.withDefaults(),
		started: time.Now(),
		done:    make(chan struct{}),
		leaving: make(chan struct{}),
		streams: make(map[uint32]*Stream),
		nextID:  firstID,
	}
	s.work.L, s.acceptable.L, s.settled.L = &s.mu, &s.mu, &s.mu
	go s.readLoop()
	go s.writeLoop()
	go s.keepAlive()
	return s
}

// Open starts a stream. It does not wait for the peer: if the peer refuses the
// stream, reading from it returns ErrRefused.
func (s *Session) Open() (*Stream, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.err != nil:
		return nil, s.err
	case s.goingAway || isClosed(s.leaving) || s.nextID > 1<<31:
		return nil, ErrGoingAway
	case s.opened >= s.cfg.MaxStreams:
		return nil, ErrTooManyStreams
	}
	st := s.addStream(s.nextID)
	s.nextID += 2
	s.opened++
	s.send(kindOpen, st.id, nil)
	return st, nil
}

// Accept waits for the next stream that the peer opens.
func (s *Session) Accept() (net.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.err == nil && len(s.accepting) == 0 {
		s.acceptable.Wait()
	}
	if s.err != nil {
		return nil, s.err
	}
	st := s.accepting[0]
	s.accepting = s.accepting[1:]
	return st, nil
}

// Close ends the session and all its streams at once. See Shutdown for the
// polite way.
func (s *Session) Close() error {
	s.fail(net.ErrClosed)
	return nil
}

// Shutdown takes no new streams, waits until the running ones have finished and
// everything is sent, and closes the session. If ctx ends first, the session is
// closed at once and the error of ctx is returned.
func (s *Session) Shutdown(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { s.fail(net.ErrClosed) })
	defer stop()

	s.mu.Lock()
	if !s.goingAway && s.err == nil {
		s.goingAway = true
		s.send(kindGoAway, 0, nil)
	}
	for s.err == nil && (len(s.streams) > 0 || len(s.control) > 0 || len(s.ready) > 0 || s.writing) {
		s.settled.Wait()
	}
	s.mu.Unlock()

	s.fail(net.ErrClosed)
	return ctx.Err()
}

// Addr returns the local address of the connection.
func (s *Session) Addr() net.Addr { return s.conn.LocalAddr() }

// RemoteAddr returns the peer's address.
func (s *Session) RemoteAddr() net.Addr { return s.conn.RemoteAddr() }

// Done is closed when the session has ended. Err then says why.
func (s *Session) Done() <-chan struct{} { return s.done }

// GoingAway is closed when the peer has said that it is shutting down.
func (s *Session) GoingAway() <-chan struct{} { return s.leaving }

// Err returns why the session ended, or nil while it runs. After Close, that is
// [net.ErrClosed].
func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// RTT returns how long the last ping took to come back, or zero before the
// first one did.
func (s *Session) RTT() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rtt
}

// Streams returns how many streams are open.
func (s *Session) Streams() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.streams)
}

// fail ends the session. Only the first reason counts.
func (s *Session) fail(err error) {
	s.mu.Lock()
	if s.err != nil {
		s.mu.Unlock()
		return
	}
	s.err = err
	close(s.done)
	for _, st := range s.streams {
		st.fail(err)
	}
	clear(s.streams)
	s.ready, s.control, s.accepting = nil, nil, nil
	s.work.Broadcast()
	s.acceptable.Broadcast()
	s.settled.Broadcast()
	s.mu.Unlock()
	s.conn.Close()
}

// The methods from here on, down to the loops, need s.mu.

func (s *Session) addStream(id uint32) *Stream {
	st := &Stream{session: s, id: id, credit: window, allowed: window}
	st.readable.L, st.writable.L = &s.mu, &s.mu
	s.streams[id] = st
	return st
}

// send queues a frame that is not subject to flow control.
func (s *Session) send(k kind, stream uint32, payload []byte) {
	if s.err != nil {
		return
	}
	s.control = append(appendHeader(s.control, k, stream, len(payload)), payload...)
	s.work.Signal()
}

// schedule puts a stream in line for the writer if it has something to send.
func (s *Session) schedule(st *Stream) {
	if st.queued || s.err != nil || !st.sendable() {
		return
	}
	st.queued = true
	s.ready = append(s.ready, st)
	s.work.Signal()
}

// forget drops a stream once both directions are finished.
func (s *Session) forget(st *Stream) {
	if !st.sendDone || !st.recvDone || s.streams[st.id] != st {
		return
	}
	delete(s.streams, st.id)
	if s.mine(st.id) {
		s.opened--
	}
	s.settled.Broadcast()
}

func (s *Session) mine(id uint32) bool { return id%2 == s.nextID%2 }

// known reports whether a stream with this id was ever opened.
func (s *Session) known(id uint32) bool {
	if s.mine(id) {
		return id < s.nextID
	}
	return id <= s.lastID
}

// fill appends the next batch to b: all control frames, then data frames from
// the waiting streams, one each in turn. A large download therefore delays a
// small request by a few frames and not by its own length.
func (s *Session) fill(b []byte) []byte {
	b = append(b, s.control...)
	s.control = s.control[:0]
	for len(b) < batchSize && len(s.ready) > 0 {
		st := s.ready[0]
		s.ready = s.ready[1:]
		st.queued = false
		b = st.nextFrame(b)
		s.schedule(st)
		s.forget(st)
	}
	return b
}

func (s *Session) writeLoop() {
	var batch []byte
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		for s.err == nil && len(s.control) == 0 && len(s.ready) == 0 {
			s.work.Wait()
		}
		if s.err != nil {
			return
		}
		batch = s.fill(batch[:0])
		s.writing = true
		s.mu.Unlock()

		_, err := s.conn.Write(batch)
		if err != nil {
			s.fail(err)
		}

		s.mu.Lock()
		s.writing = false
		s.settled.Broadcast()
	}
}

func (s *Session) readLoop() {
	r := bufio.NewReaderSize(s.conn, 4*maxPayload)
	for {
		if err := s.readFrame(r); err != nil {
			if errors.Is(err, io.EOF) {
				// Streams pass this error on. As io.EOF, it would make a
				// download that was cut off look complete.
				err = ErrDisconnected
			}
			s.fail(err)
			return
		}
	}
}

func (s *Session) readFrame(r *bufio.Reader) error {
	b, err := r.Peek(headerSize)
	if err != nil {
		return err
	}
	h, err := parseHeader(b)
	if err != nil {
		return err
	}
	r.Discard(headerSize)
	payload, err := r.Peek(h.length)
	if err != nil {
		return err
	}
	if err := s.handle(h, payload); err != nil {
		return err
	}
	r.Discard(h.length)
	return nil
}

func (s *Session) handle(h header, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.heard = true

	switch h.kind {
	case kindPing:
		if len(s.control) > maxControl {
			return fmt.Errorf("%w: answers are not being read", ErrProtocol)
		}
		s.send(kindPong, 0, payload)
		return nil
	case kindPong:
		sent := time.Duration(binary.BigEndian.Uint64(payload))
		if rtt := time.Since(s.started) - sent; sent > 0 && rtt >= 0 {
			s.rtt = rtt
		}
		return nil
	case kindGoAway:
		if !isClosed(s.leaving) {
			close(s.leaving)
		}
		return nil
	case kindOpen:
		return s.handleOpen(h.stream)
	}

	st := s.streams[h.stream]
	if st == nil {
		if !s.known(h.stream) {
			return fmt.Errorf("%w: frame for stream %d, which was never opened", ErrProtocol, h.stream)
		}
		return nil // it was finished here while this frame was on its way
	}
	if err := st.handle(h.kind, payload); err != nil {
		return err
	}
	s.forget(st)
	return nil
}

func (s *Session) handleOpen(id uint32) error {
	if s.mine(id) || id <= s.lastID {
		return fmt.Errorf("%w: stream %d opened out of order", ErrProtocol, id)
	}
	s.lastID = id
	// The second limit looks redundant. It is there for a peer that opens and
	// closes streams faster than Accept picks them up.
	if s.goingAway || len(s.streams)-s.opened >= s.cfg.MaxStreams || len(s.accepting) >= s.cfg.MaxStreams {
		if len(s.control) > maxControl {
			return fmt.Errorf("%w: answers are not being read", ErrProtocol)
		}
		s.send(kindRefuse, id, nil)
		return nil
	}
	s.accepting = append(s.accepting, s.addStream(id))
	s.acceptable.Signal()
	return nil
}

func (s *Session) keepAlive() {
	ticker := time.NewTicker(s.cfg.PingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
		}

		s.mu.Lock()
		s.heard = false
		var now [8]byte
		binary.BigEndian.PutUint64(now[:], uint64(time.Since(s.started)))
		s.send(kindPing, 0, now[:])
		s.mu.Unlock()

		select {
		case <-s.done:
			return
		case <-time.After(s.cfg.PingTimeout):
		}

		s.mu.Lock()
		heard := s.heard
		s.mu.Unlock()
		if !heard {
			s.fail(ErrTimeout)
			return
		}
	}
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}
