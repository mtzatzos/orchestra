// Package gitx makes and inspects the worktrees that agents work in.
package gitx

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mtzatzos/orchestra/internal/domain"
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

// Exclude adds patterns to the exclude file of the repository, which also
// applies to all its worktrees, without a change to a tracked file. It removes
// the pattern old, which they replace.
func Exclude(ctx context.Context, repo, old string, patterns ...string) error {
	dir, err := git(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "info", "exclude")
	text, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var lines []string
	for line := range strings.Lines(string(text)) {
		line = strings.TrimSuffix(line, "\n")
		if t := strings.TrimSpace(line); t != old && !slices.Contains(patterns, t) {
			lines = append(lines, line)
		}
	}
	next := strings.Join(append(lines, patterns...), "\n") + "\n"
	if next == string(text) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(next), 0o644)
}

// EnsureWorktree makes a worktree on a new branch that starts at base. If the
// same worktree exists already, it is used again. A branch that exists and
// contains work is used only if ours is true.
func EnsureWorktree(ctx context.Context, repo, path, branch, base string, ours bool) error {
	if head, err := git(ctx, path, "symbolic-ref", "--short", "HEAD"); err == nil && head == branch {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if _, err := commit(ctx, repo, branch); err == nil && ours {
		_, err = git(ctx, repo, "worktree", "add", path, branch)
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

// RemoveWorktree removes a worktree and keeps its branch. If the worktree
// contains changes that are not committed, it fails with the code
// domain.Uncommitted, or discards them if discard is true.
func RemoveWorktree(ctx context.Context, repo, path string, discard bool) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		_, err := git(ctx, repo, "worktree", "prune")
		return err
	}
	args := []string{"worktree", "remove", path}
	if discard {
		args = []string{"worktree", "remove", "--force", path}
	} else if changed, err := git(ctx, path, "status", "--porcelain"); err != nil {
		return err
	} else if changed != "" {
		return domain.Errorf(domain.Uncommitted, "the worktree %s has %d changes that are not committed", path, strings.Count(changed, "\n")+1)
	}
	_, err := git(ctx, repo, args...)
	return err
}

// CountCommits counts the commits in a worktree since a commit or branch.
func CountCommits(ctx context.Context, dir, since string) (int, error) {
	out, err := git(ctx, dir, "rev-list", "--count", since+"..HEAD")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

func commit(ctx context.Context, repo, branch string) (string, error) {
	return git(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
}

// git runs a command and returns its output without the space around it.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitRaw(ctx, dir, nil, "", args...)
	return strings.TrimSpace(string(out)), err
}

func gitRaw(ctx context.Context, dir string, env []string, stdin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("git %s: %s", args[0], msg)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}
