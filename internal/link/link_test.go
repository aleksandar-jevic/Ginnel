package link

import (
	"crypto/tls"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestKeyText(t *testing.T) {
	key := Key{Owner: "laptop", Secret: NewSecret(), Addr: "tunnel.example.com:7401", Pin: NewSecret()}
	got, err := ParseKey("  " + key.String() + "\n")
	if err != nil || got != key {
		t.Errorf("got %+v, %v", got, err)
	}
	v6 := Key{Owner: "a", Secret: "b", Addr: "[::1]:7401", Pin: "c"}
	if got, err := ParseKey(v6.String()); err != nil || got != v6 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestBrokenKeys(t *testing.T) {
	for _, text := range []string{
		"", "laptop", "https://laptop:topsecret@host:1/pin", "ginnel://host:1/pin",
		"ginnel://laptop:topsecret@host/pin", "ginnel://laptop:topsecret@host:1", "ginnel://laptop@host:1/pin",
		"ginnel://laptop:topsecret@host:port/pin", "ginnel://laptop:topsecret%@host:1/pin",
	} {
		_, err := ParseKey(text)
		if err == nil {
			t.Errorf("%q was accepted", text)
		} else if strings.Contains(err.Error(), "topsecret") {
			t.Errorf("the error shows the secret: %v", err)
		}
	}
}

func TestIdentityIsKept(t *testing.T) {
	dir := t.TempDir()
	first, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first.Pin() != second.Pin() {
		t.Error("the server has a new identity after a restart")
	}
}

// serve answers one connection with id, and lets in whoever knows "secret".
func serve(t *testing.T, id *Identity) (addr string) {
	l, err := tls.Listen("tcp", "127.0.0.1:0", id.ServerConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		session, _, err := Accept(conn, func(h Hello) (Welcome, error) {
			switch h.Secret {
			case "secret":
				return Welcome{Name: h.Name, URL: "https://" + h.Name + ".example.com"}, nil
			case "trouble":
				return Welcome{}, errors.New("disk full: /secret/path")
			}
			return Welcome{}, &Rejection{Reason: "unknown key"}
		})
		if err == nil {
			t.Cleanup(func() { session.Close() })
		}
	}()
	return l.Addr().String()
}

func newTestIdentity(t *testing.T) *Identity {
	id, err := LoadIdentity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestHandshake(t *testing.T) {
	id := newTestIdentity(t)
	key := Key{Owner: "laptop", Secret: "secret", Pin: id.Pin(), Addr: serve(t, id)}
	session, welcome, err := Dial(t.Context(), key, "shop", "i")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if welcome.URL != "https://shop.example.com" {
		t.Errorf("got %+v", welcome)
	}
}

func TestHandshakeRejected(t *testing.T) {
	id := newTestIdentity(t)
	key := Key{Owner: "laptop", Secret: "wrong", Pin: id.Pin(), Addr: serve(t, id)}
	_, _, err := Dial(t.Context(), key, "shop", "i")
	if r, ok := errors.AsType[*Rejection](err); !ok || r.Reason != "unknown key" || r.Retry {
		t.Errorf("got %v", err)
	}
}

// Trouble on the server is worth another try, and its details stay there.
func TestHandshakeServerTrouble(t *testing.T) {
	id := newTestIdentity(t)
	key := Key{Owner: "laptop", Secret: "trouble", Pin: id.Pin(), Addr: serve(t, id)}
	_, _, err := Dial(t.Context(), key, "shop", "i")
	if r, ok := errors.AsType[*Rejection](err); !ok || !r.Retry || strings.Contains(r.Reason, "disk") {
		t.Errorf("got %v", err)
	}
}

// Someone who redirects the traffic to a server of their own must not get to
// see the secret.
func TestWrongServer(t *testing.T) {
	real, fake := newTestIdentity(t), newTestIdentity(t)
	l, err := tls.Listen("tcp", "127.0.0.1:0", fake.ServerConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	received := make(chan int, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		n, _ := conn.Read(make([]byte, 100))
		received <- n
	}()
	key := Key{Owner: "laptop", Secret: "secret", Pin: real.Pin(), Addr: l.Addr().String()}
	_, _, err = Dial(t.Context(), key, "shop", "i")
	if r, ok := errors.AsType[*Rejection](err); !ok || r.Retry {
		t.Errorf("got %v", err)
	}
	if n := <-received; n != 0 {
		t.Errorf("the wrong server received %d bytes", n)
	}
}

func FuzzReadMessage(f *testing.F) {
	f.Add([]byte("\x00\x02{}"))
	f.Add([]byte("\xff\xff{"))
	f.Fuzz(func(t *testing.T, input []byte) {
		near, far := net.Pipe()
		go func() { far.Write(input); far.Close() }()
		var h Hello
		readMessage(near, &h)
		near.Close()
	})
}
