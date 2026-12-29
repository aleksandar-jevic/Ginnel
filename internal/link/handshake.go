package link

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"time"

	"github.com/example/ginnel/internal/mux"
)

const (
	handshakeTimeout = 10 * time.Second
	maxMessage       = 4 << 10
)

// Hello is what an agent says first.
type Hello struct {
	Owner    string `json:"owner"`
	Secret   string `json:"secret"`
	Name     string `json:"name"`     // the wanted name; the server picks one if empty
	Instance string `json:"instance"` // random per process, to recognise a returning agent
}

// Welcome is the server's answer.
type Welcome struct {
	Name  string     `json:"name,omitempty"`
	URL   string     `json:"url,omitempty"`
	Error *Rejection `json:"error,omitempty"`
}

// A Rejection is the server's reason for not letting an agent in. Trying again
// does not help unless Retry is set.
type Rejection struct {
	Reason string `json:"reason"`
	Retry  bool   `json:"retry,omitempty"`
}

func (r *Rejection) Error() string { return r.Reason }

var validName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// ValidName reports whether name can be the first part of a host name.
func ValidName(name string) bool { return validName.MatchString(name) }

// Dial connects an agent to the server of the key.
func Dial(ctx context.Context, key Key, name, instance string) (*mux.Session, Welcome, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	dialer := tls.Dialer{Config: clientConfig(key.Pin)}
	conn, err := dialer.DialContext(ctx, "tcp", key.Addr)
	if err != nil {
		if errors.Is(err, ErrWrongServer) {
			return nil, Welcome{}, &Rejection{Reason: ErrWrongServer.Error()}
		}
		return nil, Welcome{}, err
	}
	welcome, err := greet(ctx, conn, Hello{Owner: key.Owner, Secret: key.Secret, Name: name, Instance: instance})
	if err != nil {
		conn.Close()
		return nil, Welcome{}, err
	}
	return mux.Client(conn, mux.Config{}), welcome, nil
}

func greet(ctx context.Context, conn net.Conn, hello Hello) (Welcome, error) {
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	var welcome Welcome
	if err := writeMessage(conn, hello); err != nil {
		return welcome, err
	}
	if err := readMessage(conn, &welcome); err != nil {
		return welcome, fmt.Errorf("the server did not answer: %w", err)
	}
	if welcome.Error != nil {
		return welcome, welcome.Error
	}
	return welcome, conn.SetDeadline(time.Time{})
}

// Accept does the server's part on a new connection. The callback decides about
// the agent. If it returns a Rejection, the agent is told the reason.
func Accept(conn net.Conn, admit func(Hello) (Welcome, error)) (*mux.Session, Hello, error) {
	conn.SetDeadline(time.Now().Add(handshakeTimeout))
	var hello Hello
	if err := readMessage(conn, &hello); err != nil {
		conn.Close()
		return nil, hello, err
	}
	welcome, err := admit(hello)
	if err != nil {
		rejection, ok := errors.AsType[*Rejection](err)
		if !ok {
			rejection = &Rejection{Reason: "the server has a problem; its log says more", Retry: true}
		}
		writeMessage(conn, Welcome{Error: rejection})
		conn.Close()
		return nil, hello, err
	}
	if err := writeMessage(conn, welcome); err != nil {
		conn.Close()
		return nil, hello, err
	}
	conn.SetDeadline(time.Time{})
	return mux.Server(conn, mux.Config{}), hello, nil
}

// A message is JSON with its length in two bytes before it. Nothing is read
// past its end, because the frames of the session follow directly.

func writeMessage(w io.Writer, message any) error {
	text, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if len(text) > maxMessage {
		return errors.New("message too long")
	}
	_, err = w.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(text))), text...))
	return err
}

func readMessage(r io.Reader, message any) error {
	var size [2]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint16(size[:])
	if n > maxMessage {
		return errors.New("message too long")
	}
	text := make([]byte, n)
	if _, err := io.ReadFull(r, text); err != nil {
		return err
	}
	return json.Unmarshal(text, message)
}
