// Package mailbox is the exchange of files between orc and the agents, in the
// directory .orchestra of a worktree. Git does not see these files.
package mailbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
)

const (
	dirName    = ".orchestra"
	resultFile = dirName + "/result.json"
	promptFile = dirName + "/prompt.md"
)

// Exclude is the content for the git exclude file. The workflows of a project
// stay visible, thus they can be committed. Replaced is the pattern of the
// first version of orc.
var (
	Exclude  = []string{"/" + dirName + "/*", "!/" + dirName + "/workflows/"}
	Replaced = "/" + dirName + "/"
)

// Writable lists the files that the agent of a step can write without a permission.
var Writable = []string{"/" + resultFile, "/" + dirName + "/answers/**"}

// Decidable lists the files that the conductor can write.
var Decidable = []string{"/" + dirName + "/conductor/**"}

const footer = `

## How to finish

- Work only inside this directory. Commit your work to the current branch. Do not push.
- If you need a decision or information from a human, ask and stop.
- When the task is complete, or you are certain it cannot be completed, write
  .orchestra/result.json with the Write tool, in this shape, and then stop:
  {"status": "success" | "failed", "summary": "<what you did or why it failed>"}
`

// Prepare writes the prompt of a step and removes the result of an earlier
// agent. It returns the first message for the agent. note can be empty.
func Prepare(dir, prompt, note string) (message string, err error) {
	if err := clearResult(dir); err != nil {
		return "", err
	}
	if note != "" {
		prompt += "\n\n## Note\n\n" + note
	}
	return "Read " + promptFile + " and carry out the task described there.", write(dir, promptFile, prompt+footer)
}

func clearResult(dir string) error {
	if err := os.Remove(filepath.Join(dir, resultFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Result reads what the agent reported. It returns nil without an error if
// there is no report, and an error if the report cannot be used.
func Result(dir string) (*domain.Result, error) {
	var r domain.Result
	if found, err := readJSON(dir, resultFile, &r); !found || err != nil {
		return nil, err
	}
	if r.Status != "success" && r.Status != "failed" {
		return nil, fmt.Errorf("%s has an unknown status %q", resultFile, r.Status)
	}
	return &r, nil
}

// Review writes the comments on a round and removes the result of that round.
// It returns the message for the agent.
func Review(dir string, round int, comments []domain.Comment) (message string, err error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# Review of round %d\n\nAddress every comment.\n", round)
	for i, c := range comments {
		fmt.Fprintf(&b, "\n## Comment %d\n\n", i+1)
		switch {
		case c.Path == "":
			b.WriteString("General comment.\n\n")
		case c.LineStart == 0:
			fmt.Fprintf(&b, "File: %s\n\n", c.Path)
		default:
			fmt.Fprintf(&b, "File: %s, lines %d to %d:\n\n", c.Path, c.LineStart, c.LineEnd)
			for line := range strings.Lines(c.Quote) {
				b.WriteString("> " + strings.TrimSuffix(line, "\n") + "\n")
			}
			b.WriteString("\n")
		}
		b.WriteString(c.Body + "\n")
	}
	name := fmt.Sprintf("%s/review-%d.md", dirName, round)
	if err := write(dir, name, b.String()); err != nil {
		return "", err
	}
	if err := clearResult(dir); err != nil {
		return "", err
	}
	return "Read " + name + ", address every comment, then write the result file again.", nil
}

// Journal appends one line to the journal of the task. The conductor and the
// user read it.
func Journal(dir, format string, args ...any) error {
	path := filepath.Join(dir, dirName, "journal.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	line := strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " ")
	_, err = fmt.Fprintf(f, "- %s %s\n", time.Now().Format("2006-01-02 15:04"), line)
	return errors.Join(err, f.Close())
}

func write(dir, name, text string) error {
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

func readJSON(dir, name string, into any) (found bool, err error) {
	text, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(text, into); err != nil {
		return true, fmt.Errorf("%s is not valid JSON: %w", name, err)
	}
	return true, nil
}

func answerFile(id int64) string { return fmt.Sprintf("%s/answers/%d.md", dirName, id) }

// Question gives the message that asks the agent something. The agent answers
// in a file.
func Question(dir string, id int64, body string) (message string, err error) {
	// The agent must not have to make the directory.
	if err := os.MkdirAll(filepath.Join(dir, dirName, "answers"), 0o755); err != nil {
		return "", err
	}
	return "Answer this question by writing " + answerFile(id) + " with the Write tool. Do not change any other file.\n\n" + body, nil
}

// Answer reads the answer to a question. It is empty if there is none.
func Answer(dir string, id int64) (string, error) {
	text, err := os.ReadFile(filepath.Join(dir, answerFile(id)))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(text)), err
}
