package edge

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/example/ginnel/internal/mux"
)

var (
	errNoTunnel  = errors.New("there is no tunnel with this name")
	errAway      = errors.New("the agent of this tunnel lost its connection and did not come back in time")
	errNameTaken = errors.New("this name is in use")
)

// maxWaiting is how many requests per tunnel may wait for a lost agent.
const maxWaiting = 256

// registry knows the tunnels.
//
// When an agent loses its connection, its tunnel stays for the time of grace.
// Requests that arrive meanwhile wait, so a laptop that changes from cable to
// Wi-Fi answers late instead of not at all. An agent that says goodbye is
// forgotten at once.
type registry struct {
	grace time.Duration

	mu      sync.Mutex
	tunnels map[string]*tunnel
}

type tunnel struct {
	name     string
	owner    string
	instance string
	session  *mux.Session  // nil while the agent is away
	handler  http.Handler  // sends requests into session
	back     chan struct{} // closed when the agent is back or given up on
	giveUp   *time.Timer
	waiting  int
}

func newRegistry(grace time.Duration) *registry {
	return &registry{grace: grace, tunnels: make(map[string]*tunnel)}
}

// available reports whether an agent could join under this name.
func (r *registry) available(name, owner, instance string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tunnels[name].admits(owner, instance)
}

func (t *tunnel) admits(owner, instance string) bool {
	if t == nil {
		return true
	}
	// Two processes with one key would take the name from each other for ever.
	// The same process may: its old connection is dead and just not noticed yet.
	return t.owner == owner && (t.session == nil || t.instance == instance)
}

// join makes session the way to reach name, until it ends.
func (r *registry) join(name, owner, instance string, session *mux.Session, handler http.Handler) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.tunnels[name]
	if !t.admits(owner, instance) {
		return errNameTaken
	}
	if t == nil {
		t = &tunnel{name: name, owner: owner}
		r.tunnels[name] = t
	}
	old := t.session
	t.instance, t.session, t.handler = instance, session, handler
	if old != nil {
		old.Close()
	} else if t.back != nil {
		t.giveUp.Stop()
		close(t.back)
		t.back = nil
	}
	go r.watch(t, session)
	return nil
}

func (r *registry) watch(t *tunnel, session *mux.Session) {
	select {
	case <-session.GoingAway():
		r.mu.Lock()
		defer r.mu.Unlock()
		if t.session == session {
			delete(r.tunnels, t.name)
		}
	case <-session.Done():
		r.mu.Lock()
		defer r.mu.Unlock()
		if t.session != session || r.tunnels[t.name] != t {
			return // it was replaced, or the server has closed it
		}
		back := make(chan struct{})
		t.session, t.handler, t.back = nil, nil, back
		t.giveUp = time.AfterFunc(r.grace, func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if t.back == back {
				delete(r.tunnels, t.name)
				close(back)
			}
		})
	}
}

// route returns the handler for a tunnel. If its agent is away, it waits.
func (r *registry) route(ctx context.Context, name string) (http.Handler, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	missing := errNoTunnel
	for {
		t := r.tunnels[name]
		if t == nil {
			return nil, missing
		}
		if t.session != nil {
			return t.handler, nil
		}
		if t.waiting >= maxWaiting {
			return nil, errAway
		}
		missing = errAway
		back := t.back
		t.waiting++
		r.mu.Unlock()
		select {
		case <-back:
		case <-ctx.Done():
		}
		r.mu.Lock()
		t.waiting--
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// closeWhere ends the tunnels for which drop returns true, without grace.
func (r *registry) closeWhere(drop func(*tunnel) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, t := range r.tunnels {
		if !drop(t) {
			continue
		}
		delete(r.tunnels, name)
		if t.session != nil {
			t.session.Close()
		} else {
			t.giveUp.Stop()
			close(t.back)
			t.back = nil
		}
	}
}
