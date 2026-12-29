package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/example/ginnel/internal/edge"
	"github.com/example/ginnel/internal/link"
)

const defaultURL = "http://localhost:7400"

func parsePublicURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" || strings.Trim(u.Path, "/") != "" {
		return nil, usageError(fmt.Sprintf("%q is not a public address; it should look like https://tunnel.example.com", s))
	}
	return u, nil
}

func runServer(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	public := fs.String("url", fromEnv("GINNEL_URL", defaultURL), "the public address; tunnels are at names in front of it")
	web := fs.String("http", ":7400", "listen here for visitors")
	tunnels := fs.String("tunnels", ":7401", "listen here for agents")
	data := fs.String("data", "ginnel-data", "folder for the server's identity and the keys")
	grace := fs.Duration("grace", 15*time.Second, "how long visitors wait for an agent that lost its connection")
	trust := fs.Bool("behind-proxy", false, "keep the X-Forwarded headers that a proxy in front has set")
	if _, err := parse(fs, args, "server [options]", 0); err != nil {
		return err
	}
	u, err := parsePublicURL(*public)
	if err != nil {
		return err
	}
	id, err := link.LoadIdentity(*data)
	if err != nil {
		return err
	}
	keys := edge.OpenKeys(*data)
	list, err := keys.List()
	if err != nil {
		return err
	}
	visitors, err := net.Listen("tcp", *web)
	if err != nil {
		return err
	}
	agents, err := net.Listen("tcp", *tunnels)
	if err != nil {
		visitors.Close()
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	log.Info("server ready", "url", u.String(), "http", visitors.Addr().String(), "tunnels", agents.Addr().String(), "keys", len(list))
	if len(list) == 0 {
		log.Info(`nobody can open a tunnel yet; make a key with "ginnel key add <name>"`)
	}
	server := edge.New(edge.Options{URL: u, Grace: *grace, TrustProxy: *trust, Identity: id, Keys: keys, Log: log})
	return server.Serve(ctx, visitors, agents)
}

func runKey(_ context.Context, args []string) error {
	const synopsis = "key add <name> | key list | key revoke <name>"
	if len(args) == 0 {
		return usageError("usage: ginnel " + synopsis)
	}
	fs := flag.NewFlagSet("key", flag.ContinueOnError)
	data := fs.String("data", "ginnel-data", "the data folder of the server")
	switch args[0] {
	case "add":
		only := fs.String("only", "", "tunnel names that the key may use, separated by commas (default any)")
		public := fs.String("url", fromEnv("GINNEL_URL", defaultURL), "the public address of the server")
		port := fs.String("port", "7401", "the port for agents")
		rest, err := parse(fs, args[1:], "key add <name> [options]", 1)
		if err != nil {
			return err
		}
		u, err := parsePublicURL(*public)
		if err != nil {
			return err
		}
		id, err := link.LoadIdentity(*data)
		if err != nil {
			return err
		}
		var names []string
		if *only != "" {
			names = strings.Split(*only, ",")
		}
		secret, err := edge.OpenKeys(*data).Add(rest[0], names)
		if err != nil {
			return err
		}
		key := link.Key{Owner: rest[0], Secret: secret, Addr: net.JoinHostPort(u.Hostname(), *port), Pin: id.Pin()}
		fmt.Fprintln(os.Stderr, "Run this on the computer with the app. The key is shown only now.")
		fmt.Printf("ginnel login %s\n", key)
		return nil
	case "list":
		if _, err := parse(fs, args[1:], "key list [options]", 0); err != nil {
			return err
		}
		list, err := edge.OpenKeys(*data).List()
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("There are no keys.")
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "NAME\tMADE ON\tTUNNELS")
		for _, a := range list {
			names := "any"
			if len(a.Names) > 0 {
				names = strings.Join(a.Names, ", ")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", a.Owner, a.Created.Format(time.DateOnly), names)
		}
		return w.Flush()
	case "revoke":
		rest, err := parse(fs, args[1:], "key revoke <name> [options]", 1)
		if err != nil {
			return err
		}
		if err := edge.OpenKeys(*data).Revoke(rest[0]); err != nil {
			return err
		}
		fmt.Println("Revoked. A running server closes the tunnels of this key within two seconds.")
		return nil
	}
	return usageError("usage: ginnel " + synopsis)
}
