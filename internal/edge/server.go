// Package edge is the public side: it takes requests from the internet and
// hands each to the agent whose tunnel is asked for.
package edge

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/example/ginnel/internal/link"
	"github.com/example/ginnel/internal/mux"
	"github.com/example/ginnel/internal/notice"
)

// Options configure a Server.
type Options struct {
	// URL is where the public finds the server, like https://tunnel.example.com.
	// The tunnel "shop" is then at https://shop.tunnel.example.com.
	URL *url.URL
	// Grace is how long requests wait for an agent that lost its connection.
	Grace time.Duration
	// TrustProxy keeps the X-Forwarded headers of requests. Set it only if a
	// proxy in front of the server writes them.
	TrustProxy bool
	Identity   *link.Identity
	Keys       *Keys
	Log        *slog.Logger
}

// Server connects public requests with agents.
type Server struct {
	opt      Options
	domain   string
	registry *registry
	greeting chan struct{} // limits the connections that haven't shown a key yet
}

// New returns a server. Call Serve to start it.
func New(opt Options) *Server {
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	return &Server{
		opt:      opt,
		domain:   strings.ToLower(opt.URL.Hostname()),
		registry: newRegistry(opt.Grace),
		greeting: make(chan struct{}, 256),
	}
}

// Serve takes public requests from public and agents from tunnels until ctx
// ends. Then requests that are being answered get ten seconds to finish.
func (s *Server) Serve(ctx context.Context, public, tunnels net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	web := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// There is no limit for whole requests: uploads, event streams and
		// WebSockets may take as long as they need.
		ErrorLog: slog.NewLogLogger(s.opt.Log.Handler(), slog.LevelDebug),
	}
	failed := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Go(func() { failed <- web.Serve(public) })
	wg.Go(func() { failed <- s.acceptAgents(ctx, tls.NewListener(tunnels, s.opt.Identity.ServerConfig())) })
	wg.Go(func() { s.dropRevoked(ctx) })

	var err error
	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	cancel()
	finish, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	web.Shutdown(finish)
	web.Close()
	tunnels.Close()
	s.registry.closeWhere(func(*tunnel) bool { return true })
	wg.Wait()
	return err
}

func (s *Server) acceptAgents(ctx context.Context, l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			s.opt.Log.Warn("could not accept a connection", "error", err)
			time.Sleep(100 * time.Millisecond) // out of file descriptors, most likely
			continue
		}
		s.greeting <- struct{}{}
		go func() {
			defer func() { <-s.greeting }()
			s.admit(conn)
		}()
	}
}

func (s *Server) admit(conn net.Conn) {
	log := s.opt.Log.With("from", conn.RemoteAddr().String())
	var welcome link.Welcome
	session, hello, err := link.Accept(conn, func(hello link.Hello) (link.Welcome, error) {
		name, err := s.nameFor(hello)
		if err != nil {
			return link.Welcome{}, err
		}
		welcome = link.Welcome{Name: name, URL: s.urlOf(name)}
		return welcome, nil
	})
	if err != nil {
		log.Info("agent turned away", "error", err)
		return
	}
	if err := s.registry.join(welcome.Name, hello.Owner, hello.Instance, session, s.handlerFor(session)); err != nil {
		// Another agent took the name in the moment since nameFor looked. This
		// one will try again and then learn the reason.
		session.Close()
		return
	}
	log.Info("tunnel open", "name", welcome.Name, "owner", hello.Owner)
	go func() {
		<-session.Done()
		log.Info("tunnel closed", "name", welcome.Name, "owner", hello.Owner, "reason", session.Err())
	}()
}

// nameFor checks the key and settles the name of the tunnel.
func (s *Server) nameFor(hello link.Hello) (string, error) {
	access, ok, err := s.opt.Keys.Check(hello.Owner, hello.Secret)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", &link.Rejection{Reason: "the server does not know this key; it may have been revoked"}
	}
	name := hello.Name
	if name == "" && len(access.Names) > 0 {
		name = access.Names[0]
	}
	if name == "" {
		for range 20 {
			name = randomName()
			if s.registry.available(name, hello.Owner, hello.Instance) {
				break
			}
		}
	}
	if !link.ValidName(name) {
		return "", &link.Rejection{Reason: fmt.Sprintf("%q can't be a name: use up to 40 letters a-z, digits and hyphens", name)}
	}
	if len(access.Names) > 0 && !slices.Contains(access.Names, name) {
		return "", &link.Rejection{Reason: fmt.Sprintf("this key may not use the name %q, only %s", name, strings.Join(access.Names, ", "))}
	}
	if !s.registry.available(name, hello.Owner, hello.Instance) {
		return "", &link.Rejection{Reason: fmt.Sprintf("the name %q is in use by another agent", name)}
	}
	return name, nil
}

