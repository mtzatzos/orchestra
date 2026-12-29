package review

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mtzatzos/orchestra/internal/domain"
)

func TestCompareRebuildsTheTwoVersions(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	text := func() []string {
		out := make([]string, random.Intn(12))
		for i := range out {
			out[i] = string(rune('a' + random.Intn(4)))
		}
		return out
	}
	for range 5000 {
		a, b := text(), text()
		var gotA, gotB []string
		for _, e := range compare(a, b) {
			if e.old > 0 {
				if gotA = append(gotA, e.text); e.old != len(gotA) {
					t.Fatalf("%v %v: old line %d is out of order", a, b, e.old)
				}
			}
			if e.new > 0 {
				if gotB = append(gotB, e.text); e.new != len(gotB) {
					t.Fatalf("%v %v: new line %d is out of order", a, b, e.new)
				}
			}
		}
		if strings.Join(gotA, "") != strings.Join(a, "") || strings.Join(gotB, "") != strings.Join(b, "") {
			t.Fatalf("%v %v: got %v %v", a, b, gotA, gotB)
		}
	}
}

func TestPatchCanBeApplied(t *testing.T) {
	var before, after strings.Builder
	for i := range 60 {
		fmt.Fprintf(&before, "line %d\n", i)
		switch i {
		case 0, 40:
		case 5, 12, 59:
			fmt.Fprintf(&after, "changed %d\nadded\n", i)
		default:
			fmt.Fprintf(&after, "line %d\n", i)
		}
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "f.txt"), []byte(before.String()), 0o644)
	cmd := exec.Command("git", "apply", "-")
	cmd.Dir, cmd.Stdin = dir, strings.NewReader(Patch("f.txt", before.String(), after.String()))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "f.txt")); string(got) != after.String() {
		t.Errorf("got\n%s", got)
	}
	if p := Patch("f", "same\n", "same\n"); p != "" {
		t.Errorf("patch of equal files: %q", p)
	}
}

func TestLargeFilesWithNothingInCommon(t *testing.T) {
	a, b := strings.Repeat("a\n", 20000), strings.Repeat("b\n", 20000)
	if n := strings.Count(Patch("f", a, b), "\n"); n != 40003 {
		t.Errorf("%d lines", n)
	}
}

func round(files map[string]string, patches map[string]string) (r Round) {
	for p, text := range files {
		r.Artifacts = append(r.Artifacts, domain.Artifact{Path: p, Content: &text})
	}
	for p, text := range patches {
		r.Changes = append(r.Changes, domain.FileChange{Path: p, Patch: &text})
	}
	return r
}

func TestQuoteAndProgress(t *testing.T) {
	const patch = "diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n@@ -3,3 +3,4 @@ func x\n one\n-two\n+2\n+3\n four\n"
	before := round(map[string]string{"a.md": "one\ntwo\nthree\nfour\n", "gone.md": "x\n"}, map[string]string{"x.go": patch})
	after := round(map[string]string{"a.md": "new\none\ntwo\n3\nfour\n"}, map[string]string{"x.go": strings.Replace(patch, "+3,4", "+13,4", 1)})
	for _, c := range []struct {
		path       string
		start, end int
		quote      string
		progress   string
	}{
		{"a.md", 1, 2, "one\ntwo", "unchanged"}, {"a.md", 2, 3, "two\nthree", "addressed"}, {"a.md", 4, 4, "four", "unchanged"},
		{"a.md", 0, 0, "", "addressed"}, {"gone.md", 1, 1, "x", "outdated"}, {"x.go", 4, 5, "2\n3", "unchanged"}, {"", 0, 0, "", ""},
	} {
		quote, err := before.Quote(c.path, c.start, c.end)
		if err != nil || quote != c.quote {
			t.Errorf("%+v: quote %q %v", c, quote, err)
		}
		comment := domain.Comment{Path: c.path, LineStart: c.start, LineEnd: c.end, Quote: quote}
		if got := Progress(comment, before, after); got != c.progress {
			t.Errorf("%+v: progress %q", c, got)
		}
	}
	for _, c := range []struct {
		path       string
		start, end int
	}{{"nope", 1, 1}, {"a.md", 5, 5}, {"a.md", 3, 2}, {"a.md", 0, 2}, {"x.go", 9, 9}, {"", 1, 1}} {
		if _, err := before.Quote(c.path, c.start, c.end); domain.CodeOf(err) != domain.Invalid {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
