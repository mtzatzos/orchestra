package store

import (
	"context"
	"encoding/json"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

// savedEntries is the list of one for_each step. It belongs to a round of the
// item with the gate: in a later round, the source file can be different.
type savedEntries struct {
	ItemID  int64          `json:"item_id"`
	Round   int            `json:"round"`
	Entries []domain.Entry `json:"entries"`
}

// SaveEntries stores the list of a for_each step, for a round of an item that
// the user examines.
func (s *Store) SaveEntries(ctx context.Context, item domain.Item, step string, entries []domain.Entry) error {
	return s.write(ctx, func(t *tx) error {
		all, err := t.entries(item.TaskID)
		if err != nil {
			return err
		}
		all[step] = savedEntries{ItemID: item.ID, Round: item.Run.Round, Entries: append([]domain.Entry{}, entries...)}
		text, err := json.Marshal(all)
		if err != nil {
			return err
		}
		_, err = t.ExecContext(ctx, `UPDATE tasks SET expansions_json = ? WHERE id = ?`, string(text), item.TaskID)
		return err
	})
}

// Entries finds the saved list of a for_each step. It returns nil if there is
// none, or if the item that it belongs to had a new round since then.
func (s *Store) Entries(ctx context.Context, taskID int64, step string) (out []domain.Entry, err error) {
	err = s.write(ctx, func(t *tx) error {
		all, err := t.entries(taskID)
		if err != nil {
			return err
		}
		saved, ok := all[step]
		if !ok {
			return nil
		}
		var round int
		if err := t.QueryRowContext(ctx, `SELECT coalesce(max(round), 0) FROM runs WHERE work_item_id = ?`, saved.ItemID).Scan(&round); err != nil {
			return err
		}
		if round == saved.Round {
			out = saved.Entries
		}
		return nil
	})
	return out, err
}

func (t *tx) entries(taskID int64) (map[string]savedEntries, error) {
	var text string
	if err := t.QueryRowContext(t.ctx, `SELECT expansions_json FROM tasks WHERE id = ?`, taskID).Scan(&text); err != nil {
		return nil, err
	}
	out := map[string]savedEntries{}
	err := json.Unmarshal([]byte(text), &out)
	return out, err
}

// Expand ends the run of a split: it adds a work item for each entry.
func (s *Store) Expand(ctx context.Context, runID int64, item domain.Item, step domain.Step, entries []domain.Entry) error {
	task, err := s.Task(ctx, item.TaskID)
	if err != nil {
		return err
	}
	return s.write(ctx, func(t *tx) error {
		for i, e := range entries {
			if err := t.addItem(newItem{task: task, step: step, kind: domain.KindStep, position: item.Position, priority: item.Priority, source: item.Source,
				title: workflow.Render(step.Title, task, i+1, e), prompt: workflow.Render(step.Prompt, task, i+1, e)}); err != nil {
				return err
			}
		}
		return t.moveRun(runID, Move{To: domain.RunSucceeded})
	})
}
