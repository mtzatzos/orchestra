package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/mtzatzos/orchestra/internal/domain"
)

const commentColumns = `id, work_item_id, round, path, line_start, line_end, quote, body, author, state, created_at`

// Drafts lists the comments of an item that were not sent, oldest first.
func (s *Store) Drafts(ctx context.Context, itemID int64) ([]domain.Comment, error) {
	return queryAll(ctx, s.db, scanComment, `SELECT `+commentColumns+` FROM comments WHERE work_item_id = ? AND state = 'draft' ORDER BY id`, itemID)
}

// SendReview starts the next round of a run, and records the comments that the
// agent received. Comments without an ID are new.
func (s *Store) SendReview(ctx context.Context, runID int64, comments []domain.Comment, m Move) error {
	return s.write(ctx, func(t *tx) error {
		for _, c := range comments {
			var err error
			if c.ID == 0 {
				c.State = domain.CommentSent
				err = t.addComment(&c)
			} else {
				_, err = t.ExecContext(ctx, `UPDATE comments SET state = 'sent' WHERE id = ?`, c.ID)
			}
			if err != nil {
				return err
			}
			c.State = domain.CommentSent
			t.changes = append(t.changes, Change{ItemID: c.ItemID, Comment: &c})
		}
		m.NextRound = true
		return t.moveRun(runID, m)
	})
}

func (t *tx) addComment(c *domain.Comment) error {
	c.CreatedAt = t.now
	res, err := t.ExecContext(t.ctx, `INSERT INTO comments (work_item_id, round, path, line_start, line_end, quote, body, author, state, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)`, c.ItemID, c.Round, c.Path, c.LineStart, c.LineEnd, c.Quote, c.Body, c.Author, c.State, stamp(t.now))
	if err == nil {
		c.ID, err = res.LastInsertId()
	}
	return err
}

func scanComment(r scanner) (c domain.Comment, err error) {
	err = r.Scan(&c.ID, &c.ItemID, &c.Round, &c.Path, &c.LineStart, &c.LineEnd, &c.Quote, &c.Body, &c.Author, &c.State, timeInto{&c.CreatedAt})
	return c, err
}

// Comments lists all the comments of an item, oldest first.
func (s *Store) Comments(ctx context.Context, itemID int64) ([]domain.Comment, error) {
	return queryAll(ctx, s.db, scanComment, `SELECT `+commentColumns+` FROM comments WHERE work_item_id = ? ORDER BY id`, itemID)
}

// AddDraft adds a comment that the agent does not see yet.
func (s *Store) AddDraft(ctx context.Context, c domain.Comment) (domain.Comment, error) {
	if c.Body = strings.TrimSpace(c.Body); c.Body == "" {
		return c, domain.Errorf(domain.Invalid, "the comment is empty")
	}
	c.State = domain.CommentDraft
	err := s.write(ctx, func(t *tx) error {
		err := t.addComment(&c)
		t.changes = append(t.changes, Change{ItemID: c.ItemID, Comment: &c})
		return err
	})
	return c, err
}

// SaveAnswer keeps one draft for each question of the agent: the text replaces
// an earlier answer, and an empty text removes it. The comment has the question
// as its quote.
func (s *Store) SaveAnswer(ctx context.Context, c domain.Comment) error {
	c.Body, c.State = strings.TrimSpace(c.Body), domain.CommentDraft
	return s.write(ctx, func(t *tx) error {
		_, err := t.ExecContext(ctx, `DELETE FROM comments WHERE work_item_id = ? AND state = 'draft' AND path = '' AND quote = ?`, c.ItemID, c.Quote)
		if err == nil && c.Body != "" {
			err = t.addComment(&c)
		}
		t.changes = append(t.changes, Change{ItemID: c.ItemID, Comment: &c})
		return err
	})
}

// EditComment changes the text of a draft.
func (s *Store) EditComment(ctx context.Context, id int64, body string) (domain.Comment, error) {
	if body = strings.TrimSpace(body); body == "" {
		return domain.Comment{}, domain.Errorf(domain.Invalid, "the comment is empty")
	}
	return s.changeComment(ctx, id, domain.CommentDraft, "only a draft can be changed", `UPDATE comments SET body = ? WHERE id = ?`, body, id)
}

// ResolveComment marks a comment that the agent received as resolved.
func (s *Store) ResolveComment(ctx context.Context, id int64) (domain.Comment, error) {
	return s.changeComment(ctx, id, domain.CommentSent, "only a comment that was sent can be resolved", `UPDATE comments SET state = 'resolved' WHERE id = ?`, id)
}

// DeleteComment removes a draft.
func (s *Store) DeleteComment(ctx context.Context, id int64) error {
	_, err := s.changeComment(ctx, id, domain.CommentDraft, "only a draft can be deleted", `DELETE FROM comments WHERE id = ?`, id)
	return err
}

