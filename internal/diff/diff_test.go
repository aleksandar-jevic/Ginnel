package diff

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func TestLines(t *testing.T) {
	a := "{\n  \"status\": \"error\",\n  \"order\": 7\n}\n"
	b := "{\n  \"status\": \"paid\",\n  \"order\": 7,\n  \"total\": 12\n}\n"
	want := `  {
-   "status": "error",
-   "order": 7
+   "status": "paid",
+   "order": 7,
+   "total": 12
  }
`
	if got := render(Lines(a, b)); got != want {
		t.Errorf("got\n%s", got)
	}
}

func TestLinesEdges(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{"", "", ""},
		{"a", "a", "  a\n"},
		{"a", "a\n", "  a\n"},
		{"", "a\nb", "+ a\n+ b\n"},
		{"a\nb", "", "- a\n- b\n"},
		{"a\n\nb", "a\nb", "  a\n- \n  b\n"},
	} {
		if got := render(Lines(c.a, c.b)); got != c.want {
			t.Errorf("Lines(%q, %q):\n%s", c.a, c.b, got)
		}
	}
}

// For random texts, the result must contain both texts and must be as short as
// the one that the slow textbook method finds.
func TestLinesAreRightAndShortest(t *testing.T) {
	rnd := rand.New(rand.NewPCG(7, 7))
	text := func() string {
		lines := make([]string, rnd.IntN(12))
		for i := range lines {
			lines[i] = string(rune('a' + rnd.IntN(4)))
		}
		return strings.Join(lines, "\n")
	}
	for range 20_000 {
		a, b := text(), text()
		var gotA, gotB []string
		edits := 0
		for _, line := range Lines(a, b) {
			if line.Op != Added {
				gotA = append(gotA, line.Text)
			}
			if line.Op != Removed {
				gotB = append(gotB, line.Text)
			}
			if line.Op != Same {
				edits++
			}
		}
		if strings.Join(gotA, "\n") != a || strings.Join(gotB, "\n") != b {
			t.Fatalf("Lines(%q, %q) lost something:\n%s", a, b, render(Lines(a, b)))
		}
		if want := shortest(split(a), split(b)); edits != want {
			t.Fatalf("Lines(%q, %q) has %d edits, %d are enough", a, b, edits, want)
		}
	}
}

func TestLinesGivesUpInTime(t *testing.T) {
	a := strings.Repeat("a\n", 20_000)
	b := strings.Repeat("b\n", 20_000)
	if got := Lines(a, b); len(got) != 40_000 {
		t.Errorf("got %d lines", len(got))
	}
}

func shortest(a, b []string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range a {
		diagonal := row[0]
		row[0] = i + 1
		for j := range b {
			best := min(row[j], row[j+1]) + 1
			if a[i] == b[j] {
				best = diagonal
			}
			diagonal, row[j+1] = row[j+1], best
		}
	}
	return row[len(b)]
}

func render(lines []Line) string {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(map[Op]string{Same: "  ", Removed: "- ", Added: "+ "}[line.Op] + line.Text + "\n")
	}
	return b.String()
}
