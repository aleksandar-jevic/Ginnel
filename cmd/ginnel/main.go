// Ginnel opens a tunnel from a public address to an app on this computer, and
// shows what comes through.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
)

const usage = `Ginnel opens a tunnel from a public address to an app on this computer, and
shows what comes through.

  ginnel demo                   try it: server, agent and a make-believe shop
  ginnel http 3000              open a tunnel to localhost:3000
  ginnel login <key>            remember the key that "ginnel http" uses

On the public machine:

  ginnel server                 run the server
  ginnel key add <name>         make a key for an agent
  ginnel key list
  ginnel key revoke <name>

Each command explains its options with -h.
`

type command func(ctx context.Context, args []string) error

var commands = map[string]command{
	"demo":    runDemo,
	"http":    runHTTP,
	"login":   runLogin,
	"server":  runServer,
	"key":     runKey,
	"version": runVersion,
}

// usageError is a mistake on the command line.
type usageError string

func (e usageError) Error() string { return string(e) }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first Ctrl+C the programs finish what they are doing. A second
	// one ends them at once.
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:]))
}

func run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
		return 0
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "ginnel: there is no command %q\n\n%s", args[0], usage)
		return 2
	}
	err := cmd(ctx, args[1:])
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	}
	fmt.Fprintln(os.Stderr, "ginnel:", err)
	if _, ok := errors.AsType[usageError](err); ok {
		return 2
	}
	return 1
}

// parse reads options and arguments in any order, so that both
// "http 3000 --name shop" and "http --name shop 3000" work.
func parse(fs *flag.FlagSet, args []string, synopsis string, want int) ([]string, error) {
	fs.Init(fs.Name(), flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Printf("usage: ginnel %s\n", synopsis)
				fs.SetOutput(os.Stdout)
				fs.PrintDefaults()
				return nil, err
			}
			return nil, usageError(err.Error())
		}
		if fs.NArg() == 0 {
			break
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(rest) != want {
		return nil, usageError("usage: ginnel " + synopsis)
	}
	return rest, nil
}

func runVersion(context.Context, []string) error {
	version := "development"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		version = strings.TrimPrefix(info.Main.Version, "v")
	}
	fmt.Println("ginnel", version)
	return nil
}

// fromEnv returns the value of an environment variable, or other if it is not
// set.
func fromEnv(name, other string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return other
}
