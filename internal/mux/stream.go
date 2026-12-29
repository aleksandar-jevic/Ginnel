package mux

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// A Stream is one of the connections inside a session. It is a [net.Conn], and
// like a TCP connection it can be closed for each direction separately.
//
// All fields are guarded by the mutex of the session.
type Stream struct {
	session *Session
	id      uint32
	err     error // why the stream failed, if it did

	// Receiving.
	recv       buffer
	allowed    int  // how many more bytes the peer may send
	consumed   int  // read since the peer last got credit
	finished   bool // the peer has sent everything
	readClosed bool // Close was called
	recvDone   bool // nothing that arrives from now on matters
	readable   sync.Cond
	readBy     deadline

	// Sending.
	toSend      buffer
	credit      int  // how many more bytes the peer has room for
	writeClosed bool // Close or CloseWrite was called
	stopped     bool // the peer wants no more bytes
	sendDone    bool // nothing will be sent from now on
	queued      bool // the stream is in session.ready
	writable    sync.Cond
	writeBy     deadline
}

var _ net.Conn = (*Stream)(nil)

// Read waits for bytes from the peer. It returns [io.EOF] when the peer has
// closed its side and everything was read.
func (st *Stream) Read(p []byte) (int, error) {
	s := st.session
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		switch {
		case st.readClosed:
			return 0, net.ErrClosed
		case st.readBy.passed:
			return 0, os.ErrDeadlineExceeded
		case len(p) == 0:
			return 0, nil
		case st.recv.len() > 0:
			n := st.recv.read(p)
			st.giveCredit(n)
			return n, nil
		case st.finished:
			return 0, io.EOF
		case st.err != nil:
			return 0, st.err
		}
		st.readable.Wait()
	}
}

// giveCredit lets the peer send as much as was read. It waits for half a window
// to come together, so that small reads don't cause a frame each.
func (st *Stream) giveCredit(n int) {
	st.consumed += n
	if st.recvDone || st.consumed < window/2 {
		return
	}
	st.allowed += st.consumed
	var credit [4]byte
	binary.BigEndian.PutUint32(credit[:], uint32(st.consumed))
	st.session.send(kindCredit, st.id, credit[:])
	st.consumed = 0
}

// Write queues p to be sent. It waits while the send buffer is full, which it
// is when the connection or the peer can't keep up. A write that has returned
// was not necessarily received.
func (st *Stream) Write(p []byte) (int, error) {
	s := st.session
	s.mu.Lock()
	defer s.mu.Unlock()
	written := 0
	for {
		switch {
		case st.writeClosed:
			return written, net.ErrClosed
		case st.writeBy.passed:
			return written, os.ErrDeadlineExceeded
		case st.err != nil:
			return written, st.err
		case st.stopped:
			return written, ErrStopped
		}
		if n := min(len(p), sendBuffer-st.toSend.len()); n > 0 {
			st.toSend.write(p[:n])
			p = p[n:]
			written += n
			s.schedule(st)
		}
		if len(p) == 0 {
			return written, nil
		}
		st.writable.Wait()
	}
}

// CloseWrite tells the peer that no more bytes follow. Reading goes on.
func (st *Stream) CloseWrite() error {
	st.session.mu.Lock()
	defer st.session.mu.Unlock()
	return st.closeWrite()
}

func (st *Stream) closeWrite() error {
	if st.writeClosed {
		return net.ErrClosed
	}
	st.writeClosed = true
	st.writable.Broadcast()
	st.session.schedule(st)
	return nil
}

// Close ends both directions. What was written before is still sent, what
// arrives from now on is thrown away.
func (st *Stream) Close() error {
	s := st.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.readClosed {
		return net.ErrClosed
	}
	st.closeWrite() // an error only says that CloseWrite came first
	st.readClosed = true
	st.recv.drop()
	st.readable.Broadcast()
	st.readBy.set(st, &st.readable, time.Time{})
	st.writeBy.set(st, &st.writable, time.Time{})
	if !st.recvDone {
		// Without this, a peer that has used up its credit would wait for a
		// reader that is never coming back.
		st.recvDone = true
		s.send(kindStop, st.id, nil)
	}
	s.forget(st)
	return nil
}

