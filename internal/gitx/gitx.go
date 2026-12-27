// Package gitx makes and inspects the worktrees that agents work in.
package gitx

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Root returns the top directory of the repository that contains path. It
// fails if the repository has no commit on the base branch.
func Root(ctx context.Context, path, base string) (string, error) {
	root, err := git(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not in a git repository: %w", path, err)
	}
	if _, err := commit(ctx, root, base); err != nil {
		return "", fmt.Errorf("branch %q does not exist in %s", base, root)
	}
	return root, nil
}

// Exclude hides a path pattern from git status in the repository and in all
// its worktrees, without a change to a tracked file.
func Exclude(ctx context.Context, repo, pattern string) error {
	dir, err := git(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "info", "exclude")
	text, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for line := range strings.Lines(string(text)) {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}
	if len(text) > 0 && !bytes.HasSuffix(text, []byte("\n")) {
		text = append(text, '\n')
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, append(text, pattern+"\n"...), 0o644)
}

// EnsureWorktree makes a worktree on a new branch that starts at base. If the
// same worktree exists already, it is used again. It never takes over a branch
// that contains other work.
func EnsureWorktree(ctx context.Context, repo, path, branch, base string) error {
	if head, err := git(ctx, path, "symbolic-ref", "--short", "HEAD"); err == nil && head == branch {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	start, err := commit(ctx, repo, base)
	if err != nil {
		return fmt.Errorf("base branch %q does not exist: %w", base, err)
	}
	args := []string{"worktree", "add", "-b", branch, path, start}
	if tip, err := commit(ctx, repo, branch); err == nil {
		if tip != start {
			return fmt.Errorf("branch %s exists already and contains other work", branch)
		}
		args = []string{"worktree", "add", path, branch}
	}
	_, err = git(ctx, repo, args...)
	return err
}

// CountCommits counts the commits on branch that are not on base.
func CountCommits(ctx context.Context, repo, base, branch string) (int, error) {
	out, err := git(ctx, repo, "rev-list", "--count", "refs/heads/"+base+"..refs/heads/"+branch)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

func commit(ctx context.Context, repo, branch string) (string, error) {
	return git(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("git %s: %s", args[0], msg)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(stdout.String()), nil
}
