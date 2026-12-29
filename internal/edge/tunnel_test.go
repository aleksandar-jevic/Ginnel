package edge_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/example/ginnel/internal/agent"
	"github.com/example/ginnel/internal/edge"
	"github.com/example/ginnel/internal/inspect"
	"github.com/example/ginnel/internal/link"
)

// world is a public server on loopback.
type world struct {
	t      testing.TB
	public string // host:port
	tunnel string
	keys   *edge.Keys
	id     *link.Identity
}

func newWorld(t testing.TB, change ...func(*edge.Options)) *world {
	t.Helper()
	dir := t.TempDir()
	id, err := link.LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	public, tunnels := listen(t), listen(t)
	w := &world{t: t, public: public.Addr().String(), tunnel: tunnels.Addr().String(), keys: edge.OpenKeys(dir), id: id}
	opt := edge.Options{
		URL: &url.URL{Scheme: "http", Host: "tunnel.test"}, Grace: 5 * time.Second, Identity: id, Keys: w.keys,
	}
	for _, f := range change {
		f(&opt)
	}
	server := edge.New(opt)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { server.Serve(ctx, public, tunnels); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return w
}

func listen(t testing.TB) net.Listener {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (w *world) key(owner string, names ...string) link.Key {
	w.t.Helper()
	secret, err := w.keys.Add(owner, names)
	if err != nil {
		w.t.Fatal(err)
	}
	return link.Key{Owner: owner, Secret: secret, Addr: w.tunnel, Pin: w.id.Pin()}
}

type running struct {
	*agent.Agent
	stop   func()
	result chan error
}

func start(t testing.TB, opt agent.Options) *running {
	ctx, cancel := context.WithCancel(context.Background())
	a := &running{Agent: agent.New(opt), stop: cancel, result: make(chan error, 1)}
	done := make(chan struct{})
	go func() { a.result <- a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return a
}

func (a *running) waitFor(t testing.TB, want agent.State) agent.Status {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		status, changed := a.Status()
		if status.State == want {
			return status
		}
		select {
		case <-changed:
		case <-timeout:
			t.Fatalf("the agent is %s and not %s: %s", status.State, want, status.Problem)
		}
	}
}

// open starts an app with a tunnel to it and returns a client whose requests
// all go to the public server.
func (w *world) open(name string, app http.Handler, change func(*agent.Options)) (*http.Client, *running) {
	w.t.Helper()
	local := httptest.NewServer(app)
	w.t.Cleanup(local.Close)
	target, _ := url.Parse(local.URL)
	opt := agent.Options{Key: w.key(name + "-key"), Name: name, Target: target}
	if change != nil {
		change(&opt)
	}
	a := start(w.t, opt)
	a.waitFor(w.t, agent.Online)
	return w.client(), a
}

func (w *world) client() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "tcp", w.public)
			},
			DisableCompression: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func body(t testing.TB, r *http.Response, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	text, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestRequestArrivesUnchanged(t *testing.T) {
	w := newWorld(t)
	var got *http.Request
	var gotBody []byte
	client, _ := w.open("shop", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		got = r
		gotBody, _ = io.ReadAll(r.Body)
		rw.Header().Add("Set-Cookie", "a=1")
		rw.Header().Add("Set-Cookie", "b=2")
		rw.Header().Set("Location", "/next")
		rw.WriteHeader(http.StatusSeeOther)
		io.WriteString(rw, "go on")
	}), nil)

	r, _ := http.NewRequest("PATCH", "http://shop.tunnel.test/a%2Fb/c?x=1;y&z=%zz", strings.NewReader("hello"))
	r.Header.Set("X-Forwarded-For", "6.6.6.6") // a visitor who lies
	r.Header.Set("Authorization", "Bearer abc")
	answer, err := client.Do(r)
	if text := body(t, answer, err); text != "go on" || answer.StatusCode != http.StatusSeeOther {
		t.Errorf("answer %d %q", answer.StatusCode, text)
	}
	if c := answer.Header.Values("Set-Cookie"); len(c) != 2 || answer.Header.Get("Location") != "/next" {
		t.Errorf("answer header %v", answer.Header)
	}
	if got.Method != "PATCH" || got.RequestURI != "/a%2Fb/c?x=1;y&z=%zz" || string(gotBody) != "hello" {
		t.Errorf("the app got %s %s %q", got.Method, got.RequestURI, gotBody)
	}
	for name, want := range map[string]string{
		"Authorization": "Bearer abc", "X-Forwarded-For": "127.0.0.1",
		"X-Forwarded-Host": "shop.tunnel.test", "X-Forwarded-Proto": "http", "Connection": "",
	} {
		if v := got.Header.Get(name); v != want {
			t.Errorf("%s: %q, want %q", name, v, want)
		}
	}
	if !strings.HasPrefix(got.Host, "127.0.0.1:") {
		t.Errorf("the app got host %q instead of its own", got.Host)
	}
}