// LocalAddr returns the local address of the connection below the session.
func (st *Stream) LocalAddr() net.Addr { return st.session.conn.LocalAddr() }

// RemoteAddr returns the remote address of the connection below the session.
func (st *Stream) RemoteAddr() net.Addr { return st.session.conn.RemoteAddr() }

// SetDeadline sets the deadlines for reading and writing.
func (st *Stream) SetDeadline(t time.Time) error {
	if err := st.SetReadDeadline(t); err != nil {
		return err
	}
	return st.SetWriteDeadline(t)
}

// SetReadDeadline makes Read fail with [os.ErrDeadlineExceeded] from time t on,
// also if it is waiting already. The zero time removes the deadline.
func (st *Stream) SetReadDeadline(t time.Time) error {
	st.session.mu.Lock()
	defer st.session.mu.Unlock()
	if st.readClosed {
		return net.ErrClosed
	}
	st.readBy.set(st, &st.readable, t)
	return nil
}

// SetWriteDeadline does the same for Write.
func (st *Stream) SetWriteDeadline(t time.Time) error {
	st.session.mu.Lock()
	defer st.session.mu.Unlock()
	if st.readClosed {
		return net.ErrClosed
	}
	st.writeBy.set(st, &st.writable, t)
	return nil
}

// A deadline wakes up a waiting Read or Write when its time has come.
type deadline struct {
	passed bool
	timer  *time.Timer
}

func (d *deadline) set(st *Stream, waiting *sync.Cond, t time.Time) {
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.passed = false
	if t.IsZero() {
		return
	}
	left := time.Until(t)
	if left <= 0 {
		d.passed = true
		waiting.Broadcast()
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(left, func() {
		st.session.mu.Lock()
		defer st.session.mu.Unlock()
		if d.timer == timer { // not replaced while waiting for the lock
			d.passed = true
			waiting.Broadcast()
		}
	})
	d.timer = timer
}

// The methods below are called by the session, which holds the lock.

// sendable reports whether nextFrame would produce a frame.
func (st *Stream) sendable() bool {
	if st.sendDone {
		return false
	}
	if st.toSend.len() > 0 {
		return st.credit > 0
	}
	return st.writeClosed
}

// nextFrame appends one frame to b: data if there is any and the peer has room
// for it, or the end of the stream.
func (st *Stream) nextFrame(b []byte) []byte {
	if !st.sendable() {
		return b // the peer stopped the stream while it was in line
	}
	if n := min(st.toSend.len(), st.credit, maxPayload); n > 0 {
		b = appendHeader(b, kindData, st.id, n)
		b = append(b, make([]byte, n)...)
		st.toSend.read(b[len(b)-n:])
		st.credit -= n
		st.writable.Broadcast()
		return b
	}
	st.sendDone = true
	return appendHeader(b, kindFin, st.id, 0)
}

func (st *Stream) handle(k kind, payload []byte) error {
	switch k {
	case kindData:
		if st.finished {
			return fmt.Errorf("%w: data after the end of stream %d", ErrProtocol, st.id)
		}
		if len(payload) > st.allowed {
			return fmt.Errorf("%w: stream %d got more than it had room for", ErrProtocol, st.id)
		}
		st.allowed -= len(payload)
		if !st.recvDone {
			st.recv.write(payload)
			st.readable.Broadcast()
		}
	case kindFin:
		st.finished, st.recvDone = true, true
		st.readable.Broadcast()
	case kindCredit:
		more := binary.BigEndian.Uint32(payload)
		if more == 0 || more > window || st.credit+int(more) > window {
			return fmt.Errorf("%w: stream %d got credit for %d bytes", ErrProtocol, st.id, more)
		}
		st.credit += int(more)
		st.session.schedule(st)
	case kindStop:
		st.stopped, st.sendDone = true, true
		st.toSend.drop()
		st.writable.Broadcast()
	case kindRefuse:
		if !st.session.mine(st.id) {
			return fmt.Errorf("%w: stream %d refused by the side that opened it", ErrProtocol, st.id)
		}
		st.fail(ErrRefused)
	}
	return nil
}

func (st *Stream) fail(err error) {
	st.err = err
	st.sendDone, st.recvDone = true, true
	st.toSend.drop()
	st.readable.Broadcast()
	st.writable.Broadcast()
}
