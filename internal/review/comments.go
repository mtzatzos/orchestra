package review

import (
	"fmt"
	"strings"

	"github.com/mtzatzos/orchestra/internal/domain"
)

// Round is what the user sees of one round.
type Round struct {
	Artifacts []domain.Artifact // with content
	Changes   []domain.FileChange
}

// lines gives the text of a file by line number. For a file that is only in the
// code change, these are the lines of the patch.
func (r Round) lines(path string) (lines map[int]string, isArtifact, found bool) {
	for _, a := range r.Artifacts {
		if a.Path == path {
			lines = map[int]string{}
			if a.Content != nil {
				for i, text := range splitLines(*a.Content) {
					lines[i+1] = text
				}
			}
			return lines, true, true
		}
	}
	for _, c := range r.Changes {
		if c.Path == path {
			lines = map[int]string{}
			if c.Patch != nil {
				lines = newLines(*c.Patch)
			}
			return lines, false, true
		}
	}
	return nil, false, false
}

// newLines reads the lines of the new version from a patch.
func newLines(patch string) map[int]string {
	out, next := map[int]string{}, 0
	for _, line := range splitLines(patch) {
		if strings.HasPrefix(line, "@@ ") {
			var start int
			if _, after, ok := strings.Cut(line, " +"); ok {
				fmt.Sscanf(after, "%d", &start)
			}
			next = start
			continue
		}
		if next > 0 && line != "" && (line[0] == '+' || line[0] == ' ') {
			out[next] = line[1:]
			next++
		}
	}
	return out
}

// Quote checks the place of a new comment and gives the text of its lines.
func (r Round) Quote(path string, start, end int) (string, error) {
	if path == "" {
		if start != 0 || end != 0 {
			return "", domain.Errorf(domain.Invalid, "a comment on lines must have a path")
		}
		return "", nil
	}
	lines, _, found := r.lines(path)
	if !found {
		return "", domain.Errorf(domain.Invalid, "%s is not in this round", path)
	}
	if start == 0 && end == 0 {
		return "", nil
	}
	if start < 1 || end < start {
		return "", domain.Errorf(domain.Invalid, "lines %d to %d are not a range", start, end)
	}
	var quote []string
	for i := start; i <= end; i++ {
		text, ok := lines[i]
		if !ok {
			return "", domain.Errorf(domain.Invalid, "%s has no line %d in this round", path, i)
		}
		quote = append(quote, text)
	}
	return strings.Join(quote, "\n"), nil
}

// Progress tells what happened to the lines of a comment between its own round
// and a later one: "addressed" (they changed), "unchanged", or "outdated" (the
// file is gone). It is empty for a general comment.
func Progress(c domain.Comment, before, after Round) string {
	if c.Path == "" {
		return ""
	}
	oldLines, _, _ := before.lines(c.Path)
	newer, isArtifact, found := after.lines(c.Path)
	switch {
	case !found:
		return "outdated"
	case c.LineStart == 0:
		if fmt.Sprint(oldLines) == fmt.Sprint(newer) { // maps print in key order
			return "unchanged"
		}
	case isArtifact:
		if keeps(oldLines, newer, c.LineStart, c.LineEnd) {
			return "unchanged"
		}
	case contains(newer, c.Quote):
		return "unchanged"
	}
	return "addressed"
}

// keeps reports whether the lines from start to end are still together.
func keeps(before, after map[int]string, start, end int) bool {
	next := 0
	for _, e := range compare(ordered(before), ordered(after)) {
		if e.old != 0 && e.new == 0 && e.old >= start && e.old <= end {
			return false
		}
		if e.old >= start && e.old <= end && e.new != 0 {
			if next != 0 && e.new != next {
				return false // a line was added between them
			}
			next = e.new + 1
		}
	}
	return next != 0
}

func ordered(lines map[int]string) []string {
	out := make([]string, len(lines))
	for i, text := range lines {
		out[i-1] = text
	}
	return out
}

// contains reports whether the quoted lines are together in the new version.
func contains(lines map[int]string, quote string) bool {
	want := strings.Split(quote, "\n")
	for start := range lines {
		same := true
		for i, text := range want {
			if got, ok := lines[start+i]; !ok || got != text {
				same = false
				break
			}
		}
		if same {
			return true
		}
	}
	return false
}

// SameRound reports whether two rounds have the same files.
func SameRound(a, b Round) bool {
	if len(a.Artifacts) != len(b.Artifacts) || len(a.Changes) != len(b.Changes) {
		return false
	}
	known := map[string]string{}
	for _, x := range a.Artifacts {
		known["artifact "+x.Path] = x.SHA256
	}
	for _, x := range a.Changes {
		known["change "+x.Path] = x.Status + patchOf(x)
	}
	for _, x := range b.Artifacts {
		if sum, ok := known["artifact "+x.Path]; !ok || sum != x.SHA256 {
			return false
		}
	}
	for _, x := range b.Changes {
		if text, ok := known["change "+x.Path]; !ok || text != x.Status+patchOf(x) {
			return false
		}
	}
	return true
}

func patchOf(c domain.FileChange) string {
	if c.Patch == nil {
		return " no patch"
	}
	return *c.Patch
}
