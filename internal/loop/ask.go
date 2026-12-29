package loop

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/mailbox"
	"github.com/mtzatzos/orchestra/internal/review"
	"github.com/mtzatzos/orchestra/internal/store"
)

// answerStart is the time in which an agent must start to work on a question.
const answerStart = time.Minute

// answerDelay is the time in which the answer must arrive after the turn ended.
// The signal of the runtime can be faster than the file with the reply.
var answerDelay = 3 * time.Second

// Ask sends a question to the agent of a round that waits for approval. The
// answer arrives later in the store. The state of the item does not change.
func (l *Loop) Ask(ctx context.Context, itemID int64, body string) (question domain.Question, err error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return question, domain.Errorf(domain.Invalid, "the question is empty")
	}
	err = l.do(ctx, func(ctx context.Context) error {
		item, err := l.atHumanGate(ctx, itemID)
		if err != nil {
			return err
		}
		status, err := l.runtime.Status(ctx, *item.Run.Block)
		if err != nil {
			return err
		}
		if !status.Alive {
			return domain.Errorf(domain.Conflict, "the agent of this round does not run any more")
		}
		if question, err = l.store.AddQuestion(ctx, itemID, body); err != nil {
			return err
		}
		message, err := mailbox.Question(item.Run.Worktree, item.Run.Label, question.ID, body)
		if err == nil {
			_, err = l.tell(ctx, item, message)
		}
		if err != nil {
			if closeErr := l.store.CloseQuestion(ctx, itemID, domain.QuestionUnanswered, ""); closeErr != nil {
				slog.Error("cannot close a question", "item", itemID, "error", closeErr)
			}
		}
		return err
	})
	return question, err
}

func (l *Loop) noOpenQuestion(ctx context.Context, itemID int64) error {
	q, err := l.store.OpenQuestion(ctx, itemID)
	if err == nil && q != nil {
		err = domain.Errorf(domain.Conflict, "the agent still answers a question; wait for the answer")
	}
	return err
}

// reconcileGate finds an answer whose signal was missed.
func (l *Loop) reconcileGate(ctx context.Context, run domain.Run) error {
	q, err := l.store.OpenQuestion(ctx, run.ItemID)
	if err != nil || q == nil {
		return err
	}
	status, err := l.runtime.Status(ctx, *run.Block)
	if err != nil {
		return err
	}
	if !status.Alive {
		return l.applyAtGate(ctx, run, domain.Signal{Kind: domain.SignalExited, At: time.Now()})
	}
	if status.Signal != nil && !status.Signal.At.Before(q.CreatedAt) {
		return l.applyAtGate(ctx, run, *status.Signal)
	}
	if time.Since(q.CreatedAt) > answerStart {
		return l.store.CloseQuestion(ctx, run.ItemID, domain.QuestionUnanswered, "")
	}
	return nil
}

// applyAtGate handles a signal of an agent whose round ended. It answers a
// question, or the user talks to it in the Rex app.
func (l *Loop) applyAtGate(ctx context.Context, run domain.Run, s domain.Signal) error {
	q, err := l.store.OpenQuestion(ctx, run.ItemID)
	if err != nil {
		return err
	}
	if q != nil && s.At.Before(q.CreatedAt) {
		return nil // from the turn before the question
	}
	switch s.Kind {
	case domain.SignalNeedsInput, domain.SignalTurnStarted:
		detail := ""
		if s.Kind == domain.SignalNeedsInput {
			detail = s.Detail
		}
		if q == nil || q.Detail == detail {
			return nil
		}
		return l.store.SetQuestionDetail(ctx, run.ItemID, detail)
	}
	why := "The agent changed files after this round ended"
	if q != nil {
		answer, err := mailbox.Answer(run.Worktree, run.Label, q.ID)
		if err != nil {
			slog.Warn("cannot read an answer", "question", q.ID, "error", err)
		}
		if answer == "" && s.Kind != domain.SignalExited && time.Since(s.At) < answerDelay {
			return nil // reconcileGate looks again
		}
		state := domain.QuestionAnswered
		if answer == "" {
			state = domain.QuestionUnanswered
		}
		if err := l.store.CloseQuestion(ctx, run.ItemID, state, answer); err != nil {
			return err
		}
		why = "The agent changed files while it answered your question"
	}
	return l.refresh(ctx, run, why)
}

// refresh makes a new round if the files are not those of the last round, so
// that the decision is about what is really in the worktree.
func (l *Loop) refresh(ctx context.Context, run domain.Run, why string) error {
	item, err := l.store.Item(ctx, run.ItemID)
	if err != nil {
		return err
	}
	snap, _ := l.snapshot(ctx, item)
	if snap == nil {
		return nil
	}
	changes, err := l.store.Changes(ctx, item.ID, run.Round)
	if err != nil {
		return err
	}
	artifacts, err := l.store.Artifacts(ctx, item.ID, run.Round)
	if err != nil {
		return err
	}
	if review.SameRound(review.Round{Artifacts: artifacts, Changes: changes}, review.Round{Artifacts: snap.Artifacts, Changes: snap.Changes}) {
		return nil
	}
	return l.store.MoveRun(ctx, run.ID, store.Move{To: run.State, NextRound: true, Snapshot: snap,
		Commits: l.countCommits(ctx, item), Detail: why + ". Thus this is a new round."})
}
