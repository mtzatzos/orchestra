package loop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/gitx"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

// Expansions gives the work items that the next steps will get when the user
// approves this item. The user can change them with SaveExpansion.
func (l *Loop) Expansions(ctx context.Context, itemID int64) ([]domain.Expansion, error) {
	item, err := l.store.Item(ctx, itemID)
	if err != nil {
		return nil, err
	}
	task, err := l.store.Task(ctx, item.TaskID)
	if err != nil {
		return nil, err
	}
	out := []domain.Expansion{}
	if item.Run == nil || !item.Run.State.AtGate() {
		return out, nil
	}
	for _, step := range task.Workflow.Steps {
		if step.ForEach == nil || !slices.Contains(step.Needs, item.StepID) {
			continue
		}
		x := domain.Expansion{Step: step.ID, From: step.ForEach.From}
		if x.Entries, err = l.store.Entries(ctx, task.ID, step.ID); err != nil {
			return nil, err
		}
		if x.Edited = x.Entries != nil; !x.Edited {
			if x.Entries, err = l.split(ctx, task, *step.ForEach, &item); err != nil {
				x.Entries, x.Error = []domain.Entry{}, err.Error()
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// SaveExpansion stores the list that the user made for a for_each step.
func (l *Loop) SaveExpansion(ctx context.Context, itemID int64, stepID string, entries []domain.Entry) error {
	for i := range entries {
		if entries[i].Title = strings.TrimSpace(entries[i].Title); entries[i].Title == "" {
			return domain.Errorf(domain.Invalid, "entry %d has no title", i+1)
		}
	}
	return l.do(ctx, func(ctx context.Context) error {
		item, err := l.atHumanGate(ctx, itemID)
		if err != nil {
			return err
		}
		known, err := l.Expansions(ctx, itemID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(known, func(x domain.Expansion) bool { return x.Step == stepID }) {
			return domain.Errorf(domain.Invalid, "step %q does not get its work items from this step", stepID)
		}
		return l.store.SaveEntries(ctx, item, stepID, entries)
	})
}

// fixExpansions stores the lists that the user sees when the approval arrives.
// Thus a later change to the source file has no effect. A list with an error is
// not stored; then the split fails later with that error.
func (l *Loop) fixExpansions(ctx context.Context, item domain.Item) error {
	expansions, err := l.Expansions(ctx, item.ID)
	if err != nil {
		return err
	}
	for _, x := range expansions {
		if !x.Edited && x.Error == "" {
			if err := l.store.SaveEntries(ctx, item, x.Step, x.Entries); err != nil {
				return err
			}
		}
	}
	return nil
}

// expand makes the work items of a for_each step.
func (l *Loop) expand(ctx context.Context, run domain.Run, item domain.Item) error {
	err := func() error {
		task, err := l.store.Task(ctx, item.TaskID)
		if err != nil {
			return err
		}
		step := task.Workflow.StepOf(item.StepID)
		if step == nil || step.ForEach == nil {
			return fmt.Errorf("the workflow has no for_each step %q", item.StepID)
		}
		entries, err := l.store.Entries(ctx, task.ID, step.ID)
		if err == nil && entries == nil {
			entries, err = l.split(ctx, task, *step.ForEach, nil)
		}
		if err != nil {
			return err
		}
		return l.store.Expand(ctx, run.ID, item, *step, entries)
	}()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		err = l.store.MoveRun(ctx, run.ID, store.Move{To: domain.RunFailed, Error: "cannot make the work items: " + err.Error()})
	}
	l.Wake() // the new items can start
	return err
}

// split reads the source file of a for_each step. If gate is not nil, an
// artifact of its round is the source, because the user sees that version.
func (l *Loop) split(ctx context.Context, task domain.Task, f domain.ForEach, gate *domain.Item) ([]domain.Entry, error) {
	if gate != nil {
		artifacts, err := l.store.Artifacts(ctx, gate.ID, gate.Run.Round)
		if err != nil {
			return nil, err
		}
		artifacts = slices.DeleteFunc(artifacts, func(a domain.Artifact) bool { return a.Content == nil || !workflow.Match(f.From, a.Path) })
		if len(artifacts) == 1 {
			return split(f, artifacts[0].Path, *artifacts[0].Content)
		}
	}
	if task.Worktree == "" {
		return nil, fmt.Errorf("no file matches %s, because no step ran before", f.From)
	}
	files, err := gitx.Files(ctx, task.Worktree, f.From)
	if err != nil {
		return nil, err
	}
	if len(files) > 1 {
		// Files of earlier work also match. The file of this task counts.
		base, err := l.store.TaskBase(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		if base != "" {
			changed, err := gitx.ChangedSince(ctx, task.Worktree, base, f.From)
			if err != nil {
				return nil, err
			}
			if len(changed) > 0 {
				files = changed
			}
		}
	}
	if len(files) != 1 {
		return nil, fmt.Errorf("%s must match one file, but it matches %d: %s", f.From, len(files), strings.Join(files, ", "))
	}
	text, err := os.ReadFile(filepath.Join(task.Worktree, files[0]))
	if err != nil {
		return nil, err
	}
	return split(f, files[0], string(text))
}

func split(f domain.ForEach, path, text string) ([]domain.Entry, error) {
	entries, err := workflow.Split(f, text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return entries, nil
}
