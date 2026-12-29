package mux

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/nettest"
)

// pair connects two sessions over loopback TCP.
func pair(t testing.TB, cfg Config) (client, server *Session) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	near, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	far, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	client, server = Client(near, cfg), Server(far, cfg)
	t.Cleanup(func() { client.Close(); server.Close() })
	return client, server
}

// pipePair connects them in memory, which synctest needs.
func pipePair(cfg Config) (client, server *Session) {
	near, far := net.Pipe()
	return Client(near, cfg), Server(far, cfg)
}

func openPair(t testing.TB, client, server *Session) (near, far *Stream) {
	t.Helper()
	near, err := client.Open()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	return near, conn.(*Stream)
}

// The Go project's own test suite for implementations of net.Conn.
func TestStreamIsAConn(t *testing.T) {
	nettest.TestConn(t, func() (net.Conn, net.Conn, func(), error) {
		client, server := pair(t, Config{})
		c1, c2 := openPair(t, client, server)
		return c1, c2, func() { client.Close(); server.Close() }, nil
	})
}

// Many streams in both directions, with random sizes and pauses. Every byte has
// to arrive, in order, on the right stream.
func TestManyStreams(t *testing.T) {
	client, server := pair(t, Config{})
	echo := func(s *Session) {
		for {
			conn, err := s.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}
	go echo(client)
	go echo(server)

	var wg sync.WaitGroup
	for i := range 200 {
		session := client
		if i%2 == 1 {
			session = server
		}
		wg.Go(func() {
			rnd := rand.New(rand.NewPCG(uint64(i), 1))
			sent := make([]byte, rnd.IntN(3*window))
			for j := range sent {
				sent[j] = byte(rnd.Uint32())
			}
			st, err := session.Open()
			if err != nil {
				t.Error(err)
				return
			}
			defer st.Close()
			go func() {
				for rest := sent; len(rest) > 0; {
					n := min(len(rest), 1+rnd.IntN(40_000))
					if _, err := st.Write(rest[:n]); err != nil {
						t.Error(err)
						return
					}
					rest = rest[n:]
				}
				st.CloseWrite()
			}()
			got, err := io.ReadAll(st)
			if err != nil {
				t.Error(err)
			}
			if sha256.Sum256(got) != sha256.Sum256(sent) {
				t.Errorf("stream %d: sent %d bytes and got %d different ones", i, len(sent), len(got))
			}
		})
	}
	wg.Wait()
	eventually(t, func() bool { return client.Streams() == 0 && server.Streams() == 0 })
}

func TestSlowReaderHoldsUpOnlyItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := pipePair(Config{})
		defer client.Close()
		slow, slowFar := openPair(t, client, server)
		quick, quickFar := openPair(t, client, server)

		written := 0
		go func() {
			for {
				n, err := slow.Write(make([]byte, 1000))
				written += n
				if err != nil {
					return
				}
			}
		}()
		synctest.Wait()
		if want := window + sendBuffer; written < want-1000 || written > want {
			t.Errorf("the writer got rid of %d bytes, the window and send buffer hold %d", written, want)
		}
		if n := slowFar.recv.len(); n != window {
			t.Errorf("%d bytes wait for the reader, want exactly one window", n)
		}

		if _, err := quick.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		if got := readN(t, quickFar, 5); got != "hello" {
			t.Errorf("got %q", got)
		}
	})
}

func TestHalfClose(t *testing.T) {
	client, server := pair(t, Config{})
	near, far := openPair(t, client, server)
	near.Write([]byte("question"))
	near.CloseWrite()
	if got, err := io.ReadAll(far); string(got) != "question" || err != nil {
		t.Fatalf("got %q, %v", got, err)
	}
	far.Write([]byte("answer"))
	far.Close()
	if got, err := io.ReadAll(near); string(got) != "answer" || err != nil {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := near.Write([]byte("more")); !errors.Is(err, net.ErrClosed) {
		t.Errorf("write after CloseWrite: %v", err)
	}
	eventually(t, func() bool { return client.Streams() == 0 && server.Streams() == 0 })
}

// A writer that has used up its credit must notice that nobody reads any more.
func TestCloseWakesABlockedWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := pipePair(Config{})
		defer client.Close()
		near, far := openPair(t, client, server)
		result := make(chan error, 1)
		go func() {
			_, err := near.Write(make([]byte, 10*window))
			result <- err
		}()
		synctest.Wait()
		far.Close()
		if err := <-result; !errors.Is(err, ErrStopped) {
			t.Errorf("got %v", err)
		}
		if _, err := near.Read(make([]byte, 1)); err != io.EOF {
			t.Errorf("reading afterwards: %v", err)
		}
		synctest.Wait()
		if n := client.Streams() + server.Streams(); n == 0 {
			return
		}
		near.Close()
		synctest.Wait()
		if n := client.Streams() + server.Streams(); n != 0 {
			t.Errorf("%d streams left", n)
		}
	})
}

func TestStreamLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		near, far := net.Pipe()
		client, server := Client(near, Config{MaxStreams: 3}), Server(far, Config{MaxStreams: 2})
		defer client.Close()
		var open []*Stream
		for range 3 {
			st, err := client.Open()
			if err != nil {
				t.Fatal(err)
			}
			open = append(open, st)
		}
		if _, err := client.Open(); !errors.Is(err, ErrTooManyStreams) {
			t.Errorf("one more than MaxStreams: %v", err)
		}
		if _, err := open[2].Read(make([]byte, 1)); !errors.Is(err, ErrRefused) {
			t.Errorf("one more than the peer takes: %v", err)
		}
		if n := server.Streams(); n != 2 {
			t.Errorf("the server has %d streams", n)
		}
		// The refused stream has made room again.
		if _, err := client.Open(); err != nil {
			t.Error(err)
		}
	})
}

func TestSilentPeerTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		near, far := net.Pipe()
		go io.Copy(io.Discard, far) // takes everything, answers nothing
		defer far.Close()
		start := time.Now()
		client := Client(near, Config{PingEvery: 10 * time.Second, PingTimeout: 5 * time.Second})
		st, _ := client.Open()
		if _, err := st.Read(make([]byte, 1)); !errors.Is(err, ErrTimeout) {
			t.Errorf("got %v", err)
		}
		if waited := time.Since(start); waited != 15*time.Second {
			t.Errorf("noticed after %v", waited)
		}
	})
}

func TestIdleSessionStaysUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := pipePair(Config{})
		defer client.Close()
		time.Sleep(time.Hour)
		if client.Err() != nil || server.Err() != nil {
			t.Errorf("ended with %v and %v", client.Err(), server.Err())
		}
	})
}

func TestShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := pipePair(Config{})
		near, far := openPair(t, client, server)
		done := make(chan error, 1)
		go func() { done <- server.Shutdown(t.Context()) }()
		synctest.Wait()

		if _, err := client.Open(); !errors.Is(err, ErrGoingAway) {
			t.Errorf("a new stream: %v", err)
		}
		select {
		case err := <-done:
			t.Fatalf("did not wait for the running stream: %v", err)
		default:
		}

		// The running stream still works in both directions.
		near.Write([]byte("last request"))
		near.CloseWrite()
		if got, err := io.ReadAll(far); string(got) != "last request" || err != nil {
			t.Errorf("got %q, %v", got, err)
		}
		far.Write([]byte("last answer"))
		far.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if got, err := io.ReadAll(near); string(got) != "last answer" || err != nil {
			t.Errorf("got %q, %v", got, err)
		}
		<-client.Done()
	})
}

func TestShutdownGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := pipePair(Config{})
		defer client.Close()
		near, _ := openPair(t, client, server)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := server.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
		if _, err := near.Read(make([]byte, 1)); err == nil || err == io.EOF {
			t.Errorf("a stream that was cut off must not look finished: %v", err)
		}
	})
}

func TestDeadlineWakesAWaitingRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := pipePair(Config{})
		defer client.Close()
		near, far := openPair(t, client, server)
		time.AfterFunc(time.Second, func() { near.SetReadDeadline(time.Now().Add(time.Second)) })
		start := time.Now()
		if _, err := near.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("got %v", err)
		}
		if waited := time.Since(start); waited != 2*time.Second {
			t.Errorf("woke up after %v", waited)
		}
		near.SetReadDeadline(time.Time{})
		far.Write([]byte("x"))
		if got := readN(t, near, 1); got != "x" {
			t.Errorf("got %q", got)
		}
	})
}

func TestProtocolErrors(t *testing.T) {
	frame := func(k kind, stream uint32, payload ...byte) []byte {
		return append(appendHeader(nil, k, stream, len(payload)), payload...)
	}
	credit := func(n uint32) []byte { return binary.BigEndian.AppendUint32(nil, n) }
	full := bytes.Repeat(frame(kindData, 1, make([]byte, maxPayload)...), window/maxPayload)

	tests := map[string][][]byte{
		"unknown kind":          {frame(99, 1)},
		"empty data":            {frame(kindOpen, 1), frame(kindData, 1)},
		"huge data":             {frame(kindOpen, 1), appendHeader(nil, kindData, 1, maxPayload+1)},
		"short ping":            {frame(kindPing, 0, 1, 2)},
		"ping on a stream":      {frame(kindPing, 1, make([]byte, 8)...)},
		"open on stream 0":      {frame(kindOpen, 0)},
		"open with an even id":  {frame(kindOpen, 2)},
		"open twice":            {frame(kindOpen, 1), frame(kindOpen, 1)},
		"open backwards":        {frame(kindOpen, 5), frame(kindOpen, 3)},
		"data without a stream": {frame(kindData, 1, 'x')},
		"data after the end":    {frame(kindOpen, 1), frame(kindFin, 1), frame(kindData, 1, 'x')},
		"more than the window":  {frame(kindOpen, 1), full, frame(kindData, 1, 'x')},
		"credit of nothing":     {frame(kindOpen, 1), frame(kindCredit, 1, credit(0)...)},
		"credit never used":     {frame(kindOpen, 1), frame(kindCredit, 1, credit(1)...)},
		"refuse own stream":     {frame(kindOpen, 1), frame(kindRefuse, 1)},
	}
	for name, frames := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				peer, conn := net.Pipe()
				defer peer.Close()
				server := Server(conn, Config{})
				go io.Copy(io.Discard, peer)
				for _, f := range frames {
					peer.Write(f)
				}
				synctest.Wait()
				if err := server.Err(); !errors.Is(err, ErrProtocol) {
					t.Errorf("got %v", err)
				}
			})
		})
	}
}