func TestBehindAProxy(t *testing.T) {
	w := newWorld(t, func(o *edge.Options) { o.TrustProxy = true })
	got := make(chan http.Header, 1)
	client, a := w.open("shop", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got <- r.Header }), nil)
	r, _ := http.NewRequest("GET", "http://shop.tunnel.test/", nil)
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	r.Header.Set("X-Forwarded-Proto", "https")
	answer, err := client.Do(r)
	body(t, answer, err)
	header := <-got
	for name, want := range map[string]string{
		"X-Forwarded-For": "203.0.113.9, 127.0.0.1", "X-Forwarded-Proto": "https", "X-Forwarded-Host": "shop.tunnel.test",
	} {
		if v := header.Get(name); v != want {
			t.Errorf("%s: %q, want %q", name, v, want)
		}
	}
	if e, _ := a.Recorder().Get(1); e.Client != "203.0.113.9" {
		t.Errorf("the visitor is shown as %s", e.Client)
	}
}

func TestLargeBodiesInParallel(t *testing.T) {
	w := newWorld(t)
	client, a := w.open("shop", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.Copy(rw, r.Body)
	}), nil)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			sent := make([]byte, 3<<20+i)
			rnd := rand.New(rand.NewPCG(uint64(i), 0))
			for j := range sent {
				sent[j] = byte(rnd.Uint32())
			}
			answer, err := client.Post("http://shop.tunnel.test/", "application/octet-stream", bytes.NewReader(sent))
			if err != nil {
				t.Error(err)
				return
			}
			defer answer.Body.Close()
			h := sha256.New()
			if _, err := io.Copy(h, answer.Body); err != nil {
				t.Error(err)
			}
			if want := sha256.Sum256(sent); !bytes.Equal(h.Sum(nil), want[:]) {
				t.Error("the body came back different")
			}
		})
	}
	wg.Wait()
	e, _ := a.Recorder().Get(1)
	if len(e.Request.Body) != 1<<20 || e.Request.Size < 3<<20 || e.Request.Complete() {
		t.Errorf("recorded %d of %d bytes", len(e.Request.Body), e.Request.Size)
	}
}

