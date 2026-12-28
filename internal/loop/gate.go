package loop

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/gitx"
	"github.com/mtzatzos/orchestra/internal/mailbox"
	"github.com/mtzatzos/orchestra/internal/runtime"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/worker"
)

// gate gives the state after a successful round.
func gate(item domain.Item) domain.RunState {
	switch item.Gate {
	case domain.GateHuman:
		return domain.RunAwaitingApproval
	case domain.GateConductor:
		return domain.RunInReview
	}
	return domain.RunSucceeded
}

// snapshot records what the agent produced since the start of the step. A
// failure must not lose the result of the agent, thus it is only reported.
func (l *Loop) snapshot(ctx context.Context, item domain.Item) (snap *domain.Snapshot, problem string) {
	run := item.Run
	if run.BaseTree == "" {
		return nil, "" // a run of the first version of orc
	}
	task, err := l.store.Task(ctx, item.TaskID)
	if err == nil {
		var s domain.Snapshot
		if s, err = gitx.TakeSnapshot(ctx, run.Worktree, run.BaseTree, task.Workflow.StepOf(item.StepID).Outputs, l.cfg.MaxFileSize); err == nil {
			return &s, ""
		}
	}
	slog.Error("cannot record the changes of a round", "item", item.ID, "error", err)
	return nil, "orc cannot show the changes of this round: " + err.Error()
}

// atHumanGate finds an item that waits for the approval of the user.
func (l *Loop) atHumanGate(ctx context.Context, itemID int64) (domain.Item, error) {
	item, err := l.store.Item(ctx, itemID)
	if err == nil && item.State != domain.ItemAwaitingApproval {
		err = domain.Errorf(domain.Conflict, "work item %d does not wait for approval; its state is %s", itemID, item.State)
	}
	return item, err
}

// Approve accepts the round of an item that waits for approval.
func (l *Loop) Approve(ctx context.Context, itemID int64) error {
	return l.do(ctx, func(ctx context.Context) error {
		item, err := l.atHumanGate(ctx, itemID)
		if err != nil {
			return err
		}
		if err := l.noOpenQuestion(ctx, itemID); err != nil {
			return err
		}
		if err := l.fixExpansions(ctx, item); err != nil {
			return err
		}
		if err := l.store.MoveRun(ctx, item.Run.ID, store.Move{To: domain.RunSucceeded}); err != nil {
			return err
		}
		l.journal(*item.Run, "The user approved step %s, round %d", item.StepID, item.Run.Round)
		l.Wake() // the next step can start
		return nil
	})
}

// RequestChanges sends the draft comments of the user to the agent, which then
// starts the next round. A note that is not empty becomes a general comment.
func (l *Loop) RequestChanges(ctx context.Context, itemID int64, note string) error {
	return l.do(ctx, func(ctx context.Context) error {
		item, err := l.atHumanGate(ctx, itemID)
		if err != nil {
			return err
		}
		if err := l.noOpenQuestion(ctx, itemID); err != nil {
			return err
		}
		comments, err := l.store.Drafts(ctx, itemID)
		if err != nil {
			return err
		}
		if strings.TrimSpace(note) != "" {
			comments = append(comments, domain.Comment{ItemID: itemID, Round: item.Run.Round, Body: note, Author: "user"})
		}
		if len(comments) == 0 {
			return domain.Errorf(domain.Invalid, "write a comment first, so that the agent knows what to change")
		}
		if err := l.review(ctx, item, comments, nil); err != nil {
			return err
		}
		l.journal(*item.Run, "The user requested changes to step %s, round %d (%d comments)", item.StepID, item.Run.Round, len(comments))
		return nil
	})
}

// review delivers comments to the agent of a round and starts the next round.
// If orc stops before the state is stored, the item still waits at its gate
// with the comments, and the review can be sent again. decision is nil if the
// user sends the review.
func (l *Loop) review(ctx context.Context, item domain.Item, comments []domain.Comment, decision *domain.Decision) error {
	message, err := mailbox.Review(item.Run.Worktree, item.Run.Round, comments)
	if err != nil {
		return err
	}
	at := time.Now() // before the first signal of the new round
	block, err := l.tell(ctx, item, message)
	if err != nil {
		return err
	}
	return l.store.SendReview(ctx, item.Run.ID, comments, store.Move{To: domain.RunRunning, Block: block, At: at, Decision: decision})
}

// tell sends a message to the agent of a round that ended. If the agent is
// gone, a new one starts in the same run, and its block is returned.
func (l *Loop) tell(ctx context.Context, item domain.Item, message string) (*domain.BlockRef, error) {
	status, err := l.runtime.Status(ctx, *item.Run.Block)
	if err != nil {
		return nil, err
	}
	if status.Alive {
		if status.Signal != nil {
			switch status.Signal.Kind {
			case domain.SignalTurnStarted:
				return nil, domain.Errorf(domain.Conflict, "the agent works at this moment; try again when it stops")
			case domain.SignalNeedsInput:
				return nil, domain.Errorf(domain.Conflict, "the agent shows a dialog (%s); answer it in the Rex app first", status.Signal.Detail)
			}
		}
		return nil, l.runtime.Say(ctx, *item.Run.Block, message)
	}
	blocks, err := l.store.TaskBlocks(ctx, item.TaskID, domain.KindStep)
	if err != nil {
		return nil, err
	}
	block, err := l.runtime.Start(ctx, runtime.StartSpec{Label: fmt.Sprintf("%s-round-%d", item.Run.Label, item.Run.Round+1), Cwd: item.Run.Worktree,
		Argv: l.worker.Command(worker.LaunchOptions{PermissionMode: item.PermissionMode, Model: item.Run.Model,
			Message: "Read .orchestra/prompt.md. A different agent did that task before you. Then do this: " + message}),
		Tab: runtime.Tab{Title: item.TaskTitle, Blocks: blocks}})
	if err != nil {
		return nil, err
	}
	// The run now belongs to the new block, thus a cleanup would not find the old one.
	if err := l.runtime.Close(ctx, *item.Run.Block); err != nil {
		slog.Warn("cannot close the terminal of an agent that is gone", "run", item.Run.ID, "error", err)
	}
	return &block, nil
}
