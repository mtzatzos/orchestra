// Package claudecode runs Claude Code as an interactive worker.
package claudecode

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/worker"
)

const (
	dirName    = ".orchestra"
	resultFile = dirName + "/result.json"
	promptFile = dirName + "/prompt.md"
)

const footer = `

## How to finish

- Work only inside this directory. Commit your work to the current branch. Do not push.
- If you need a decision or information from a human, ask and stop.
- When the task is complete, or you are certain it cannot be completed, write
  .orchestra/result.json with the Write tool, in this shape, and then stop:
  {"status": "success" | "failed", "summary": "<what you did or why it failed>"}
`

// Worker launches the claude binary.
type Worker struct{ bin string }

var _ worker.Worker = Worker{}

// New makes a worker that uses this binary.
func New(bin string) Worker { return Worker{bin: bin} }

// PermissionModes implements worker.Worker. "manual" asks before risky actions.
func (Worker) PermissionModes() []string {
	return []string{"manual", "acceptEdits", "plan", "auto", "dontAsk", "bypassPermissions"}
}

// PrivatePath implements worker.Worker.
func (Worker) PrivatePath() string { return "/" + dirName + "/" }

// Prepare implements worker.Worker.
func (Worker) Prepare(dir, prompt string) error {
	if err := os.MkdirAll(filepath.Join(dir, dirName), 0o755); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, resultFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(filepath.Join(dir, promptFile), []byte(prompt+footer), 0o644)
}

// Command implements worker.Worker. The mode is always explicit, because the
// settings of the user can contain a default mode that does not ask.
func (w Worker) Command(permissionMode string) []string {
	return []string{w.bin, "--permission-mode", permissionMode,
		"--allowedTools=Edit(/" + resultFile + ")",
		"Read " + promptFile + " and carry out the task described there."}
}

// DismissKey implements worker.Worker.
func (Worker) DismissKey() string { return "escape" }

// Result implements worker.Worker.
func (Worker) Result(dir string) (*domain.Result, error) {
	text, err := os.ReadFile(filepath.Join(dir, resultFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r domain.Result
	if err := json.Unmarshal(text, &r); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", resultFile, err)
	}
	if r.Status != "success" && r.Status != "failed" {
		return nil, fmt.Errorf("%s has an unknown status %q", resultFile, r.Status)
	}
	return &r, nil
}