func (s *Server) urlOf(name string) string {
	u := url.URL{Scheme: s.opt.URL.Scheme, Host: name + "." + s.opt.URL.Host}
	return u.String()
}

// dropRevoked ends the tunnels of keys that are no longer in the list.
func (s *Server) dropRevoked(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		info, err := os.Stat(s.opt.Keys.path)
		if err != nil || info.ModTime().Equal(last) {
			continue
		}
		list, err := s.opt.Keys.List()
		if err != nil {
			s.opt.Log.Warn("could not read the keys", "error", err)
			continue
		}
		last = info.ModTime()
		s.registry.closeWhere(func(t *tunnel) bool {
			return !slices.ContainsFunc(list, func(a Access) bool { return a.Owner == t.owner })
		})
	}
}

// ServeHTTP answers a public request.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == s.domain && r.URL.Path == "/healthz" {
		w.Write([]byte("ok\n"))
		return
	}
	name, ok := strings.CutSuffix(host, "."+s.domain)
	if !ok {
		notice.Write(w, r, notice.Notice{
			Status: http.StatusNotFound, Code: "no-name",
			Title: "This is a Ginnel server",
			Text:  "Tunnels are at names in front of this address, like name." + s.domain + ".",
		})
		return
	}
	handler, err := s.registry.route(r.Context(), name)
	switch {
	case err == nil:
		handler.ServeHTTP(w, r)
	case errors.Is(err, errNoTunnel):
		notice.Write(w, r, notice.Notice{
			Status: http.StatusNotFound, Code: "no-tunnel",
			Title: "No tunnel here",
			Text:  "Nobody has a tunnel open at " + host + " right now. If it is yours, start the agent and reload.",
		})
	case errors.Is(err, errAway):
		notice.Write(w, r, notice.Notice{
			Status: http.StatusBadGateway, Code: "agent-away",
			Title: "The tunnel lost its connection",
			Text:  "The computer behind " + host + " went offline a moment ago and is not back yet. Try again shortly.",
		})
	}
}

// handlerFor returns the proxy into one session. Each request gets a stream of
// its own. Opening one costs eight bytes and no waiting, so nothing is gained
// by keeping streams for later, and a stream that ends tells the agent at once
// when a visitor has gone away.
func (s *Server) handlerFor(session *mux.Session) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = "http"
			r.Out.URL.Host = r.In.Host
			r.Out.URL.RawQuery = r.In.URL.RawQuery // as it came, even if it is odd
			r.Out.Host = r.In.Host
			if !s.opt.TrustProxy {
				r.SetXForwarded()
				return
			}
			// SetXForwarded adds the address of the proxy to the list.
			r.Out.Header["X-Forwarded-For"] = r.In.Header["X-Forwarded-For"]
			r.SetXForwarded()
			for _, name := range []string{"X-Forwarded-Host", "X-Forwarded-Proto"} {
				if value := r.In.Header.Get(name); value != "" {
					r.Out.Header.Set(name, value)
				}
			}
		},
		Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return session.Open()
			},
			DisableKeepAlives:  true,
			DisableCompression: true,
		},
		BufferPool:   buffers{},
		ErrorLog:     slog.NewLogLogger(s.opt.Log.Handler(), slog.LevelDebug),
		ErrorHandler: proxyError,
	}
}

func proxyError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil: // the visitor has left
		w.WriteHeader(http.StatusBadGateway)
	case errors.Is(err, mux.ErrTooManyStreams), errors.Is(err, mux.ErrRefused):
		w.Header().Set("Retry-After", "1")
		notice.Write(w, r, notice.Notice{
			Status: http.StatusServiceUnavailable, Code: "too-many-requests-at-once",
			Title: "The tunnel is full",
			Text:  "Too many requests are being answered at the same time. Try again in a second.",
		})
	default:
		notice.Write(w, r, notice.Notice{
			Status: http.StatusBadGateway, Code: "tunnel-broke",
			Title: "The tunnel broke during this request",
			Text:  "The request may or may not have reached the app. Try again if that does no harm.",
		})
	}
}

// buffers lends out the memory for copying bodies.
type buffers struct{}

var bufferPool = sync.Pool{New: func() any { return new([32 << 10]byte) }}

func (buffers) Get() []byte  { return bufferPool.Get().(*[32 << 10]byte)[:] }
func (buffers) Put(b []byte) { bufferPool.Put((*[32 << 10]byte)(b)) }
