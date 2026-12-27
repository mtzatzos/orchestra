package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResult(t *testing.T) {
	dir := t.TempDir()
	w := New("claude")
	if err := w.Prepare(dir, "Do the task."); err != nil {
		t.Fatal(err)
	}
	prompt, _ := os.ReadFile(filepath.Join(dir, promptFile))
	if !strings.HasPrefix(string(prompt), "Do the task.\n\n## How to finish") {
		t.Errorf("prompt:\n%s", prompt)
	}
	if r, err := w.Result(dir); r != nil || err != nil {
		t.Errorf("no file: %v %v", r, err)
	}
	for text, ok := range map[string]bool{
		`{"status":"success","summary":"x"}`: true, `{"status":"failed","summary":"x"}`: true,
		`{"status":"maybe"}`: false, `{"status":"succ`: false, ``: false,
	} {
		os.WriteFile(filepath.Join(dir, resultFile), []byte(text), 0o644)
		if r, err := w.Result(dir); (r != nil) != ok || (err == nil) != ok {
			t.Errorf("%s: %v %v", text, r, err)
		}
	}
	if err := w.Prepare(dir, "again"); err != nil {
		t.Fatal(err)
	}
	if r, err := w.Result(dir); r != nil || err != nil {
		t.Errorf("Prepare kept the old result: %v %v", r, err)
	}
}
