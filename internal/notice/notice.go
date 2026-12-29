// Package notice writes the answers that come from Ginnel itself and not from
// the app behind the tunnel.
package notice

import (
	_ "embed"
	"encoding/json"
	"html/template"
	"net/http"
	"strings"
)

// Header is set on every notice, so that a client can tell it from an answer
// of the app.
const Header = "Ginnel-Error"

// A Notice says what went wrong and what to do about it.
type Notice struct {
	Status int
	Code   string // for programs, like "no-tunnel"
	Title  string
	Text   string
}

//go:embed notice.html
var source string

var page = template.Must(template.New("notice").Parse(source))

// Write answers a request with n: as a page for browsers, as JSON for clients
// that ask for it, and otherwise as text.
func Write(w http.ResponseWriter, r *http.Request, n Notice) {
	h := w.Header()
	h.Set(Header, n.Code)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	accept := r.Header.Get("Accept")
	switch {
	case strings.Contains(accept, "text/html"):
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		w.WriteHeader(n.Status)
		page.Execute(w, n)
	case strings.Contains(accept, "json"):
		h.Set("Content-Type", "application/json")
		w.WriteHeader(n.Status)
		json.NewEncoder(w).Encode(map[string]string{"error": n.Code, "message": n.Title + ". " + n.Text})
	default:
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(n.Status)
		w.Write([]byte(n.Title + ". " + n.Text + "\n"))
	}
}
