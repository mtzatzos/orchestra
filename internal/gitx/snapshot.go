package gitx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/mtzatzos/orchestra/internal/domain"
)

// maxPatches limits the size of all the patches of one snapshot together.
const maxPatches = 20 << 20

// Base records the state of a worktree: the commit, and a tree that also
// contains the files that are not committed. Files that git ignores are
// included only if they match one of the outputs. The index does not change.
func Base(ctx context.Context, dir string, outputs []string) (commit, tree string, err error) {
	if commit, err = git(ctx, dir, "rev-parse", "HEAD"); err != nil {
		return "", "", err
	}
	index, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return "", "", err
	}
	tmp, err := os.MkdirTemp("", "orc-index-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(tmp)
	// A copy of the index is much faster than an empty one.
	copied := filepath.Join(tmp, "index")
	if text, err := os.ReadFile(index); err == nil {
		if err := os.WriteFile(copied, text, 0o600); err != nil {
			return "", "", err
		}
	}
	env := []string{"GIT_INDEX_FILE=" + copied}
	if _, err := gitRaw(ctx, dir, env, "", "add", "-A"); err != nil {
		return "", "", err
	}
	if len(outputs) > 0 {
		ignored, err := gitRaw(ctx, dir, env, "", append([]string{"ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--"}, globs(outputs)...)...)
		if err != nil {
			return "", "", err
		}
		if len(ignored) > 0 {
			if _, err := gitRaw(ctx, dir, env, string(ignored), "update-index", "--add", "-z", "--stdin"); err != nil {
				return "", "", err
			}
		}
	}
	out, err := gitRaw(ctx, dir, env, "", "write-tree")
	return commit, strings.TrimSpace(string(out)), err
}

// TakeSnapshot records what changed in a worktree since the tree base: each
// changed file, and the content of those that match one of the outputs. The
// content of binary files and of files larger than maxSize is left out.
func TakeSnapshot(ctx context.Context, dir, base string, outputs []string, maxSize int64) (domain.Snapshot, error) {
	snap := domain.Snapshot{Artifacts: []domain.Artifact{}, Changes: []domain.FileChange{}}
	commit, tree, err := Base(ctx, dir, outputs)
	if err != nil {
		return snap, err
	}
	snap.Commit = commit
	changed, err := changedFiles(ctx, dir, base, tree)
	if err != nil {
		return snap, err
	}
	total := 0
	for _, f := range changed {
		c := domain.FileChange{Path: f.path, Status: f.status}
		if total < maxPatches && f.size <= maxSize {
			patch, err := gitRaw(ctx, dir, nil, "", "diff-tree", "-p", "--no-renames", base, tree, "--", ":(literal)"+f.path)
			if err != nil {
				return snap, err
			}
			if int64(len(patch)) <= 2*maxSize && utf8.Valid(patch) && !bytes.Contains(patch, []byte("\nBinary files ")) {
				text := string(patch)
				c.Patch, total = &text, total+len(patch)
			}
		}
		snap.Changes = append(snap.Changes, c)
	}
	if len(outputs) == 0 {
		return snap, nil
	}
	matches, err := changedFiles(ctx, dir, base, tree, globs(outputs)...)
	if err != nil {
		return snap, err
	}
	for _, f := range matches {
		if f.status == "deleted" || !f.regular {
			continue // a symbolic link can point out of the worktree
		}
		a := domain.Artifact{Path: f.path, Size: f.size, SHA256: "git:" + f.blob}
		if f.size <= maxSize {
			content, err := gitRaw(ctx, dir, nil, "", "cat-file", "blob", f.blob)
			if err != nil {
				return snap, err
			}
			sum := sha256.Sum256(content)
			a.SHA256 = hex.EncodeToString(sum[:])
			if utf8.Valid(content) && !bytes.ContainsRune(content, 0) {
				text := string(content)
				a.Content = &text
			}
		}
		snap.Artifacts = append(snap.Artifacts, a)
	}
	return snap, nil
}

type changedFile struct {
	path, status, blob string
	size               int64
	regular            bool
}

func changedFiles(ctx context.Context, dir, base, tree string, pathspecs ...string) ([]changedFile, error) {
	out, err := gitRaw(ctx, dir, nil, "", append([]string{"diff-tree", "-r", "-z", "--raw", "--no-abbrev", "--no-renames", base, tree, "--"}, pathspecs...)...)
	if err != nil {
		return nil, err
	}
	// Each entry is ":oldmode newmode oldblob newblob status" NUL path NUL.
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var files []changedFile
	var blobs strings.Builder
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) < 5 {
			return nil, fmt.Errorf("git diff-tree: cannot read %q", fields[i])
		}
		f := changedFile{path: fields[i+1], blob: meta[3], status: "modified", regular: strings.HasPrefix(meta[1], "100")}
		switch meta[4][0] {
		case 'A':
			f.status = "added"
		case 'D':
			f.status, f.blob = "deleted", meta[2]
		}
		files = append(files, f)
		blobs.WriteString(f.blob + "\n")
	}
	if len(files) == 0 {
		return nil, nil
	}
	sizes, err := gitRaw(ctx, dir, nil, blobs.String(), "cat-file", "--batch-check=%(objectsize)")
	if err != nil {
		return nil, err
	}
	for i, line := range strings.Split(strings.TrimSpace(string(sizes)), "\n") {
		if i < len(files) {
			fmt.Sscan(line, &files[i].size) // a submodule has no size
		}
	}
	return files, nil
}

// Files lists the files of a worktree that match a glob pattern.
func Files(ctx context.Context, dir, pattern string) ([]string, error) {
	seen, files := map[string]bool{}, []string{}
	// The first call also finds the new files, the second one the ignored files.
	for _, args := range [][]string{{"--cached", "--others", "--exclude-standard"}, {"--others", "--ignored", "--exclude-standard"}} {
		out, err := gitRaw(ctx, dir, nil, "", append(append([]string{"ls-files", "-z"}, args...), append([]string{"--"}, globs([]string{pattern})...)...)...)
		if err != nil {
			return nil, err
		}
		for _, f := range strings.Split(string(out), "\x00") {
			info, err := os.Lstat(filepath.Join(dir, f))
			if f != "" && !seen[f] && err == nil && info.Mode().IsRegular() {
				seen[f] = true
				files = append(files, f)
			}
		}
	}
	return files, nil
}

func globs(patterns []string) []string {
	out := make([]string, len(patterns))
	for i, p := range patterns {
		out[i] = ":(glob)" + p
	}
	return out
}

// ChangedSince lists the files that match a glob pattern and are new or
// different since the tree base.
func ChangedSince(ctx context.Context, dir, base, pattern string) ([]string, error) {
	_, tree, err := Base(ctx, dir, []string{pattern})
	if err != nil {
		return nil, err
	}
	changed, err := changedFiles(ctx, dir, base, tree, globs([]string{pattern})...)
	var out []string
	for _, f := range changed {
		if f.status != "deleted" && f.regular {
			out = append(out, f.path)
		}
	}
	return out, err
}
