// Package agent is the developer's side: it keeps a tunnel open and passes the
// requests that come out of it to the local app.
package agent

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"github.com/example/ginnel/internal/inspect"
	"github.com/example/ginnel/internal/link"
	"github.com/example/ginnel/internal/mux"
	"github.com/example/ginnel/internal/notice"
)

// Options configure an Agent.
type Options struct {
	Key  link.Key
	Name string // the wanted name; the server picks one if empty
	// Target is the local app, like http://localhost:3000.
	Target *url.URL
	// KeepHost passes on the public host name. Otherwise the app sees the
	// address in Target, which is what development servers insist on.
	KeepHost bool
	// User and Password, if set, are asked of every visitor.
	User, Password string
	Limits         inspect.Limits
	Log            *slog.Logger
}

// State says how the tunnel is doing.
type State string

const (
	Connecting State = "connecting"
	Online     State = "online"
	Offline    State = "offline" // the connection was lost; the agent keeps trying
	Stopped    State = "stopped"
)

// Status is a snapshot for people.
type Status struct {
	State   State
	Name    string
	URL     string
	Server  string
	Target  string
	RTT     time.Duration
	Problem string // why the tunnel is not online
}

// Agent keeps one tunnel open.
type Agent struct {
	opt      Options
	instance string
	recorder *inspect.Recorder
	handler  http.Handler
	dial     func(ctx context.Context, name string) (*mux.Session, link.Welcome, error)

	mu      sync.Mutex
	status  Status
	session *mux.Session
	changed chan struct{} // closed and replaced whenever the status changes
}

// New returns an agent. Call Run to open the tunnel.
func New(opt Options) *Agent {
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	a := &Agent{
		opt:      opt,
		instance: link.NewSecret(),
		status:   Status{State: Connecting, Name: opt.Name, Server: opt.Key.Addr, Target: opt.Target.String()},
		changed:  make(chan struct{}),
	}
	a.recorder = inspect.NewRecorder(a.proxy(), opt.Limits)
	a.handler = a.recorder
	if opt.User != "" || opt.Password != "" {
		a.handler = a.protect(a.recorder)
	}
	a.dial = func(ctx context.Context, name string) (*mux.Session, link.Welcome, error) {
		return link.Dial(ctx, opt.Key, name, a.instance)
	}
	return a
}

// Recorder returns the record of all requests.
func (a *Agent) Recorder() *inspect.Recorder { return a.recorder }

// Status returns the current status and a channel that is closed when it
// changes.
func (a *Agent) Status() (Status, <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	status := a.status
	if a.session != nil {
		status.RTT = a.session.RTT()
	}
	return status, a.changed
}

func (a *Agent) update(session *mux.Session, change func(*Status)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.session = session
	change(&a.status)
	close(a.changed)
	a.changed = make(chan struct{})
}

// Run keeps the tunnel open until ctx ends, and then returns nil after the
// running requests have finished. It returns an error only if trying again
// makes no sense, for example because the key was revoked.
func (a *Agent) Run(ctx context.Context) (err error) {
	defer func() {
		a.update(nil, func(s *Status) {
			s.State, s.Problem = Stopped, ""
			if err != nil {
				s.Problem = err.Error()
			}
		})
	}()
	pause := backoff{}
	name := a.opt.Name
	for {
		session, welcome, err := a.dial(ctx, name)
		if ctx.Err() != nil {
			if session != nil {
				session.Close()
			}
			return nil
		}
		if rejection, ok := errors.AsType[*link.Rejection](err); ok && !rejection.Retry {
			return rejection
		}
		if err == nil {
			name = welcome.Name // so that a made-up name survives a reconnect
			a.update(session, func(s *Status) {
				s.State, s.Name, s.URL, s.Problem = Online, welcome.Name, welcome.URL, ""
			})
			a.opt.Log.Info("tunnel open", "url", welcome.URL)
			started := time.Now()
			a.serve(ctx, session)
			if ctx.Err() != nil {
				return nil
			}
			err = session.Err()
			if time.Since(started) > time.Minute {
				pause = backoff{}
			}
		}
		wait := pause.next()
		a.update(nil, func(s *Status) {
			if s.State == Online {
				s.State = Offline
			}
			s.Problem = err.Error()
		})
		a.opt.Log.Warn("no connection to the server", "error", err, "retry_in", wait.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// serve answers the requests of one session until it ends or ctx does.
func (a *Agent) serve(ctx context.Context, session *mux.Session) {
	web := &http.Server{
		Handler:           a.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(a.opt.Log.Handler(), slog.LevelDebug),
	}
	stop := context.AfterFunc(ctx, func() {
		finish, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		session.Shutdown(finish)
	})
	defer stop()
	web.Serve(session) // a session is a net.Listener
	<-session.Done()
	web.Close()
}

// backoff doubles the pause after every failure, up to half a minute. The
// random part keeps many agents from returning in the same moment when their
// server restarts.
type backoff struct{ failures int }

func (b *backoff) next() time.Duration {
	pause := min(250*time.Millisecond<<min(b.failures, 10), 30*time.Second)
	b.failures++
	return pause/2 + rand.N(pause/2)
}

// proxy passes requests to the local app.
func (a *Agent) proxy() http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(a.opt.Target)
			r.Out.URL.RawQuery = r.In.URL.RawQuery // as it came, even if it is odd
			if a.opt.KeepHost {
				r.Out.Host = r.In.Host
			}
			for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if values := r.In.Header.Values(name); len(values) > 0 {
					r.Out.Header[name] = values
				}
			}
		},
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			DisableCompression:  true,
			MaxIdleConnsPerHost: 32,
			IdleConnTimeout:     30 * time.Second,
		},
		ErrorLog:     slog.NewLogLogger(a.opt.Log.Handler(), slog.LevelDebug),
		ErrorHandler: a.noAnswer,
	}
}

func (a *Agent) noAnswer(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		w.WriteHeader(http.StatusBadGateway) // the visitor has left
		return
	}
	n := notice.Notice{
		Status: http.StatusBadGateway, Code: "app-broke",
		Title: "The app did not answer",
		Text:  "The app at " + a.opt.Target.Host + " took the request but closed the connection without an answer.",
	}
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "dial" {
		n.Code = "app-down"
		n.Title = "Nothing is running at " + a.opt.Target.Host
		n.Text = "The tunnel works, but the app behind it can't be reached. Start it and reload."
		if _, unknown := errors.AsType[*net.DNSError](err); unknown || op.Timeout() {
			n.Title = "Can't reach " + a.opt.Target.Host
		}
	}
	inspect.Fail(w, n.Title+". "+err.Error())
	notice.Write(w, r, n)
}

// protect asks visitors for a password before anything reaches the app.
func (a *Agent) protect(next http.Handler) http.Handler {
	equal := func(x, y string) bool { return subtle.ConstantTimeCompare([]byte(x), []byte(y)) == 1 }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		userOK, passwordOK := equal(user, a.opt.User), equal(password, a.opt.Password)
		if !userOK || !passwordOK {
			w.Header().Set("WWW-Authenticate", `Basic realm="Ginnel", charset="UTF-8"`)
			notice.Write(w, r, notice.Notice{
				Status: http.StatusUnauthorized, Code: "password-needed",
				Title: "This tunnel asks for a password",
				Text:  "Reload the page and enter the user name and password that you were given.",
			})
			return
		}
		r.Header.Del("Authorization") // it was meant for this check
		next.ServeHTTP(w, r)
	})
}
