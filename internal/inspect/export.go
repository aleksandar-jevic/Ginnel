package inspect

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// skip lists headers that curl and net/http write themselves, or that only
// describe the way through the tunnel.
var skip = []string{
	"Accept-Encoding", "Connection", "Content-Length",
	"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
}

func (e Exchange) headers(yield func(name, value string) bool) {
	names := make([]string, 0, len(e.Request.Header))
	for name := range e.Request.Header {
		if !slices.Contains(skip, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		for _, value := range e.Request.Header[name] {
			if !yield(name, value) {
				return
			}
		}
	}
}

// Curl returns a command for a Unix shell that sends the request to base.
func (e Exchange) Curl(base string) string {
	var b strings.Builder
	b.WriteString("curl")
	implied := http.MethodGet
	if len(e.Request.Body) > 0 {
		implied = http.MethodPost
	}
	switch e.Method {
	case implied:
	case http.MethodHead:
		b.WriteString(" --head")
	default:
		b.WriteString(" -X " + shellQuote(e.Method))
	}
	b.WriteString(" " + shellQuote(base+e.Path))
	for name, value := range e.headers {
		header := name + ": " + value
		if value == "" {
			header = name + ";" // how curl wants an empty header
		}
		b.WriteString(" \\\n  -H " + shellQuote(header))
	}
	switch body := e.Request.Body; {
	case len(body) == 0:
	case !e.Request.Complete():
		b.WriteString(" \\\n  --data-binary @body.bin   # too large to be recorded completely")
	case !utf8.Valid(body) || strings.ContainsRune(string(body), 0):
		b.WriteString(" \\\n  --data-binary @body.bin   # not text: download the body from the console")
	default:
		b.WriteString(" \\\n  --data-raw " + shellQuote(string(body)))
	}
	return b.String()
}

// shellQuote puts s in single quotes unless it is harmless without them.
func shellQuote(s string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=,+@%", r)
	}
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !safe(r) }) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// GoTest returns a test function that sends the request to an http.Handler and
// expects the status that was recorded.
func (e Exchange) GoTest() string {
	var b strings.Builder
	body := "nil"
	if len(e.Request.Body) > 0 {
		body = "strings.NewReader(" + goQuote(e.Request.Body) + ")"
	}
	fmt.Fprintf(&b, "func Test%s(t *testing.T) {\n", testName(e))
	fmt.Fprintf(&b, "\tr := httptest.NewRequest(%q, %q, %s)\n", e.Method, e.Path, body)
	for name, value := range e.headers {
		fmt.Fprintf(&b, "\tr.Header.Add(%q, %q)\n", name, value)
	}
	status := e.Status
	if status == 0 {
		status = http.StatusOK
	}
	b.WriteString("\tw := httptest.NewRecorder()\n\n\thandler.ServeHTTP(w, r) // the handler of your app\n\n")
	fmt.Fprintf(&b, "\tif w.Code != %d {\n\t\tt.Errorf(\"got status %%d: %%s\", w.Code, w.Body)\n\t}\n}\n", status)
	return b.String()
}

// goQuote prefers a raw string, in which JSON stays readable.
func goQuote(p []byte) string {
	s := string(p)
	if utf8.Valid(p) && !strings.ContainsAny(s, "`\r\x00\ufeff") {
		return "`" + s + "`"
	}
	return strconv.Quote(s)
}

func testName(e Exchange) string {
	path, _, _ := strings.Cut(e.Path, "?")
	var b strings.Builder
	up := true
	for _, r := range strings.ToLower(e.Method) + "/" + path {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if !letter {
			up = true
			continue
		}
		if up {
			r = []rune(strings.ToUpper(string(r)))[0]
			up = false
		}
		b.WriteRune(r)
	}
	return b.String()
}
