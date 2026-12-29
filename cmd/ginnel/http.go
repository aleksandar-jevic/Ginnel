package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/example/ginnel/internal/agent"
	"github.com/example/ginnel/internal/console"
	"github.com/example/ginnel/internal/inspect"
	"github.com/example/ginnel/internal/link"
)

const defaultConsole = "127.0.0.1:7402"

func runHTTP(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("http", flag.ContinueOnError)
	name := fs.String("name", "", "the wanted name of the tunnel (default one made up by the server)")
	at := fs.String("console", defaultConsole, `address of the console, or "off"`)
	keepHost := fs.Bool("keep-host", false, "pass on the public host name instead of the app's own address")
	auth := fs.String("auth", os.Getenv("GINNEL_AUTH"), "ask visitors for this user:password (or set GINNEL_AUTH)")
	rest, err := parse(fs, args, "http <port or address> [options]", 1)
	if err != nil {
		return err
	}
	target, err := parseTarget(rest[0])
	if err != nil {
		return err
	}
	key, err := loadKey()
	if err != nil {
		return err
	}
	opt := agent.Options{Key: key, Name: *name, Target: target, KeepHost: *keepHost}
	if *auth != "" {
		var ok bool
		if opt.User, opt.Password, ok = strings.Cut(*auth, ":"); !ok || opt.Password == "" {
			return usageError("--auth needs a user and a password, like guest:secret")
		}
	}
	a := agent.New(opt)
	if *at != "off" {
		l, err := listenConsole(*at)
		if err != nil {
			return err
		}
		defer serveConsole(l, a)()
		fmt.Printf("Console   http://%s\n", l.Addr())
	}
	return follow(ctx, a, os.Stdout)
}

// parseTarget accepts 3000, localhost:3000 and http://localhost:3000.
func parseTarget(s string) (*url.URL, error) {
	text := s
	if strings.Trim(text, "0123456789") == "" {
		text = "localhost:" + text
	}
	if !strings.Contains(text, "://") {
		text = "http://" + text
	}
	u, err := url.Parse(text)
	valid := err == nil && !strings.HasSuffix(u.Host, ":")
	if valid && u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		valid = err == nil && port > 0
	}
	if !valid || u.Hostname() == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, usageError(fmt.Sprintf("%q is not the address of an app; use a port like 3000 or an address like localhost:3000", s))
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// listenConsole opens the port of the console. If another agent has the usual
// port, one of the next ones will do.
func listenConsole(at string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(at)
	if err != nil {
		return nil, usageError(fmt.Sprintf("%q is not an address for the console, like %s", at, defaultConsole))
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, usageError("the console has no login, so it can only listen on 127.0.0.1")
	}
	l, err := net.Listen("tcp", at)
	if err != nil && at == defaultConsole {
		first, _ := strconv.Atoi(port)
		for next := first + 1; next < first+10 && err != nil; next++ {
			l, err = net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(next)))
		}
	}
	return l, err
}

func serveConsole(l net.Listener, a *agent.Agent) (stop func()) {
	web := &http.Server{Handler: console.Handler(a), ReadHeaderTimeout: 10 * time.Second}
	go web.Serve(l)
	return func() { web.Close() }
}

// follow runs the agent and writes down what happens, one line each.
func follow(ctx context.Context, a *agent.Agent, out io.Writer) error {
	watch, stop := context.WithCancel(context.Background())
	defer stop()
	_, changes := a.Recorder().Follow(watch)
	result := make(chan error, 1)
	go func() { result <- a.Run(ctx) }()

	var last agent.Status
	for {
		status, changed := a.Status()
		if status.State != last.State || status.Problem != last.Problem {
			switch status.State {
			case agent.Online:
				if last.URL == "" {
					fmt.Fprintf(out, "Tunnel    %s -> %s\n\n", status.URL, status.Target)
				} else {
					fmt.Fprintln(out, "Connected again.")
				}
			case agent.Connecting, agent.Offline:
				if status.Problem != "" {
					fmt.Fprintf(out, "No connection to %s, trying again: %s\n", status.Server, status.Problem)
				}
			}
			last = status
		}
		select {
		case err := <-result:
			return err
		case <-changed:
		case change, ok := <-changes:
			if !ok {
				_, changes = a.Recorder().Follow(watch)
				continue
			}
			if e := change.Exchange; e != nil && !e.Open {
				writeExchange(out, e)
			}
		}
	}
}

func writeExchange(out io.Writer, e *inspect.Summary) {
	took := fmt.Sprintf("%.0f ms", e.Took)
	switch {
	case e.Took < 1:
		took = "< 1 ms"
	case e.Took >= 1000:
		took = fmt.Sprintf("%.1f s", e.Took/1000)
	}
	note := ""
	if e.ReplayOf != 0 {
		note = "  (sent again)"
	}
	fmt.Fprintf(out, "%s  %d  %7s  %s %s%s\n", time.UnixMilli(e.Started).Format(time.TimeOnly), e.Status, took, e.Method, e.Path, note)
}

func keyPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "ginnel", "key"), nil
}

// loadKey takes the key from GINNEL_KEY or from where "ginnel login" put it.
func loadKey() (link.Key, error) {
	if text := os.Getenv("GINNEL_KEY"); text != "" {
		return link.ParseKey(text)
	}
	path, err := keyPath()
	if err != nil {
		return link.Key{}, err
	}
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return link.Key{}, errors.New(`no key yet; run "ginnel key add <name>" on the server and then the "ginnel login" command that it prints`)
	}
	if err != nil {
		return link.Key{}, err
	}
	return link.ParseKey(string(text))
}

func runLogin(_ context.Context, args []string) error {
	rest, err := parse(flag.NewFlagSet("login", flag.ContinueOnError), args, "login <key>", 1)
	if err != nil {
		return err
	}
	key, err := link.ParseKey(rest[0])
	if err != nil {
		return err
	}
	path, err := keyPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(key.String()+"\n"), 0o600); err != nil {
		return err
	}
	fmt.Printf("Saved the key %q for the server at %s.\n", key.Owner, key.Addr)
	return nil
}
