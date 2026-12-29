package inspect

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func record(rec *Recorder, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	rec.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

var echo = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) })

func TestLimits(t *testing.T) {
	rec := NewRecorder(echo, Limits{Exchanges: 5, Body: 100, Total: 600})
	for i := range 8 {
		record(rec, "POST", fmt.Sprint("/", i), "x")
	}
	list, _ := rec.Follow(t.Context())
	if len(list) != 5 || list[0].Path != "/3" {
		t.Errorf("kept %d, the first is %s", len(list), list[0].Path)
	}
	// 200 bytes each: three fit.
	for range 5 {
		if w := record(rec, "POST", "/big", strings.Repeat("y", 500)); w.Body.Len() != 500 {
			t.Error("recording shortened the real answer")
		}
	}
	list, _ = rec.Follow(t.Context())
	if len(list) != 3 || rec.held != 600 {
		t.Errorf("kept %d with %d bytes", len(list), rec.held)
	}
	e, _ := rec.Get(list[0].ID)
	if len(e.Answer.Body) != 100 || e.Answer.Size != 500 || e.Answer.Complete() {
		t.Errorf("recorded %d of %d", len(e.Answer.Body), e.Answer.Size)
	}
	if _, err := rec.Replay(t.Context(), e.ID, nil); !errors.Is(err, ErrIncomplete) {
		t.Errorf("replaying half a request: %v", err)
	}
	rec.Clear()
	if _, ok := rec.Get(e.ID); ok || rec.held != 0 {
		t.Error("something is left after Clear")
	}
}

func TestFollow(t *testing.T) {
	rec := NewRecorder(echo, Limits{})
	record(rec, "GET", "/before", "")
	ctx, cancel := context.WithCancel(t.Context())
	list, changes := rec.Follow(ctx)
	if len(list) != 1 {
		t.Fatalf("got %d", len(list))
	}
	record(rec, "GET", "/after", "")
	var last Change
	for last.Exchange == nil || last.Exchange.Open {
		last = <-changes
	}
	if last.Exchange.Path != "/after" || last.Exchange.Status != 200 {
		t.Errorf("got %+v", last.Exchange)
	}
	cancel()
	for range changes {
	}

	// Someone who doesn't listen must not hold up the requests.
	_, sleepy := rec.Follow(t.Context())
	for range 500 {
		record(rec, "GET", "/", "")
	}
	n := 0
	for range sleepy {
		n++
	}
	if n == 0 || n > 256 {
		t.Errorf("got %d changes before the end", n)
	}
}

func TestSearchLooksIntoCompressedBodies(t *testing.T) {
	rec := NewRecorder(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		io.WriteString(z, "Order "+r.URL.Path[1:]+" was paid")
		z.Close()
	}), Limits{})
	record(rec, "GET", "/41", "")
	record(rec, "GET", "/42", "a note")
	for text, want := range map[string]string{"order 42": "[2]", "PAID": "[1 2]", "get /41": "[1]", "A Note": "[2]", "nothing": "[]", "content-encoding: gzip": "[1 2]"} {
		if got := fmt.Sprint(rec.Search(text)); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

func TestDecodedStopsAtTheLimit(t *testing.T) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write(make([]byte, 3*maxDecoded))
	z.Close()
	m := Message{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: b.Bytes()}
	if body, unknown := m.Decoded(); len(body) != maxDecoded || unknown != "" {
		t.Errorf("got %d bytes, %q", len(body), unknown)
	}
	m.Header.Set("Content-Encoding", "br")
	if body, unknown := m.Decoded(); len(body) != b.Len() || unknown != "br" {
		t.Errorf("got %d bytes, %q", len(body), unknown)
	}
}

func TestReplayRefusesNonsense(t *testing.T) {
	rec := NewRecorder(echo, Limits{})
	record(rec, "GET", "/", "")
	for _, edit := range []*Edit{{Path: new("no-slash")}, {Method: new("NO GOOD")}, {Path: new("/%zz")}} {
		if _, err := rec.Replay(t.Context(), 1, edit); err == nil {
			t.Errorf("%+v was sent", edit)
		}
	}
	if _, err := rec.Replay(t.Context(), 99, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func exchange(method, path, body string, header http.Header) Exchange {
	return Exchange{Method: method, Path: path, Status: 201, Request: Message{Header: header, Body: []byte(body), Size: int64(len(body))}}
}

func TestCurl(t *testing.T) {
	const base = "http://localhost:3000"
	for _, c := range []struct {
		e    Exchange
		want string
	}{
		{exchange("GET", "/a?b=1&c=2", "", nil), `curl 'http://localhost:3000/a?b=1&c=2'`},
		{exchange("HEAD", "/", "", nil), `curl --head http://localhost:3000/`},
		{exchange("DELETE", "/7", "", nil), `curl -X DELETE http://localhost:3000/7`},
		{exchange("GET", "/", "q", nil), "curl -X GET http://localhost:3000/ \\\n  --data-raw q"},
		{
			exchange("POST", "/", "it's $HOME\n", http.Header{"Content-Length": {"11"}, "X-Empty": {""}, "Accept": {"*/*"}}),
			"curl http://localhost:3000/ \\\n  -H 'Accept: */*' \\\n  -H 'X-Empty;' \\\n  --data-raw 'it'\\''s $HOME\n'",
		},
	} {
		if got := c.e.Curl(base); got != c.want {
			t.Errorf("got\n%s\nwant\n%s", got, c.want)
		}
	}
}

func TestGoTestIsValidGo(t *testing.T) {
	for _, e := range []Exchange{
		exchange("GET", "/", "", nil),
		exchange("POST", "/webhooks/pay-ments?x=\"1\"", "{\"a\": \"`\"}", http.Header{"X-Odd": {"a\"b\\"}}),
		exchange("PUT", "/7", "\x00\xff", nil),
		exchange("PUT", "/ä", "line one\nline two", nil),
	} {
		code := e.GoTest()
		if _, err := parser.ParseFile(token.NewFileSet(), "", "package p\n"+code, 0); err != nil {
			t.Errorf("%v in\n%s", err, code)
		}
	}
	got := exchange("POST", "/webhooks/pay-ments?x=1", "", nil).GoTest()
	if !strings.HasPrefix(got, "func TestPostWebhooksPayMents(") || !strings.Contains(got, "w.Code != 201") {
		t.Error(got)
	}
}