func TestEventsArriveOneByOne(t *testing.T) {
	w := newWorld(t)
	next, gone := make(chan string), make(chan struct{})
	client, a := w.open("shop", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.(http.Flusher).Flush()
		for {
			select {
			case text := <-next:
				fmt.Fprintf(rw, "data: %s\n\n", text)
				rw.(http.Flusher).Flush()
			case <-r.Context().Done():
				close(gone)
				return
			}
		}
	}), nil)
	answer, err := client.Get("http://shop.tunnel.test/")
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(answer.Body)
	for _, text := range []string{"one", "two"} {
		next <- text
		if line, err := lines.ReadString('\n'); line != "data: "+text+"\n" || err != nil {
			t.Fatalf("got %q, %v", line, err)
		}
		lines.ReadString('\n')
	}
	// When the visitor leaves, the app must notice.
	answer.Body.Close()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("the app still works for a visitor who has left")
	}
	var e inspect.Exchange
	for range 500 {
		if e, _ = a.Recorder().Get(1); !e.Open {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.Kind != "events" || e.Open || e.Failed != "" {
		t.Errorf("recorded as %q, open %v, %q", e.Kind, e.Open, e.Failed)
	}
}

func TestUpgradedConnection(t *testing.T) {
	w := newWorld(t)
	_, a := w.open("shop", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		conn, buffered, err := http.NewResponseController(rw).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		io.Copy(conn, buffered)
	}), nil)
	conn, err := net.Dial("tcp", w.public)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(conn, "GET /chat HTTP/1.1\r\nHost: shop.tunnel.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	r := bufio.NewReader(conn)
	answer, err := http.ReadResponse(r, nil)
	if err != nil || answer.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("got %v, %v", answer, err)
	}
	for _, text := range []string{"ping", "pong"} {
		io.WriteString(conn, text)
		got := make([]byte, 4)
		if _, err := io.ReadFull(r, got); string(got) != text || err != nil {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	e, _ := a.Recorder().Get(1)
	if e.Kind != "websocket" || e.Status != 101 || !e.Open || e.Request.Size != 8 {
		t.Errorf("recorded %s, status %d, open %v, %d bytes in", e.Kind, e.Status, e.Open, e.Request.Size)
	}
}

func TestAppIsDown(t *testing.T) {
	w := newWorld(t)
	nobody := listen(t)
	target := &url.URL{Scheme: "http", Host: nobody.Addr().String()}
	nobody.Close()
	a := start(t, agent.Options{Key: w.key("laptop"), Name: "shop", Target: target})
	a.waitFor(t, agent.Online)
	answer, err := w.client().Get("http://shop.tunnel.test/")
	text := body(t, answer, err)
	if answer.StatusCode != 502 || answer.Header.Get("Ginnel-Error") != "app-down" || !strings.Contains(text, "Nothing is running at 127.0.0.1") {
		t.Errorf("got %d %v %q", answer.StatusCode, answer.Header, text)
	}
	if e, _ := a.Recorder().Get(1); e.Failed == "" || e.Status != 502 {
		t.Errorf("recorded %+v", e)
	}
}

// An answer that the app breaks off must not look complete to the visitor.
func TestAppBreaksOff(t *testing.T) {
	w := newWorld(t)
	client, _ := w.open("shop", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.WriteString(rw, "half of it")
		rw.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}), nil)
	answer, err := client.Get("http://shop.tunnel.test/")
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	if text, err := io.ReadAll(answer.Body); err == nil {
		t.Errorf("got %q and no error", text)
	}
}

func TestPassword(t *testing.T) {
	w := newWorld(t)
	seen := make(chan string, 1)
	client, a := w.open("shop", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
	}), func(o *agent.Options) { o.User, o.Password = "guest", "open sesame" })
	for _, password := range []string{"", "open", "open sesame"} {
		r, _ := http.NewRequest("GET", "http://shop.tunnel.test/", nil)
		if password != "" {
			r.SetBasicAuth("guest", password)
		}
		answer, err := client.Do(r)
		body(t, answer, err)
		if ok := answer.StatusCode == 200; ok != (password == "open sesame") {
			t.Errorf("password %q: %d", password, answer.StatusCode)
		}
	}
	if header := <-seen; header != "" {
		t.Errorf("the app saw the tunnel's password: %q", header)
	}
	if _, ok := a.Recorder().Get(2); ok {
		t.Error("requests without the password were recorded")
	}
}

