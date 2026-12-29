package store

import (
	"context"
	"encoding/json"

	"github.com/mtzatzos/orchestra/internal/domain"
)

// Consultation finds the conductor item for a target. It returns nil if the
// conductor was not asked.
func (s *Store) Consultation(ctx context.Context, target domain.Target) (*domain.Item, error) {
	items, err := s.items(ctx, `i.target_id = ? AND i.target_round = ? AND i.target_asked_at = ? ORDER BY i.id DESC LIMIT 1`, target.ItemID, target.Round, askedAt(target))
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return &items[0], nil
}

// OpenConsultations lists the conductor items for an item that did not end.
func (s *Store) OpenConsultations(ctx context.Context, itemID int64) ([]domain.Item, error) {
	return s.items(ctx, `i.target_id = ? AND i.state NOT IN ('done','failed','cancelled')`, itemID)
}

// Consult puts a conductor item in the queue, to decide about a target.
func (s *Store) Consult(ctx context.Context, item domain.Item, target domain.Target, model string) error {
	return s.write(ctx, func(t *tx) error {
		res, err := t.ExecContext(ctx, `INSERT INTO work_items (id, task_id, step_id, kind, position, project_id, title, prompt, model, gate, state, priority, permission_mode, source,
			target_id, target_round, target_asked_at, created_at, updated_at) VALUES (`+nextItemID+`,?,?,'conductor',?,?,?,'',?,'none','queued',?,?,?,?,?,?,?,?)`,
			item.TaskID, item.StepID, item.Position, item.ProjectID, "Conductor: "+item.Title, model, item.Priority, item.PermissionMode, item.Source,
			target.ItemID, target.Round, askedAt(target), stamp(t.now), stamp(t.now))
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		return t.event(id, nil, "created", nil)
	})
}

// AddDecision records a decision that does not change the state of a run.
func (s *Store) AddDecision(ctx context.Context, run domain.Run, d domain.Decision) error {
	return s.write(ctx, func(t *tx) error { return t.addDecision(run, d) })
}

// CountDecisions counts the decisions of one kind about an item. A round of
// zero means all the rounds.
func (s *Store) CountDecisions(ctx context.Context, itemID int64, round int, v domain.Verdict) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM decisions WHERE work_item_id = ? AND (? = 0 OR round = ?) AND decision = ?`, itemID, round, round, v).Scan(&n)
	return n, err
}

func (t *tx) addDecision(run domain.Run, d domain.Decision) error {
	body, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if _, err := t.ExecContext(t.ctx, `INSERT INTO decisions (task_id, work_item_id, round, decision, reason, body_json, created_at)
		SELECT task_id, id, ?, ?, ?, ?, ? FROM work_items WHERE id = ?`, run.Round, d.Verdict, d.Reason, string(body), stamp(t.now), run.ItemID); err != nil {
		return err
	}
	text := d.Feedback + d.Answer + d.Question // only one of them applies
	return t.event(run.ItemID, &run.ID, "decision", map[string]any{"decision": d.Verdict, "reason": d.Reason, "text": text, "round": run.Round})
}

func askedAt(t domain.Target) string {
	if !t.IsQuestion() {
		return ""
	}
	return stamp(t.AskedAt)
}
