package console

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/example/ginnel/internal/agent"
	"github.com/example/ginnel/internal/inspect"
	"github.com/example/ginnel/internal/link"
)

// setup returns a console whose agent has a local app but no tunnel.
func setup(t *testing.T, app http.HandlerFunc) (*httptest.Server, *inspect.Recorder) {
	t.Helper()
	local := httptest.NewServer(app)
	t.Cleanup(local.Close)
	target, _ := url.Parse(local.URL)
	a := agent.New(agent.Options{Key: link.Key{Addr: "tunnel.test:7401"}, Target: target})
	page := httptest.NewServer(Handler(a))
	t.Cleanup(page.Close)
	return page, a.Recorder()
}

func visit(rec *inspect.Recorder, method, path, kind, body string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", kind)
	rec.ServeHTTP(httptest.NewRecorder(), r)
}

func getJSON(t *testing.T, address string, into any) int {
	t.Helper()
	answer, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	if err := json.NewDecoder(answer.Body).Decode(into); err != nil {
		t.Fatal(err)
	}
	return answer.StatusCode
}

func TestDetail(t *testing.T) {
	page, rec := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot)
		io.WriteString(w, `{"b":1,"a":[]}`)
	})
	visit(rec, "POST", "/pot?x=1", "application/x-www-form-urlencoded", "name=J%C3%BCrgen+K&empty=")
	var d detail
	if status := getJSON(t, page.URL+"/api/exchanges/1", &d); status != 200 {
		t.Fatal(status)
	}
	if d.Status != 418 || d.Text != "I'm a teapot" || d.Path != "/pot?x=1" || d.Open {
		t.Errorf("got %+v", d)
	}
	if b := d.Answer.Body; b.Form != "json" || b.Text != "{\n  \"b\": 1,\n  \"a\": []\n}" {
		t.Errorf("answer %+v", b)
	}
	if b := d.Request.Body; b.Form != "form" || b.Text != "name = Jürgen K\nempty = \n" || b.Raw != "name=J%C3%BCrgen+K&empty=" {
		t.Errorf("request %+v", b)
	}
	if !strings.HasPrefix(d.Curl, "curl 'http://127.0.0.1:") || !strings.Contains(d.GoTest, "TestPostPot") {
		t.Errorf("curl %s\ngo %s", d.Curl, d.GoTest)
	}
	if status := getJSON(t, page.URL+"/api/exchanges/99", &map[string]string{}); status != 404 {
		t.Errorf("an unknown request: %d", status)
	}
}

func TestReplayAndComparison(t *testing.T) {
	calls := 0
	page, rec := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			http.Error(w, "broken", 500)
			return
		}
		io.Copy(w, r.Body)
	})
	visit(rec, "POST", "/", "text/plain", "hello")
	answer, err := http.Post(page.URL+"/api/exchanges/1/replay", "application/json", strings.NewReader(`{"body":"hello again"}`))
	if err != nil {
		t.Fatal(err)
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusAccepted {
		t.Fatal(answer.StatusCode)
	}
	for range 500 {
		if e, _ := rec.Get(2); !e.Open {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	var c struct {
		Before, After struct{ ID, Status int }
		Lines         []struct{ Op, Text string }
	}
	getJSON(t, page.URL+"/api/exchanges/2/comparison", &c)
	if c.Before.Status != 500 || c.After.Status != 200 || len(c.Lines) != 2 || c.Lines[0].Text != "broken" || c.Lines[1].Text != "hello again" {
		t.Errorf("got %+v", c)
	}
	if status := getJSON(t, page.URL+"/api/exchanges/1/comparison", &map[string]string{}); status != 404 {
		t.Errorf("the first one has nothing to compare: %d", status)
	}
}

func TestLive(t *testing.T) {
	page, rec := setup(t, func(w http.ResponseWriter, r *http.Request) {})
	visit(rec, "GET", "/before", "", "")
	answer, err := http.Get(page.URL + "/api/live")
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	lines := bufio.NewScanner(answer.Body)
	next := func(event string) string {
		for lines.Scan() {
			if lines.Text() == "event: "+event {
				lines.Scan()
				return lines.Text()
			}
		}
		t.Fatalf("the stream ended before %q: %v", event, lines.Err())
		return ""
	}
	if data := next("start"); !strings.Contains(data, `"/before"`) || !strings.Contains(data, `"connecting"`) {
		t.Error(data)
	}
	visit(rec, "GET", "/after", "", "")
	if data := next("change"); !strings.Contains(data, `"/after"`) || !strings.Contains(data, `"open":true`) {
		t.Error(data)
	}
}

// The console shows private things, so other websites must not get at them.
func TestOtherSitesAreKeptOut(t *testing.T) {
	page, rec := setup(t, func(w http.ResponseWriter, r *http.Request) {})
	visit(rec, "GET", "/", "", "")
	address := strings.TrimPrefix(page.URL, "http://")
	_, port, _ := strings.Cut(address, ":")

	try := func(method, path, host string, header ...string) int {
		r, _ := http.NewRequest(method, page.URL+path, nil)
		r.Host = host
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		answer, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()
		return answer.StatusCode
	}
	// A site that lets its own name point at this computer.
	if got := try("GET", "/api/exchanges/1", "evil.example:"+port); got != http.StatusForbidden {
		t.Errorf("a foreign host name: %d", got)
	}
	if got := try("GET", "/api/exchanges/1", "localhost.evil.example"); got != http.StatusForbidden {
		t.Errorf("a host name that only looks local: %d", got)
	}
	// A site that sends requests to this computer.
	for _, header := range [][]string{{"Origin", "https://evil.example"}, {"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-site"}} {
		if got := try("POST", "/api/exchanges/1/replay", address, header...); got != http.StatusForbidden {
			t.Errorf("%v: %d", header, got)
		}
		if got := try("DELETE", "/api/exchanges", address, header...); got != http.StatusForbidden {
			t.Errorf("%v: %d", header, got)
		}
	}
	if got := try("DELETE", "/api/exchanges", "localhost:"+port, "Origin", "http://localhost:"+port); got != http.StatusNoContent {
		t.Errorf("the console itself: %d", got)
	}
}

// A recorded page must not run with the rights of the console.
func TestBodiesAreDownloads(t *testing.T) {
	page, rec := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", r.URL.Query().Get("type"))
		io.WriteString(w, "<script>alert(1)</script>")
	})
	for id, kind := range []string{"text/html", "image/svg+xml", "image/png"} {
		visit(rec, "GET", "/?type="+url.QueryEscape(kind), "", "")
		answer, err := http.Get(page.URL + "/api/exchanges/" + string(rune('1'+id)) + "/answer/body")
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()
		download := strings.HasPrefix(answer.Header.Get("Content-Disposition"), "attachment")
		if safe := kind == "image/png"; download == safe {
			t.Errorf("%s: %v", kind, answer.Header)
		}
		if answer.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s may be guessed to be something else", kind)
		}
	}
}

func TestTrimBrokenRune(t *testing.T) {
	for in, want := range map[string]string{"": "", "a": "a", "ä": "ä", "a\xc3": "a", "€\xe2\x82": "€", "\xff\xff": "\xff\xff"} {
		if got := string(trimBrokenRune([]byte(in))); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