func (s *Store) changeComment(ctx context.Context, id int64, from domain.CommentState, rule, query string, args ...any) (c domain.Comment, err error) {
	find := func(t *tx) error {
		c, err = scanComment(t.QueryRowContext(ctx, `SELECT `+commentColumns+` FROM comments WHERE id = ?`, id))
		return err
	}
	err = s.write(ctx, func(t *tx) error {
		err := find(t)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Errorf(domain.NotFound, "comment %d does not exist", id)
		}
		if err != nil {
			return err
		}
		if c.State != from {
			return domain.Errorf(domain.Conflict, "%s; the state of this comment is %s", rule, c.State)
		}
		if _, err := t.ExecContext(ctx, query, args...); err != nil {
			return err
		}
		if err := find(t); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		c.ID = id
		t.changes = append(t.changes, Change{ItemID: c.ItemID, Comment: &c})
		return nil
	})
	return c, err
}

// PreviousArtifact finds the last version of an artifact before its round. It
// returns nil if there is none.
func (s *Store) PreviousArtifact(ctx context.Context, a domain.Artifact) (*domain.Artifact, error) {
	previous, err := scanArtifact(s.db.QueryRowContext(ctx, `SELECT id, work_item_id, round, path, sha256, size, content FROM artifacts
		WHERE work_item_id = ? AND path = ? AND round < ? ORDER BY round DESC LIMIT 1`, a.ItemID, a.Path, a.Round))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &previous, err
}

// --- questions ---

const questionColumns = `id, work_item_id, body, answer, detail, state, created_at, answered_at`

// Questions lists the questions about an item, oldest first.
func (s *Store) Questions(ctx context.Context, itemID int64) ([]domain.Question, error) {
	return queryAll(ctx, s.db, scanQuestion, `SELECT `+questionColumns+` FROM questions WHERE work_item_id = ? ORDER BY id`, itemID)
}

// OpenQuestion finds the question that the agent of an item must answer. It
// returns nil if there is none.
func (s *Store) OpenQuestion(ctx context.Context, itemID int64) (*domain.Question, error) {
	q, err := scanQuestion(s.db.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM questions WHERE work_item_id = ? AND state = 'open'`, itemID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &q, err
}

// AddQuestion adds an open question. An item has one open question at most.
func (s *Store) AddQuestion(ctx context.Context, itemID int64, body string) (q domain.Question, err error) {
	err = s.write(ctx, func(t *tx) error {
		q = domain.Question{ItemID: itemID, Body: body, State: domain.QuestionOpen, CreatedAt: t.now}
		res, err := t.ExecContext(ctx, `INSERT INTO questions (work_item_id, body, state, created_at) VALUES (?,?,?,?)`, itemID, body, q.State, stamp(t.now))
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return domain.Errorf(domain.Conflict, "the agent still answers a different question")
			}
			return err
		}
		if q.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		t.changes = append(t.changes, Change{ItemID: itemID, Question: &q})
		return t.event(itemID, nil, "question", map[string]any{"text": body})
	})
	return q, err
}

// SetQuestionDetail records the dialog that the agent shows before it answers
// the open question of an item.
func (s *Store) SetQuestionDetail(ctx context.Context, itemID int64, detail string) error {
	return s.write(ctx, func(t *tx) error {
		return t.updateQuestion(itemID, `UPDATE questions SET detail = ? WHERE id = ?`, detail)
	})
}

// CloseQuestion ends the open question of an item, if there is one.
func (s *Store) CloseQuestion(ctx context.Context, itemID int64, state domain.QuestionState, answer string) error {
	return s.write(ctx, func(t *tx) error { return t.closeQuestion(itemID, state, answer) })
}

func (t *tx) closeQuestion(itemID int64, state domain.QuestionState, answer string) error {
	return t.updateQuestion(itemID, `UPDATE questions SET state = ?, answer = ?, detail = '', answered_at = ? WHERE id = ?`, state, answer, stamp(t.now))
}

// updateQuestion changes the open question of an item. The ID is the last argument.
func (t *tx) updateQuestion(itemID int64, query string, args ...any) error {
	var id int64
	err := t.QueryRowContext(t.ctx, `SELECT id FROM questions WHERE work_item_id = ? AND state = 'open'`, itemID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := t.ExecContext(t.ctx, query, append(args, id)...); err != nil {
		return err
	}
	q, err := scanQuestion(t.QueryRowContext(t.ctx, `SELECT `+questionColumns+` FROM questions WHERE id = ?`, id))
	t.changes = append(t.changes, Change{ItemID: itemID, Question: &q})
	return err
}

func scanQuestion(r scanner) (q domain.Question, err error) {
	var answered sql.NullString
	if err = r.Scan(&q.ID, &q.ItemID, &q.Body, &q.Answer, &q.Detail, &q.State, timeInto{&q.CreatedAt}, &answered); err != nil {
		return q, err
	}
	q.AnsweredAt, err = parsePtr(answered)
	return q, err
}