func TestReplay(t *testing.T) {
	w := newWorld(t)
	var mu sync.Mutex
	fixed := false
	client, a := w.open("shop", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		text, _ := io.ReadAll(r.Body)
		if !fixed {
			rw.WriteHeader(500)
		}
		fmt.Fprintf(rw, "%s %s %s", r.Header.Get("X-Signature"), r.URL.Path, text)
	}), nil)
	r, _ := http.NewRequest("POST", "http://shop.tunnel.test/hook", strings.NewReader("order 7"))
	r.Header.Set("X-Signature", "s1")
	answer, err := client.Do(r)
	body(t, answer, err)
	mu.Lock()
	fixed = true
	mu.Unlock()

	finished := func(id int64) string {
		for range 500 {
			if e, _ := a.Recorder().Get(id); !e.Open {
				return fmt.Sprint(e.Status, " ", string(e.Answer.Body), " of ", e.ReplayOf, " ", e.Edited)
			}
			time.Sleep(10 * time.Millisecond)
		}
		return "never finished"
	}
	id, err := a.Recorder().Replay(t.Context(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := finished(id); got != "200 s1 /hook order 7 of 1 false" {
		t.Error(got)
	}
	id, err = a.Recorder().Replay(t.Context(), id, &inspect.Edit{Body: new("order 8")})
	if err != nil {
		t.Fatal(err)
	}
	if got := finished(id); got != "200 s1 /hook order 8 of 1 true" {
		t.Error(got)
	}
}

func TestNames(t *testing.T) {
	w := newWorld(t)
	app := http.NotFoundHandler()
	w.open("shop", app, nil)

	other := w.key("other")
	local := &url.URL{Scheme: "http", Host: "127.0.0.1:1"}
	a := start(t, agent.Options{Key: other, Name: "shop", Target: local})
	if err := <-a.result; err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("a name that is taken: %v", err)
	}
	a = start(t, agent.Options{Key: other, Name: "no good", Target: local})
	if err := <-a.result; err == nil {
		t.Error("a name with a space was accepted")
	}
	limited := w.key("limited", "blog")
	a = start(t, agent.Options{Key: limited, Name: "news", Target: local})
	if err := <-a.result; err == nil || !strings.Contains(err.Error(), "only blog") {
		t.Errorf("a name that the key may not use: %v", err)
	}
	a = start(t, agent.Options{Key: other, Target: local})
	if s := a.waitFor(t, agent.Online); s.Name == "" || s.URL != "http://"+s.Name+".tunnel.test" {
		t.Errorf("a made-up name: %+v", s)
	}

	for host, want := range map[string]string{
		"nobody.tunnel.test": "no-tunnel", "tunnel.test": "no-name", "a.b.tunnel.test": "no-tunnel",
		"example.com": "no-name", "SHOP.tunnel.test": "", "shop.tunnel.test.": "",
	} {
		r, _ := http.NewRequest("GET", "http://placeholder/", nil)
		r.Host = host
		answer, err := w.client().Do(r)
		body(t, answer, err)
		if got := answer.Header.Get("Ginnel-Error"); got != want {
			t.Errorf("%s: %q, want %q", host, got, want)
		}
	}
}

func TestRevokedKeyEndsTheTunnel(t *testing.T) {
	w := newWorld(t)
	_, a := w.open("shop", http.NotFoundHandler(), nil)
	if err := w.keys.Revoke("shop-key"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-a.result:
		if err == nil || !strings.Contains(err.Error(), "revoked") {
			t.Errorf("got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Error("the tunnel is still open")
	}
}

// The connection breaks while a visitor is on the way. The visitor waits, the
// agent comes back, and nobody sees an error.
func TestVisitorDoesNotNoticeALostConnection(t *testing.T) {
	w := newWorld(t)
	local := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { io.WriteString(rw, "here") }))
	defer local.Close()
	target, _ := url.Parse(local.URL)

	relay := newRelay(t, w.tunnel)
	key := w.key("laptop")
	key.Addr = relay.addr
	a := start(t, agent.Options{Key: key, Target: target})
	s := a.waitFor(t, agent.Online)
	relay.cut()
	a.waitFor(t, agent.Offline)
	answer, err := w.client().Get(s.URL)
	if text := body(t, answer, err); text != "here" {
		t.Errorf("got %d %q", answer.StatusCode, text)
	}
	if again := a.waitFor(t, agent.Online); again.Name != s.Name {
		t.Errorf("the name changed from %s to %s", s.Name, again.Name)
	}
}

