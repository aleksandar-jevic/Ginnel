package console

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/example/ginnel/internal/inspect"
)

// maxText is how much of a body the page shows. The rest can be downloaded.
const maxText = 256 << 10

// bodyView is a body made readable.
type bodyView struct {
	// Form is "", "json", "form", "text", "picture" or "binary".
	Form     string `json:"form"`
	Type     string `json:"type"`
	Size     int64  `json:"size"`     // of the whole body, as it was sent
	Recorded int    `json:"recorded"` // how much of that was kept
	Text     string `json:"text,omitempty"`
	Raw      string `json:"raw,omitempty"` // of a form, how it was sent
	Cut      bool   `json:"cut,omitempty"` // Text is only the beginning
	Encoding string `json:"encoding,omitempty"`
	Unknown  bool   `json:"unknown,omitempty"` // the encoding can't be undone here
}

var pictures = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/avif": true}

func mediaType(h http.Header) string {
	t, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		return ""
	}
	return t
}

func view(m inspect.Message) bodyView {
	v := bodyView{Type: mediaType(m.Header), Size: m.Size, Recorded: len(m.Body), Encoding: m.Header.Get("Content-Encoding")}
	if len(m.Body) == 0 {
		return v
	}
	body, unknown := m.Decoded()
	if unknown != "" {
		v.Form, v.Unknown = "binary", true
		return v
	}
	if pictures[v.Type] {
		v.Form = "picture"
		return v
	}
	if !m.Complete() {
		body = trimBrokenRune(body)
	}
	if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		v.Form = "binary"
		return v
	}
	v.Form = "text"
	switch trimmed := bytes.TrimSpace(body); {
	case v.Type == "application/x-www-form-urlencoded":
		if text, ok := formText(string(body)); ok {
			v.Form, v.Raw, body = "form", string(body), []byte(text)
		}
	case len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid(trimmed):
		var pretty bytes.Buffer
		json.Indent(&pretty, trimmed, "", "  ")
		v.Form, body = "json", pretty.Bytes()
	}
	if len(body) > maxText {
		body, v.Cut = trimBrokenRune(body[:maxText]), true
	}
	v.Text = string(body)
	return v
}

// trimBrokenRune removes a character that a cut has left incomplete.
func trimBrokenRune(b []byte) []byte {
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if c := b[len(b)-i]; utf8.RuneStart(c) {
			if !utf8.FullRune(b[len(b)-i:]) {
				return b[:len(b)-i]
			}
			break
		}
	}
	return b
}

// formText writes the fields of a form one per line, in the order they came.
func formText(s string) (string, bool) {
	var b strings.Builder
	for pair := range strings.SplitSeq(s, "&") {
		name, value, _ := strings.Cut(pair, "=")
		name, err1 := url.QueryUnescape(name)
		value, err2 := url.QueryUnescape(value)
		if err1 != nil || err2 != nil {
			return "", false
		}
		b.WriteString(name + " = " + value + "\n")
	}
	return b.String(), true
}

func sorted(h http.Header) [][2]string {
	list := [][2]string{}
	for name, values := range h {
		for _, value := range values {
			list = append(list, [2]string{name, value})
		}
	}
	slices.SortStableFunc(list, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	return list
}
