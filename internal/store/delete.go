package store

import (
	"context"

	"github.com/mtzatzos/orchestra/internal/domain"
)

// These give the ID of a new row. See the table last_ids.
const (
	nextTaskID = `(SELECT max(l.tasks, coalesce((SELECT max(id) FROM tasks), 0)) + 1 FROM last_ids l)`
	nextItemID = `(SELECT max(l.work_items, coalesce((SELECT max(id) FROM work_items), 0)) + 1 FROM last_ids l)`
)

// DeleteTask removes a task and everything that belongs to it. The task must
// have no live run.
func (s *Store) DeleteTask(ctx context.Context, id int64) error {
	return s.write(ctx, func(t *tx) error {
		var exists, live bool
		if err := t.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE id = ?),
			EXISTS (SELECT 1 FROM runs r JOIN work_items i ON i.id = r.work_item_id WHERE i.task_id = ? AND r.state IN `+liveStates+`)`, id, id).Scan(&exists, &live); err != nil {
			return err
		}
		if !exists {
			return domain.Errorf(domain.NotFound, "task %d does not exist", id)
		}
		if live {
			return domain.Errorf(domain.Conflict, "task %d has an active run", id)
		}
		if _, err := t.ExecContext(ctx, `UPDATE last_ids SET tasks = max(tasks, (SELECT max(id) FROM tasks)),
			work_items = max(work_items, (SELECT coalesce(max(id), 0) FROM work_items))`); err != nil {
			return err
		}
		// A table comes before the tables that it refers to.
		for _, table := range []string{"decisions", "questions", "comments", "changes", "artifacts", "events", "runs", "work_item_needs"} {
			if _, err := t.ExecContext(ctx, `DELETE FROM `+table+` WHERE work_item_id IN (SELECT id FROM work_items WHERE task_id = ?)`, id); err != nil {
				return err
			}
		}
		if _, err := t.ExecContext(ctx, `DELETE FROM work_items WHERE task_id = ?`, id); err != nil {
			return err
		}
		if _, err := t.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, id); err != nil {
			return err
		}
		t.changes = append(t.changes, Change{TaskID: id, Deleted: true})
		return nil
	})
}