// Stopping the agent lets the running request finish.
func TestAgentStopsPolitely(t *testing.T) {
	w := newWorld(t)
	arrived, finish := make(chan struct{}), make(chan struct{})
	client, a := w.open("shop", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-finish
		io.WriteString(rw, "done")
	}), nil)
	result := make(chan string, 1)
	go func() {
		answer, err := client.Get("http://shop.tunnel.test/")
		if err != nil {
			result <- err.Error()
			return
		}
		defer answer.Body.Close()
		text, _ := io.ReadAll(answer.Body)
		result <- string(text)
	}()
	<-arrived
	a.stop()
	time.Sleep(100 * time.Millisecond)
	close(finish)
	if got := <-result; got != "done" {
		t.Errorf("the visitor got %q", got)
	}
	if err := <-a.result; err != nil {
		t.Error(err)
	}
}

// relay is a cable that can be pulled.
type relay struct {
	addr string
	mu   sync.Mutex
	open []net.Conn
}

func newRelay(t *testing.T, to string) *relay {
	l := listen(t)
	r := &relay{addr: l.Addr().String()}
	t.Cleanup(func() { l.Close(); r.cut() })
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			if err != nil {
				in.Close()
				continue
			}
			r.mu.Lock()
			r.open = append(r.open, in, out)
			r.mu.Unlock()
			go func() { io.Copy(in, out); in.Close() }()
			go func() { io.Copy(out, in); out.Close() }()
		}
	}()
	return r
}

func (r *relay) cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.open {
		conn.Close()
	}
	r.open = nil
}

// Each benchmark runs once straight to the app and once through the tunnel.
func benchmark(b *testing.B, app http.HandlerFunc, run func(b *testing.B, client *http.Client, url string)) {
	b.Run("direct", func(b *testing.B) {
		local := httptest.NewServer(app)
		defer local.Close()
		run(b, &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 100, DisableCompression: true}}, local.URL)
	})
	b.Run("tunnel", func(b *testing.B) {
		w := newWorld(b)
		client, _ := w.open("shop", app, nil)
		client.Transport.(*http.Transport).MaxIdleConnsPerHost = 100
		run(b, client, "http://shop.tunnel.test/")
	})
}

func fetch(b *testing.B, client *http.Client, url string) {
	answer, err := client.Get(url)
	if err != nil {
		b.Error(err)
		return
	}
	defer answer.Body.Close()
	if _, err := io.Copy(io.Discard, answer.Body); err != nil {
		b.Error(err)
	}
}

func hello(rw http.ResponseWriter, _ *http.Request) { io.WriteString(rw, "hello") }

func BenchmarkOneRequestAtATime(b *testing.B) {
	benchmark(b, hello, func(b *testing.B, client *http.Client, url string) {
		for b.Loop() {
			fetch(b, client, url)
		}
	})
}

func BenchmarkManyRequestsAtOnce(b *testing.B) {
	benchmark(b, hello, func(b *testing.B, client *http.Client, url string) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				fetch(b, client, url)
			}
		})
	})
}

func BenchmarkDownload(b *testing.B) {
	file := make([]byte, 64<<20)
	benchmark(b, func(rw http.ResponseWriter, _ *http.Request) { rw.Write(file) }, func(b *testing.B, client *http.Client, url string) {
		b.SetBytes(int64(len(file)))
		for b.Loop() {
			fetch(b, client, url)
		}
	})
}
