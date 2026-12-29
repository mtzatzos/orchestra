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
	t.Parallel()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	repo, wt := filepath.Join(dir, "repo"), filepath.Join(dir, "deep", "wt")
	must(t, dir, "init", "-q", "-b", "main", repo)
	if _, err := Root(ctx, repo, "main"); err == nil {
		t.Error("accepted a repository without commits")
	}
	must(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("# mine\n/.orchestra/\n"), 0o644)
	os.Mkdir(filepath.Join(repo, "sub"), 0o755)
	if root, err := Root(ctx, filepath.Join(repo, "sub"), "main"); err != nil || root != repo {
		t.Errorf("root %q, err %v", root, err)
	}
	for range 2 {
		if err := Exclude(ctx, repo, "/.orchestra/", "/.orchestra/*", "!/.orchestra/workflows/"); err != nil {
			t.Fatal(err)
		}
		if err := EnsureWorktree(ctx, repo, wt, "orc/1-x", "main", false); err != nil {
			t.Fatal(err)
		}
	}
	exclude, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if strings.Count(string(exclude), "/.orchestra/*\n") != 1 {
		t.Errorf("exclude file:\n%s", exclude)
	}
	os.Mkdir(filepath.Join(wt, ".orchestra"), 0o755)
	os.WriteFile(filepath.Join(wt, ".orchestra", "prompt.md"), []byte("x"), 0o644)
	if out := must(t, wt, "status", "--porcelain"); out != "" {
		t.Errorf("worker files are visible: %s", out)
	}
	os.MkdirAll(filepath.Join(repo, ".orchestra", "workflows"), 0o755)
	os.WriteFile(filepath.Join(repo, ".orchestra", "workflows", "a.yaml"), []byte("x"), 0o644)
	if out := must(t, repo, "status", "--porcelain", "-uall"); out != "?? .orchestra/workflows/a.yaml" {
		t.Errorf("status %q, want only the workflow", out)
	}
	must(t, wt, "commit", "-q", "--allow-empty", "-m", "work")
	if n, err := CountCommits(ctx, wt, "main"); err != nil || n != 1 {
		t.Errorf("commits %d, err %v", n, err)
	}
	if err := EnsureWorktree(ctx, repo, filepath.Join(dir, "other"), "orc/1-x", "main", false); err == nil {
		t.Error("took over a branch that contains work")
	}
	// After a cleanup, the task gets its own branch back.
	if err := RemoveWorktree(ctx, repo, wt, false); err != nil {
		t.Fatal(err)
	}
	if err := EnsureWorktree(ctx, repo, wt, "orc/1-x", "main", true); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(wt, "new.txt"), []byte("x"), 0o644)
	if err := RemoveWorktree(ctx, repo, wt, false); err == nil {
		t.Error("removed a worktree with changes that are not committed")
	}
}

func TestSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, text string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644)
	}
	must(t, dir, "init", "-q", "-b", "main")
	file(".gitignore", "build/\n")
	file("docs/old.md", "old\n")
	file("gone.txt", "x\n")
	must(t, dir, "add", "-A")
	must(t, dir, "commit", "-q", "-m", "init")
	file("docs/before.md", "not committed by the step before\n")
	outputs := []string{"docs/**/*.md", "build/*.md"}
	_, base, err := Base(ctx, dir, outputs)
	if err != nil {
		t.Fatal(err)
	}
	file("docs/a b/new é.md", "one\ntwo\n")
	file("build/plan.md", "ignored by git\n")
	file("docs/big.md", strings.Repeat("x", 200))
	file("docs/bin.md", "a\x00b")
	file("code.go", "package x\n")
	os.Symlink("/etc/passwd", filepath.Join(dir, "docs", "link.md"))
	os.Remove(filepath.Join(dir, "gone.txt"))
	must(t, dir, "add", "code.go")
	must(t, dir, "commit", "-q", "-m", "work")
	snap, err := TakeSnapshot(ctx, dir, base, outputs, 100)
	if err != nil {
		t.Fatal(err)
	}
	var artifacts, changes []string
	for _, a := range snap.Artifacts {
		text := "-"
		if a.Content != nil {
			text = *a.Content
		}
		artifacts = append(artifacts, a.Path+"="+text)
	}
	for _, c := range snap.Changes {
		changes = append(changes, c.Status+" "+c.Path)
	}
	if got := strings.Join(artifacts, "|"); got != "build/plan.md=ignored by git\n|docs/a b/new é.md=one\ntwo\n|docs/big.md=-|docs/bin.md=-" {
		t.Errorf("artifacts %q", got)
	}
	if got := strings.Join(changes, "|"); got != "added build/plan.md|added code.go|added docs/a b/new é.md|added docs/big.md|added docs/bin.md|added docs/link.md|deleted gone.txt" {
		t.Errorf("changes %q", got)
	}
	if p := snap.Changes[1].Patch; p == nil || !strings.Contains(*p, "+package x") {
		t.Errorf("patch %v", p)
	}
	if out := must(t, dir, "status", "--porcelain", "docs/before.md"); out != "?? docs/before.md" {
		t.Errorf("the index changed: %q", out)
	}
	if files, err := Files(ctx, dir, "docs/*.md"); err != nil || strings.Join(files, " ") != "docs/old.md docs/before.md docs/big.md docs/bin.md" && len(files) != 4 {
		t.Errorf("files %v %v", files, err)
	}
}
