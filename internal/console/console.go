// Package console is the web page on the developer's computer that shows the
// recorded requests.
package console

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/example/ginnel/internal/agent"
	"github.com/example/ginnel/internal/diff"
	"github.com/example/ginnel/internal/inspect"
)

//go:embed web
var web embed.FS

type server struct {
	agent *agent.Agent
	rec   *inspect.Recorder
}

// Handler serves the console of an agent.
//
// The console has no login, and what it shows is private. It is therefore only
// for loopback addresses, and it has to be careful even there, because any
// website can make a browser send requests to this computer. Requests need a
// local host name, which stops sites that point their own name at 127.0.0.1,
// and changes need the same origin.
func Handler(a *agent.Agent) http.Handler {
	s := &server{agent: a, rec: a.Recorder()}
	files, err := fs.Sub(web, "web")
	if err != nil {
		panic(err) // the directory is part of the program
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /api/live", s.live)
	mux.HandleFunc("GET /api/exchanges/{id}", s.exchange)
	mux.HandleFunc("GET /api/exchanges/{id}/{side}/body", s.body)
	mux.HandleFunc("GET /api/exchanges/{id}/comparison", s.comparison)
	mux.HandleFunc("POST /api/exchanges/{id}/replay", s.replay)
	mux.HandleFunc("DELETE /api/exchanges", s.clear)
	mux.HandleFunc("GET /api/search", s.search)
	return protect(http.NewCrossOriginProtection().Handler(mux))
}

func protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !local(r.Host) {
			http.Error(w, "The console answers only at localhost.", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func local(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = strings.Trim(hostport, "[]")
	}
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

type tunnel struct {
	State   agent.State `json:"state"`
	URL     string      `json:"url"`
	Server  string      `json:"server"`
	Target  string      `json:"target"`
	RTT     float64     `json:"rtt"` // milliseconds
	Problem string      `json:"problem,omitempty"`
}

func (s *server) tunnel() (tunnel, <-chan struct{}) {
	status, changed := s.agent.Status()
	return tunnel{
		State: status.State, URL: status.URL, Server: status.Server, Target: status.Target,
		RTT: inspect.Milliseconds(status.RTT), Problem: status.Problem,
	}, changed
}

// live is a stream of events: first "start" with everything there is, then
// "change" for each exchange and "tunnel" for the state of the connection.
func (s *server) live(w http.ResponseWriter, r *http.Request) {
	list, changes := s.rec.Follow(r.Context())
	status, statusChanged := s.tunnel()

	w.Header().Set("Content-Type", "text/event-stream")
	out := http.NewResponseController(w)
	send := func(event string, data any) error {
		text, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, text); err != nil {
			return err
		}
		return out.Flush()
	}
	if send("start", map[string]any{"tunnel": status, "exchanges": list}) != nil {
		return
	}
	// The round trip time changes without notice.
	refresh := time.NewTicker(5 * time.Second)
	defer refresh.Stop()
	for {
		var err error
		select {
		case change, ok := <-changes:
			if !ok {
				return // the page was too slow; it connects again and gets a new start
			}
			err = send("change", change)
		case <-statusChanged:
			status, statusChanged = s.tunnel()
			err = send("tunnel", status)
		case <-refresh.C:
			status, statusChanged = s.tunnel()
			err = send("tunnel", status)
		}
		if err != nil {
			return
		}
	}
}

func (s *server) find(w http.ResponseWriter, r *http.Request) (inspect.Exchange, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		if e, ok := s.rec.Get(id); ok {
			return e, true
		}
	}
	fail(w, http.StatusNotFound, inspect.ErrNotFound)
	return inspect.Exchange{}, false
}

type message struct {
	Header [][2]string `json:"header"`
	Body   bodyView    `json:"body"`
}

type detail struct {
	ID       int64             `json:"id"`
	ReplayOf int64             `json:"replayOf,omitempty"`
	Edited   bool              `json:"edited,omitempty"`
	Started  int64             `json:"started"`
	Client   string            `json:"client"`
	Method   string            `json:"method"`
	Host     string            `json:"host"`
	Path     string            `json:"path"`
	Kind     inspect.Kind      `json:"kind"`
	Status   int               `json:"status"`
	Text     string            `json:"statusText"`
	Open     bool              `json:"open,omitempty"`
	Failed   string            `json:"failed,omitempty"`
	Request  message           `json:"request"`
	Answer   message           `json:"answer"`
	Times    times             `json:"times"`
	Replays  []inspect.Summary `json:"replays"`
	Curl     string            `json:"curl"`
	GoTest   string            `json:"goTest"`
}

type times struct {
	Connected float64 `json:"connected"`
	Sent      float64 `json:"sent"`
	Answered  float64 `json:"answered"`
	Ended     float64 `json:"ended"`
}

func (s *server) exchange(w http.ResponseWriter, r *http.Request) {
	e, ok := s.find(w, r)
	if !ok {
		return
	}
	status, _ := s.agent.Status()
	reply(w, http.StatusOK, detail{
		ID: e.ID, ReplayOf: e.ReplayOf, Edited: e.Edited, Started: e.Started.UnixMilli(),
		Client: e.Client, Method: e.Method, Host: e.Host, Path: e.Path,
		Kind: e.Kind, Status: e.Status, Text: http.StatusText(e.Status), Open: e.Open, Failed: e.Failed,
		Request: message{Header: sorted(e.Request.Header), Body: view(e.Request)},
		Answer:  message{Header: sorted(e.Answer.Header), Body: view(e.Answer)},
		Times: times{
			Connected: inspect.Milliseconds(e.Times.Connected), Sent: inspect.Milliseconds(e.Times.Sent),
			Answered: inspect.Milliseconds(e.Times.Answered), Ended: inspect.Milliseconds(e.Times.Ended),
		},
		Replays: s.rec.Replays(e.ID),
		Curl:    e.Curl(status.Target),
		GoTest:  e.GoTest(),
	})
}

// body serves a recorded body as it came. The content was made by strangers and
// must not run as a page of the console, so everything but plain pictures is a
// download.
func (s *server) body(w http.ResponseWriter, r *http.Request) {
	e, ok := s.find(w, r)
	if !ok {
		return
	}
	m, name := e.Request, "request"
	if r.PathValue("side") == "answer" {
		m, name = e.Answer, "answer"
	}
	body, _ := m.Decoded()
	kind := mediaType(m.Header)
	if !pictures[kind] {
		kind = "application/octet-stream"
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%d.bin"`, name, e.ID))
	}
	w.Header().Set("Content-Type", kind)
	w.Write(body)
}

// comparison shows how the answer to a repeated request differs from the
// original one.
func (s *server) comparison(w http.ResponseWriter, r *http.Request) {
	after, ok := s.find(w, r)
	if !ok {
		return
	}
	before, ok := s.rec.Get(after.ReplayOf)
	if !ok {
		fail(w, http.StatusNotFound, errors.New("there is nothing to compare this with"))
		return
	}
	a, b := view(before.Answer), view(after.Answer)
	result := map[string]any{
		"before": map[string]any{"id": before.ID, "status": before.Status, "took": inspect.Milliseconds(before.Times.Ended)},
		"after":  map[string]any{"id": after.ID, "status": after.Status, "took": inspect.Milliseconds(after.Times.Ended)},
	}
	if a.Text != "" || b.Text != "" {
		result["lines"] = diff.Lines(a.Text, b.Text)
	}
	reply(w, http.StatusOK, result)
}

func (s *server) replay(w http.ResponseWriter, r *http.Request) {
	e, ok := s.find(w, r)
	if !ok {
		return
	}
	var edit *inspect.Edit
	if r.ContentLength != 0 {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		if err := json.NewDecoder(r.Body).Decode(&edit); err != nil {
			fail(w, http.StatusBadRequest, errors.New("the changes can't be read"))
			return
		}
	}
	// The request must go on when the page that asked for it is closed.
	id, err := s.rec.Replay(context.WithoutCancel(r.Context()), e.ID, edit)
	if err != nil {
		fail(w, http.StatusConflict, err)
		return
	}
	reply(w, http.StatusAccepted, map[string]int64{"id": id})
}

func (s *server) clear(w http.ResponseWriter, _ *http.Request) {
	s.rec.Clear()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, s.rec.Search(r.URL.Query().Get("q")))
}

func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data) // an error means that the page is gone
}

func fail(w http.ResponseWriter, status int, err error) {
	reply(w, status, map[string]string{"error": err.Error()})
}
