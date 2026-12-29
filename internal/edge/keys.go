package edge

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/example/ginnel/internal/link"
)

// Access is one key that may open tunnels.
type Access struct {
	Owner   string    `json:"owner"`
	Hash    string    `json:"hash"`            // of the secret
	Names   []string  `json:"names,omitempty"` // the only names it may use, if any are given
	Created time.Time `json:"created"`
}

// Keys is the list of keys, in a file that the running server and the command
// line share. The file is read whenever it is needed, so that a new or revoked
// key counts at once.
type Keys struct{ path string }

// OpenKeys returns the list in dir.
func OpenKeys(dir string) *Keys { return &Keys{path: filepath.Join(dir, "keys.json")} }

// List returns all keys.
func (k *Keys) List() ([]Access, error) {
	text, err := os.ReadFile(k.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Access
	if err := json.Unmarshal(text, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", k.path, err)
	}
	return list, nil
}

// Add makes a key and returns its secret, which is not stored anywhere.
func (k *Keys) Add(owner string, names []string) (secret string, err error) {
	if !link.ValidName(owner) {
		return "", fmt.Errorf("%q can't be the name of a key: use up to 40 letters a-z, digits and hyphens", owner)
	}
	for _, name := range names {
		if !link.ValidName(name) {
			return "", fmt.Errorf("%q can't be the name of a tunnel: use up to 40 letters a-z, digits and hyphens", name)
		}
	}
	list, err := k.List()
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(list, func(a Access) bool { return a.Owner == owner }) {
		return "", fmt.Errorf("there is a key named %q already; revoke it first", owner)
	}
	secret = link.NewSecret()
	list = append(list, Access{Owner: owner, Hash: link.HashSecret(secret), Names: names, Created: time.Now().UTC()})
	return secret, k.save(list)
}

// Revoke removes a key.
func (k *Keys) Revoke(owner string) error {
	list, err := k.List()
	if err != nil {
		return err
	}
	rest := slices.DeleteFunc(slices.Clone(list), func(a Access) bool { return a.Owner == owner })
	if len(rest) == len(list) {
		return fmt.Errorf("there is no key named %q", owner)
	}
	return k.save(rest)
}

// Check returns the key that belongs to owner and secret, if there is one.
func (k *Keys) Check(owner, secret string) (Access, bool, error) {
	list, err := k.List()
	if err != nil {
		return Access{}, false, err
	}
	hash := link.HashSecret(secret)
	for _, a := range list {
		if a.Owner == owner && subtle.ConstantTimeCompare([]byte(a.Hash), []byte(hash)) == 1 {
			return a, true, nil
		}
	}
	return Access{}, false, nil
}

// save replaces the file in one step, so that a server that reads it at the
// same time sees either the old list or the new one.
func (k *Keys) save(list []Access) error {
	text, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(k.path), 0o700); err != nil {
		return err
	}
	tmp := k.path + ".tmp"
	if err := os.WriteFile(tmp, append(text, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, k.path)
}
