// Package link is the secure connection between an agent and the public server:
// the key that lets an agent in, the server's identity, and the first messages.
package link

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"strings"
)

// A Key is all that an agent needs to connect: where the server is, how to
// recognise it, and the secret that proves who is asking. It is written as one
// line, ginnel://owner:secret@host:port/pin.
type Key struct {
	Owner  string
	Secret string
	Addr   string // host:port of the server's tunnel port
	Pin    string // see Identity.Pin
}

var errKey = errors.New("this is not a complete key; it looks like ginnel://name:secret@host:port/pin")

// ParseKey reads the text form of a key. The errors never contain the key.
func ParseKey(s string) (Key, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Scheme != "ginnel" || u.User == nil {
		return Key{}, errKey
	}
	secret, _ := u.User.Password()
	k := Key{Owner: u.User.Username(), Secret: secret, Addr: u.Host, Pin: strings.Trim(u.Path, "/")}
	host, port, err := net.SplitHostPort(k.Addr)
	if err != nil || host == "" || port == "" || k.Owner == "" || k.Secret == "" || k.Pin == "" {
		return Key{}, errKey
	}
	return k, nil
}

func (k Key) String() string {
	u := url.URL{Scheme: "ginnel", User: url.UserPassword(k.Owner, k.Secret), Host: k.Addr, Path: "/" + k.Pin}
	return u.String()
}

// NewSecret returns 256 random bits as text.
func NewSecret() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashSecret returns what the server keeps instead of the secret. The secret is
// random and long, so a plain fast hash is enough: there is nothing to guess.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
