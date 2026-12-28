// Package review compares the rounds of a step: the difference between two
// versions of a file, and what happened to the lines that a comment is about.
package review

import (
	"fmt"
	"slices"
	"strings"
)

// maxEdits limits the work for two files that have little in common. Above it,
// everything between the common start and the common end counts as replaced.
const maxEdits = 2000

// edit is one line of a comparison. A line number is 0 when the line is not in
// that version.
type edit struct {
	old, new int
	text     string
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// compare gives all the lines of the two versions in order.
func compare(before, after []string) []edit {
	start := 0
	for start < len(before) && start < len(after) && before[start] == after[start] {
		start++
	}
	end := 0
	for end < len(before)-start && end < len(after)-start && before[len(before)-1-end] == after[len(after)-1-end] {
		end++
	}
	out := make([]edit, 0, len(after)+16)
	for i := range start {
		out = append(out, edit{i + 1, i + 1, before[i]})
	}
	for _, e := range myers(before[start:len(before)-end], after[start:len(after)-end]) {
		if e.old > 0 {
			e.old += start
		}
		if e.new > 0 {
			e.new += start
		}
		out = append(out, e)
	}
	for i := end; i > 0; i-- {
		out = append(out, edit{len(before) - i + 1, len(after) - i + 1, before[len(before)-i]})
	}
	return out
}

// myers finds a shortest list of edits (Myers, "An O(ND) Difference Algorithm").
func myers(a, b []string) []edit {
	limit := min(len(a)+len(b), maxEdits)
	v := make([]int, 2*limit+3) // v[limit+1+k] is the furthest x on the diagonal k
	at := func(k int) int { return limit + 1 + k }
	var trace [][]int
	for d := 0; d <= limit; d++ {
		trace = append(trace, slices.Clone(v[at(-d-1):at(d+1)+1]))
		for k := -d; k <= d; k += 2 {
			x := v[at(k-1)] + 1
			if k == -d || (k != d && v[at(k-1)] < v[at(k+1)]) {
				x = v[at(k+1)]
			}
			for x < len(a) && x-k < len(b) && a[x] == b[x-k] {
				x++
			}
			v[at(k)] = x
			if x >= len(a) && x-k >= len(b) {
				return backtrack(a, b, trace)
			}
		}
	}
	var out []edit
	for i, text := range a {
		out = append(out, edit{old: i + 1, text: text})
	}
	for i, text := range b {
		out = append(out, edit{new: i + 1, text: text})
	}
	return out
}

// backtrack follows the stored steps from the end to the start. trace[d] has
// the diagonals -d-1 to d+1 before the step d.
func backtrack(a, b []string, trace [][]int) (out []edit) {
	x, y := len(a), len(b)
	for d := len(trace) - 1; d >= 0; d-- {
		before := func(k int) int { return trace[d][k+d+1] }
		k := x - y
		from := k - 1
		if k == -d || (k != d && before(k-1) < before(k+1)) {
			from = k + 1
		}
		prevX := before(from)
		prevY := prevX - from
		if d == 0 {
			prevX, prevY = 0, 0
		}
		for x > prevX && y > prevY {
			out = append(out, edit{x, y, a[x-1]})
			x, y = x-1, y-1
		}
		if d > 0 {
			if x == prevX {
				out = append(out, edit{new: y, text: b[y-1]})
			} else {
				out = append(out, edit{old: x, text: a[x-1]})
			}
			x, y = prevX, prevY
		}
	}
	slices.Reverse(out)
	return out
}

// Patch gives a unified diff of two versions of a file. It is empty when they
// are equal.
func Patch(path, before, after string) string {
	const context = 3
	edits := compare(splitLines(before), splitLines(after))
	changed := func(e edit) bool { return e.old == 0 || e.new == 0 }
	var b strings.Builder
	for i := 0; i < len(edits); {
		if !changed(edits[i]) {
			i++
			continue
		}
		from, to := max(i-context, 0), i
		for j := i; j < len(edits) && j <= to+2*context; j++ {
			if changed(edits[j]) {
				to = j
			}
		}
		to = min(to+context+1, len(edits))
		if b.Len() == 0 {
			fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", path, path)
		}
		writeHunk(&b, edits, from, to)
		i = to
	}
	return b.String()
}

func writeHunk(b *strings.Builder, edits []edit, from, to int) {
	oldStart, newStart, oldCount, newCount := 0, 0, 0, 0
	var lines strings.Builder
	for _, e := range edits[from:to] {
		sign := " "
		if e.old > 0 {
			oldCount++
			if oldStart == 0 {
				oldStart = e.old
			}
		} else {
			sign = "+"
		}
		if e.new > 0 {
			newCount++
			if newStart == 0 {
				newStart = e.new
			}
		} else {
			sign = "-"
		}
		lines.WriteString(sign + e.text + "\n")
	}
	fmt.Fprintf(b, "@@ -%d,%d +%d,%d @@\n%s", oldStart, oldCount, newStart, newCount, lines.String())
}
