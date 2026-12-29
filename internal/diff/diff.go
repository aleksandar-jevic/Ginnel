// Package diff compares two texts line by line.
package diff

import (
	"slices"
	"strings"
)

// Op says to which of the two texts a line belongs.
type Op string

const (
	Same    Op = "same"
	Removed Op = "removed"
	Added   Op = "added"
)

// Line is one line of the comparison.
type Line struct {
	Op   Op     `json:"op"`
	Text string `json:"text"`
}

// maxEdits bounds the work for texts that have little in common.
const maxEdits = 1000

// Lines returns the shortest way from a to b. It is the greedy algorithm of
// Eugene W. Myers (1986). If the texts differ in more than maxEdits lines, the
// different part is shown as removed and added as a whole.
func Lines(a, b string) []Line {
	x, y := split(a), split(b)

	// Equal lines at both ends are the common case and need no search.
	start := 0
	for start < len(x) && start < len(y) && x[start] == y[start] {
		start++
	}
	end := 0
	for end < len(x)-start && end < len(y)-start && x[len(x)-1-end] == y[len(y)-1-end] {
		end++
	}
	lines := make([]Line, 0, max(len(x), len(y)))
	for _, text := range x[:start] {
		lines = append(lines, Line{Same, text})
	}
	lines = append(lines, middle(x[start:len(x)-end], y[start:len(y)-end])...)
	for _, text := range x[len(x)-end:] {
		lines = append(lines, Line{Same, text})
	}
	return lines
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

func middle(x, y []string) []Line {
	// far[k+offset] is how far one gets in x on diagonal k, which is where
	// i-j = k, with the number of edits so far. All steps are kept, to find the
	// way back.
	offset := min(len(x)+len(y), maxEdits) + 1
	far := make([]int, 2*offset+1)
	var steps [][]int
	for edits := 0; edits < offset; edits++ {
		steps = append(steps, slices.Clone(far[offset-edits:offset+edits+1]))
		for k := -edits; k <= edits; k += 2 {
			i := far[offset+k-1] + 1 // take a line from x
			if k == -edits || k != edits && far[offset+k-1] < far[offset+k+1] {
				i = far[offset+k+1] // take a line from y
			}
			for i < len(x) && i-k < len(y) && x[i] == y[i-k] {
				i++
			}
			far[offset+k] = i
			if i >= len(x) && i-k >= len(y) {
				return walkBack(x, y, steps)
			}
		}
	}
	lines := make([]Line, 0, len(x)+len(y))
	for _, text := range x {
		lines = append(lines, Line{Removed, text})
	}
	for _, text := range y {
		lines = append(lines, Line{Added, text})
	}
	return lines
}

// walkBack follows the steps from the end to the start. steps[n] holds the
// diagonals -n to n as they were before edit n.
func walkBack(x, y []string, steps [][]int) []Line {
	var lines []Line
	i, j := len(x), len(y)
	same := func() {
		i, j = i-1, j-1
		lines = append(lines, Line{Same, x[i]})
	}
	for edits := len(steps) - 1; edits > 0; edits-- {
		far := func(k int) int { return steps[edits][k+edits] }
		k := i - j
		from := k - 1
		if k == -edits || k != edits && far(k-1) < far(k+1) {
			from = k + 1
		}
		for i > far(from) && j > far(from)-from {
			same()
		}
		if from < k {
			i--
			lines = append(lines, Line{Removed, x[i]})
		} else {
			j--
			lines = append(lines, Line{Added, y[j]})
		}
	}
	for i > 0 {
		same()
	}
	slices.Reverse(lines)
	return lines
}
