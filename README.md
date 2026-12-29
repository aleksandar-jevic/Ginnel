# Ginnel

Ginnel gives an app on your computer a public address, and shows you every request that arrives. It is for the moment when a payment service has to call your webhook, and your webhook runs on `localhost:3000`.

When a request fails, you fix the code and send the same request again from the console, without waiting for the sender. Ginnel then shows how the new answer differs from the old one.

(A *ginnel* is what people in northern England call a narrow passage between houses.)

![The console: a payment that failed with status 500, sent again after the fix, and the difference between the two answers](docs/console.jpg)

## Try it

```bash
go run ./cmd/ginnel demo
```

This starts everything in one process: the public server, an agent, and a make-believe spice shop with visitors.

1. Open the console at http://127.0.0.1:7402. Some payments fail with status 500. Choose one.
2. Open the shop at http://shop.localhost:7400, through the tunnel, and press *Ship the fix*.
3. Back in the console, press *Send again* and compare.

If your browser can't find `shop.localhost`, use Chrome, Edge or Firefox.

## Stack

- Go 1.26, standard library only. `golang.org/x/net` is used by one test
- Console: plain HTML, CSS and JavaScript modules, compiled into the program. No build step, no packages
- Tests: `testing/synctest` for everything about time, `nettest` for the connections, fuzzing, and whole requests over real sockets

## How it works

```
 visitor ──HTTP──▶ ginnel server ══ one TLS connection ══ ginnel http ──HTTP──▶ your app
                   (public machine)   (many streams)      (your computer)
                                                               │
                                                               ▼
                                                     console at 127.0.0.1:7402
```

The agent connects to the server, never the other way round, so it works behind a router without any settings.

**Streams.** [`internal/mux`](internal/mux) carries many streams over the one connection. A stream is a `net.Conn` and a session is a `net.Listener`, so the rest is ordinary Go: the server is an `httputil.ReverseProxy` that dials into the session, and the agent calls `http.Server.Serve(session)`. WebSockets, event streams and large uploads need no code of their own.

- Each stream has its own window of 256 kB. A visitor on a slow line holds up only their own download.
- Data of waiting streams is sent in turns of 16 kB, so a large download doesn't block small requests.
- The goroutine that reads never writes, so two busy sides can't wait for each other forever.
- If a visitor leaves, the stream closes, and the `context` of the request in your app is cancelled.

**Lost connections.** Both sides notice a dead connection within 20 seconds. The agent then connects again by itself. Meanwhile the server lets visitors wait up to 15 seconds, so a change from cable to Wi-Fi makes answers late but doesn't fail them. Requests that were on their way at that moment do fail, because nobody can know whether the app has seen them.

**Keys.** A key holds the server's address, a secret, and the fingerprint of the server's public key, as SSH does it. The agent sends the secret only after the server has proved that fingerprint. The server stores only a hash of the secret.

**Recording.** Requests are kept in the agent's memory, on your computer. The server passes them on and keeps nothing.

## Run it for real

On a machine that the internet can reach, with DNS for `tunnel.example.com` and `*.tunnel.example.com` pointing to it:

```bash
go build -o ginnel ./cmd/ginnel
./ginnel server --url https://tunnel.example.com --behind-proxy
./ginnel key add laptop --url https://tunnel.example.com
```

Visitors come in at port 7400 without encryption, so put a proxy with a wildcard certificate in front of it. The proxy has to keep the `Host` header and set `X-Forwarded-For` and `X-Forwarded-Proto` itself. Leave out `--behind-proxy` if there is no such proxy. Agents connect to port 7401, which has its own encryption and needs no certificate.

`key add` prints a `ginnel login` command. Run that on your computer once, and then:

```bash
ginnel http 3000 --name shop
```

| Command | |
|---|---|
| `ginnel http 3000` | A tunnel with a made-up name, like `quiet-heron-42` |
| `ginnel http 3000 --name shop` | A name of your choice |
| `ginnel http 3000 --auth guest:secret` | Visitors need a password. Or set `GINNEL_AUTH` |
| `ginnel http 3000 --keep-host` | The app sees the public host name instead of its own |
| `ginnel key add ci --only preview` | A key that may only use certain names |
| `ginnel key revoke laptop` | Ends the tunnels of this key within two seconds |

`ginnel http` takes the key from `GINNEL_KEY` if that is set.

## The console

- The last minute as lanes: each bar is a request, as long as it took. Overlapping requests lie above each other
- Search in addresses, headers and bodies, also in gzip-compressed ones
- Where the time went: connecting, sending, your app, receiving
- Send a request again, as it was or edited
- Copy it as a `curl` command, or as a Go test for `httptest` that expects the recorded status
- Values of headers like `Authorization` and `Cookie` stay hidden until you ask for them

The console has no login, so it listens only on your own computer. It refuses requests from other websites and from host names that aren't local. [`requests.http`](requests.http) shows its API.

## Speed

Measured with `go test ./internal/edge -run xxx -bench .` on a Core i7-14700 with Windows 11. Everything runs on this one computer, so these are the costs of Ginnel without any network.

| | Straight to the app | Through the tunnel |
|---|---:|---:|
| One request at a time | 0.1 ms | 0.5 ms |
| Many at once | 48,000 per second | 11,000 per second |
| Download | 1,500 MB/s | 290 MB/s |

Repeated runs vary by about a fifth.

## Tests

```bash
go test ./...
go test -race ./...                                  # needs a C compiler
go test ./internal/mux -run xxx -fuzz FuzzSession    # until you stop it
```

- `mux` passes [`nettest.TestConn`](https://pkg.go.dev/golang.org/x/net/nettest#TestConn), the Go project's own test for connections
- Timeouts, waiting and reconnecting are tested with a simulated clock, so they are exact and take no time
- The tests in [`internal/edge/tunnel_test.go`](internal/edge/tunnel_test.go) send requests through a real server and agent, and pull the cable between them

## Project layout

```
ginnel/
├── cmd/ginnel/       # the commands
├── internal/
│   ├── mux/          # many streams over one connection
│   ├── link/         # keys, TLS, the first messages
│   ├── edge/         # the public server
│   ├── agent/        # the tunnel's end on your computer
│   ├── inspect/      # recording, sending again, curl and Go export
│   ├── diff/         # comparing answers line by line
│   ├── console/      # the web page and its API
│   ├── notice/       # error pages of Ginnel itself
│   └── demo/         # the spice shop and its visitors
└── requests.http
```

## Limits

- HTTP only. There are no tunnels for databases or other protocols
- One server process. Its tunnels are not shared between machines
- The agent keeps the latest 1,000 requests, up to 128 MB, and the first megabyte of each body. They are gone when it stops
- A request with a longer body can't be sent again
- Messages in WebSockets are counted, not recorded
- Tunnels of one server share a parent domain, so a site in one tunnel can set cookies for the others. Give keys only to people you trust

## License

MIT. The fonts Archivo and IBM Plex Mono are under the SIL Open Font License, see [`internal/console/web`](internal/console/web).
