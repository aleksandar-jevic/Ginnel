package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/example/ginnel/internal/agent"
	"github.com/example/ginnel/internal/demo"
	"github.com/example/ginnel/internal/edge"
	"github.com/example/ginnel/internal/link"
)

// runDemo puts everything into one process: the server, an agent, a shop and
// its visitors. They talk to each other through the same connections as they
// would on different computers.
func runDemo(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	port := fs.Int("port", 7400, "the port for visitors")
	at := fs.String("console", defaultConsole, "address of the console")
	quiet := fs.Bool("quiet", false, "no made-up visitors")
	if _, err := parse(fs, args, "demo [options]", 0); err != nil {
		return err
	}

	data, err := os.MkdirTemp("", "ginnel-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(data)
	id, err := link.LoadIdentity(data)
	if err != nil {
		return err
	}
	keys := edge.OpenKeys(data)
	secret, err := keys.Add("demo", nil)
	if err != nil {
		return err
	}

	visitors, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		return err
	}
	defer visitors.Close()
	agents, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer agents.Close()
	shop, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer shop.Close()
	page, err := listenConsole(*at)
	if err != nil {
		return err
	}
	defer page.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup

	server := edge.New(edge.Options{
		URL:   &url.URL{Scheme: "http", Host: fmt.Sprintf("localhost:%d", *port)},
		Grace: 15 * time.Second, Identity: id, Keys: keys,
	})
	wg.Go(func() { server.Serve(ctx, visitors, agents) })

	app := &http.Server{Handler: demo.NewShop().Handler(), ReadHeaderTimeout: 10 * time.Second}
	wg.Go(func() {
		if err := app.Serve(shop); !errors.Is(err, http.ErrServerClosed) {
			cancel()
		}
	})

	a := agent.New(agent.Options{
		Key:  link.Key{Owner: "demo", Secret: secret, Addr: agents.Addr().String(), Pin: id.Pin()},
		Name: "shop", Target: &url.URL{Scheme: "http", Host: shop.Addr().String()}, KeepHost: true,
	})
	stopConsole := serveConsole(page, a)
	fmt.Printf("Console   http://%s\n", page.Addr())
	if !*quiet {
		wg.Go(func() {
			demo.Traffic(ctx, fmt.Sprintf("http://shop.localhost:%d", *port), visitors.Addr().String())
		})
	}
	err = follow(ctx, a, os.Stdout)
	cancel()
	stopConsole()
	app.Close()
	wg.Wait()
	return err
}
