package mailbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mtzatzos/orchestra/internal/domain"
)

func read(t *testing.T, dir, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestResult(t *testing.T) {
	dir := t.TempDir()
	if _, err := Prepare(dir, domain.Item{Prompt: "Do the task."}, ""); err != nil {
		t.Fatal(err)
	}
	if prompt := read(t, dir, promptFile); !strings.HasPrefix(prompt, "Do the task.\n\n## How to finish") || strings.Contains(prompt, `"questions"`) {
		t.Errorf("prompt:\n%s", prompt)
	}
	if r, err := Result(dir); r != nil || err != nil {
		t.Errorf("no file: %v %v", r, err)
	}
	for text, ok := range map[string]bool{
		`{"status":"success","summary":"x"}`: true, `{"status":"failed","summary":"x"}`: true,
		`{"status":"maybe"}`: false, `{"status":"succ`: false, ``: false,
	} {
		os.WriteFile(filepath.Join(dir, resultFile), []byte(text), 0o644)
		if r, err := Result(dir); (r != nil) != ok || (err == nil) != ok {
			t.Errorf("%s: %v %v", text, r, err)
		}
	}
	if _, err := Prepare(dir, domain.Item{Prompt: "again", Gate: domain.GateHuman}, "careful"); err != nil {
		t.Fatal(err)
	}
	if r, err := Result(dir); r != nil || err != nil {
		t.Errorf("Prepare kept the old result: %v %v", r, err)
	}
	if prompt := read(t, dir, promptFile); !strings.Contains(prompt, "## Note\n\ncareful") || !strings.Contains(prompt, `"questions"`) {
		t.Errorf("prompt:\n%s", prompt)
	}
}

func TestReview(t *testing.T) {
	dir := t.TempDir()
	if _, err := Prepare(dir, domain.Item{Prompt: "x"}, ""); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, resultFile), []byte(`{"status":"success","summary":"x"}`), 0o644)
	message, err := Review(dir, 2, []domain.Comment{
		{Path: "a.md", LineStart: 3, LineEnd: 4, Quote: "one\ntwo", Body: "Too short."}, {Body: "Add tests."}, {Quote: "Which seed?", Body: "42"}})
	if err != nil || !strings.Contains(message, ".orchestra/review-2.md") {
		t.Fatalf("%q %v", message, err)
	}
	text := read(t, dir, ".orchestra/review-2.md")
	for _, want := range []string{"File: a.md, lines 3 to 4:\n\n> one\n> two\n\nToo short.", "General comment.\n\nAdd tests.", "The answer to your question:\n\n> Which seed?\n\n42"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if r, err := Result(dir); r != nil || err != nil {
		t.Errorf("the old result stays: %v %v", r, err)
	}
}

func TestQuestionsOfAResult(t *testing.T) {
	dir := t.TempDir()
	write(dir, resultFile, `{"status":"success","summary":"x","questions":[{"question":"Which seed?","options":["42"]},{"question":" "},{"question":"Free?"}]}`)
	r, err := Result(dir)
	if err != nil || len(r.Questions) != 2 || r.Questions[0].Options[0] != "42" || r.Questions[1].Question != "Free?" {
		t.Errorf("%+v %v", r, err)
	}
}
