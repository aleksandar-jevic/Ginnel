package main

import (
	"errors"
	"flag"
	"net"
	"slices"
	"testing"
)

func TestOptionsAndArgumentsInAnyOrder(t *testing.T) {
	for _, args := range [][]string{
		{"3000", "--name", "shop"}, {"--name", "shop", "3000"}, {"-name=shop", "3000"},
	} {
		fs := flag.NewFlagSet("http", flag.ContinueOnError)
		name := fs.String("name", "", "")
		rest, err := parse(fs, args, "http <port>", 1)
		if err != nil || *name != "shop" || !slices.Equal(rest, []string{"3000"}) {
			t.Errorf("%v: %q, %v, %v", args, *name, rest, err)
		}
	}
	for _, args := range [][]string{{}, {"1", "2"}, {"1", "--nope"}} {
		_, err := parse(flag.NewFlagSet("http", flag.ContinueOnError), args, "http <port>", 1)
		if _, ok := errors.AsType[usageError](err); !ok {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestTarget(t *testing.T) {
	for in, want := range map[string]string{
		"3000": "http://localhost:3000", "localhost:3000": "http://localhost:3000", "192.168.1.5:80": "http://192.168.1.5:80",
		"https://localhost:8443/": "https://localhost:8443", "[::1]:80": "http://[::1]:80",
		"": "", "ftp://x": "", "99999999": "", "0": "", "x:70000": "", "http://": "",
	} {
		got, err := parseTarget(in)
		if want == "" {
			if err == nil {
				t.Errorf("%q was accepted as %s", in, got)
			}
		} else if err != nil || got.String() != want {
			t.Errorf("%q: %v, %v", in, got, err)
		}
	}
}

func TestConsoleStaysOnThisComputer(t *testing.T) {
	for _, at := range []string{"0.0.0.0:7402", ":7402", "192.168.1.5:7402", "example.com:7402", "nonsense"} {
		if l, err := listenConsole(at); err == nil {
			l.Close()
			t.Errorf("%s was accepted", at)
		}
	}
	l, err := listenConsole("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if !l.Addr().(*net.TCPAddr).IP.IsLoopback() {
		t.Error(l.Addr())
	}
}