// A peer that opens and drops streams in a hurry must not fill the memory.
func TestOpenAndCloseFlood(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		peer, conn := net.Pipe()
		server := Server(conn, Config{MaxStreams: 10})
		defer server.Close()
		go io.Copy(io.Discard, peer)
		for id := uint32(1); id < 20_000; id += 2 {
			b := appendHeader(nil, kindOpen, id, 0)
			b = appendHeader(b, kindFin, id, 0)
			peer.Write(appendHeader(b, kindStop, id, 0))
		}
		synctest.Wait()
		if n := len(server.accepting); n > 10 {
			t.Errorf("%d streams wait for Accept", n)
		}
		if err := server.Err(); err != nil {
			t.Error(err)
		}
	})
}

// Whatever arrives, a session must neither panic nor hang.
func FuzzSession(f *testing.F) {
	f.Add(appendHeader(nil, kindOpen, 1, 0))
	f.Add(append(appendHeader(appendHeader(nil, kindOpen, 1, 0), kindData, 1, 2), "hi"...))
	f.Add(appendHeader(appendHeader(appendHeader(nil, kindOpen, 1, 0), kindFin, 1, 0), kindStop, 1, 0))
	f.Add(append(appendHeader(nil, kindPing, 0, 8), "12345678"...))
	f.Add(append(appendHeader(appendHeader(nil, kindOpen, 3, 0), kindCredit, 3, 4), 0, 0, 0, 9))
	f.Fuzz(func(t *testing.T, input []byte) {
		synctest.Test(t, func(t *testing.T) {
			peer, conn := net.Pipe()
			server := Server(conn, Config{MaxStreams: 4})
			go io.Copy(io.Discard, peer)
			go func() {
				for {
					st, err := server.Accept()
					if err != nil {
						return
					}
					go func() {
						io.Copy(st, st)
						st.Close()
					}()
				}
			}()
			peer.Write(input)
			peer.Close()
			<-server.Done()
		})
	})
}

func TestBuffer(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	var b buffer
	var model []byte
	for range 20_000 {
		if rnd.IntN(2) == 0 {
			p := make([]byte, rnd.IntN(3000))
			for i := range p {
				p[i] = byte(rnd.Uint32())
			}
			b.write(p)
			model = append(model, p...)
		} else {
			p := make([]byte, rnd.IntN(3500))
			n := b.read(p)
			if want := min(len(p), len(model)); n != want || !bytes.Equal(p[:n], model[:n]) {
				t.Fatalf("read %d bytes, want %d", n, want)
			}
			model = model[n:]
		}
		if b.len() != len(model) {
			t.Fatalf("holds %d bytes, want %d", b.len(), len(model))
		}
	}
}

func readN(t *testing.T, r io.Reader, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("still not true after five seconds")
}

func BenchmarkThroughput(b *testing.B) {
	client, server := pair(b, Config{})
	near, far := openPair(b, client, server)
	go io.Copy(io.Discard, far)
	chunk := make([]byte, 32<<10)
	b.SetBytes(int64(len(chunk)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := near.Write(chunk); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRoundTrip(b *testing.B) {
	client, server := pair(b, Config{})
	near, far := openPair(b, client, server)
	go io.Copy(far, far)
	p := make([]byte, 100)
	b.ReportAllocs()
	for b.Loop() {
		near.Write(p)
		io.ReadFull(near, p)
	}
}

func BenchmarkOpenClose(b *testing.B) {
	client, server := pair(b, Config{})
	go func() {
		for {
			st, err := server.Accept()
			if err != nil {
				return
			}
			go func() {
				io.Copy(io.Discard, st)
				st.Close()
			}()
		}
	}()
	b.ReportAllocs()
	for b.Loop() {
		st, err := client.Open()
		if err != nil {
			b.Fatal(err)
		}
		st.CloseWrite()
		io.Copy(io.Discard, st)
		st.Close()
	}
}
