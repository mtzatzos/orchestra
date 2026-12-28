package gitx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var ctx = context.Background()

func must(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(ctx, dir, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWorktree(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	repo, wt := filepath.Join(dir, "repo"), filepath.Join(dir, "deep", "wt")
	must(t, dir, "init", "-q", "-b", "main", repo)
	if _, err := Root(ctx, repo, "main"); err == nil {
		t.Error("accepted a repository without commits")
	}
	must(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	os.Mkdir(filepath.Join(repo, "sub"), 0o755)
	if root, err := Root(ctx, filepath.Join(repo, "sub"), "main"); err != nil || root != repo {
		t.Errorf("root %q, err %v", root, err)
	}
	for range 2 {
		if err := Exclude(ctx, repo, "/.orchestra/"); err != nil {
			t.Fatal(err)
		}
		if err := EnsureWorktree(ctx, repo, wt, "orc/1-x", "main"); err != nil {
			t.Fatal(err)
		}
	}
	exclude, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if strings.Count(string(exclude), "/.orchestra/") != 1 {
		t.Errorf("exclude file:\n%s", exclude)
	}
	os.Mkdir(filepath.Join(wt, ".orchestra"), 0o755)
	os.WriteFile(filepath.Join(wt, ".orchestra", "prompt.md"), []byte("x"), 0o644)
	if out := must(t, wt, "status", "--porcelain"); out != "" {
		t.Errorf("worker files are visible: %s", out)
	}
	must(t, wt, "commit", "-q", "--allow-empty", "-m", "work")
	if n, err := CountCommits(ctx, repo, "main", "orc/1-x"); err != nil || n != 1 {
		t.Errorf("commits %d, err %v", n, err)
	}
	if err := EnsureWorktree(ctx, repo, filepath.Join(dir, "other"), "orc/1-x", "main"); err == nil {
		t.Error("took over a branch that contains work")
	}
}
