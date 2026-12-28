package store

import (
	"context"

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
