package inspect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// replayTimeout ends repeated requests that would go on for ever, like event
// streams.
const replayTimeout = time.Minute

var (
	ErrNotFound   = errors.New("this request is no longer in the list")
	ErrIncomplete = errors.New("the body was too large to be recorded completely, so the request can't be repeated")
	ErrWebSocket  = errors.New("a WebSocket can't be repeated")
)

// Edit changes a request before it is sent again. Nil fields stay as they were.
type Edit struct {
	Method *string     `json:"method"`
	Path   *string     `json:"path"`
	Header http.Header `json:"header"`
	Body   *string     `json:"body"`
}

// Replay sends a recorded request to the app again. It goes from here straight
// to the app and is recorded like any other. Replay returns the ID of the new
// exchange without waiting for the answer.
func (rec *Recorder) Replay(ctx context.Context, id int64, edit *Edit) (int64, error) {
	original, ok := rec.Get(id)
	switch {
	case !ok:
		return 0, ErrNotFound
	case original.Kind == WebSocket:
		return 0, ErrWebSocket
	case !original.Request.Complete() && (edit == nil || edit.Body == nil):
		return 0, ErrIncomplete
	}
	r, err := original.request(edit)
	if err != nil {
		return 0, err
	}
	// Comparisons and further replays always refer to the request that really
	// came in from outside.
	origin := original.ID
	if original.ReplayOf != 0 {
		origin = original.ReplayOf
	}
	e := rec.begin(r, origin, edit != nil || original.Edited)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, replayTimeout)
		defer cancel()
		defer func() {
			// The proxy panics with this value to tell net/http that an answer
			// broke off. There is no net/http above this one.
			if p := recover(); p != nil && p != http.ErrAbortHandler {
				panic(p)
			}
		}()
		rec.serve(e, &nowhere{header: make(http.Header)}, r.WithContext(ctx))
	}()
	return e.ID, nil
}

// request builds the request again, with the changes.
func (e *Exchange) request(edit *Edit) (*http.Request, error) {
	if edit == nil {
		edit = &Edit{}
	}
	method, path, header, body := e.Method, e.Path, e.Request.Header, e.Request.Body
	if edit.Method != nil {
		method = *edit.Method
	}
	if edit.Path != nil {
		path = *edit.Path
	}
	if edit.Header != nil {
		header = edit.Header
	}
	if edit.Body != nil {
		body = []byte(*edit.Body)
	}
	if path == "" || path[0] != '/' {
		return nil, errors.New("the path has to start with a slash")
	}
	r, err := http.NewRequest(method, "http://"+e.Host+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("this can't be sent: %w", err)
	}
	r.Host = e.Host
	r.Header = make(http.Header, len(header))
	for name, values := range header {
		for _, value := range values {
			r.Header.Add(name, value)
		}
	}
	if r.Header.Get("Content-Length") != "" {
		r.Header.Set("Content-Length", fmt.Sprint(len(body)))
	}
	return r, nil
}

// nowhere is where the answers to repeated requests go. The recorder has seen
// them by then.
type nowhere struct{ header http.Header }

func (n *nowhere) Header() http.Header         { return n.header }
func (n *nowhere) Write(p []byte) (int, error) { return len(p), nil }
func (n *nowhere) WriteHeader(int)             {}
func (n *nowhere) Flush()                      {}
