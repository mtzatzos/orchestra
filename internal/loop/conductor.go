package loop

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/mailbox"
	"github.com/mtzatzos/orchestra/internal/runtime"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/worker"
)

const (
	// decisionTime is the time in which the conductor must decide.
	decisionTime = 10 * time.Minute
	// maxReplies is the number of answers of the conductor in one round. After
	// that, the agent and the conductor possibly talk in a circle.
	maxReplies = 5
)

// Each decision is one work item of the kind "conductor" with a Target. The
// state of the target says whether a decision is necessary, and whether a
// decision that arrives is still of use. Thus consult can be repeated, and a
// restart of orc loses nothing.

// consult asks the conductor about an item, if that is necessary and was not
// done before.
func (l *Loop) consult(ctx context.Context, itemID int64) error {
	item, err := l.store.Item(ctx, itemID)
	if err != nil {
		return err
	}
	target := domain.TargetOf(item)
	if target == nil {
		return nil
	}
	task, err := l.store.Task(ctx, item.TaskID)
	if err != nil {
		return err
	}
	c := task.Workflow.Conductor
	if target.IsQuestion() {
		if !c.AnswersQuestions || item.Run.TurnStartedAt == nil { // a startup dialog is for the user
			return nil
		}
		replies, err := l.store.CountDecisions(ctx, item.ID, target.Round, domain.VerdictReply)
		if err != nil || replies >= maxReplies {
			return err
		}
	}
	consultation, err := l.store.Consultation(ctx, *target)
	if err != nil {
		return err
	}
	if consultation == nil {
		return l.store.Consult(ctx, item, *target, c.Model)
	}
	if consultation.State == domain.ItemFailed || consultation.State == domain.ItemCancelled {
		if target.IsQuestion() {
			return nil // the question already waits for the user
		}
		why := "The conductor did not run"
		if consultation.Run != nil && consultation.Run.Error != "" {
			why += ": " + consultation.Run.Error
		}
		return l.askUser(ctx, item, *target, domain.Decision{Question: why + ". Examine this round yourself."})
	}
	return nil
}

// dropConsultations stops the conductor when its target was cancelled.
func (l *Loop) dropConsultations(ctx context.Context, itemID int64) error {
	open, err := l.store.OpenConsultations(ctx, itemID)
	if err != nil {
		return err
	}
	for _, c := range open {
		if err := l.cancel(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

func (l *Loop) startConductor(ctx context.Context, run domain.Run) (domain.BlockRef, error) {
	var none domain.BlockRef
	conductor, err := l.store.Item(ctx, run.ItemID)
	if err != nil {
		return none, err
	}
	item, err := l.store.Item(ctx, conductor.Target.ItemID)
	if err != nil {
		return none, err
	}
	task, err := l.store.Task(ctx, item.TaskID)
	if err != nil {
		return none, err
	}
	run.Worktree, run.Branch = task.Worktree, task.Branch
	if err := l.store.PlaceRun(ctx, run); err != nil {
		return none, err
	}
	brief := mailbox.Brief{Task: task, Item: item}
	brief.Item.Target = conductor.Target
	if conductor.Target.IsQuestion() {
		brief.Question = item.Run.InputDetail
		if brief.Screen, err = l.runtime.Capture(ctx, *item.Run.Block, "text"); err != nil {
			return none, err
		}
	} else {
		if brief.Artifacts, err = l.store.Artifacts(ctx, item.ID, conductor.Target.Round); err != nil {
			return none, err
		}
		if brief.Changes, err = l.store.Changes(ctx, item.ID, conductor.Target.Round); err != nil {
			return none, err
		}
	}
	message, err := mailbox.Consult(task.Worktree, conductor.ID, brief)
	if err != nil {
		return none, err
	}
	blocks, err := l.store.TaskBlocks(ctx, task.ID, domain.KindConductor)
	if err != nil {
		return none, err
	}
	return l.runtime.Start(ctx, runtime.StartSpec{Label: run.Label, Cwd: task.Worktree,
		Argv: l.worker.Command(worker.LaunchOptions{Message: message, Model: run.Model, Conductor: true}),
		Tab:  runtime.Tab{Title: fmt.Sprintf("Task %d: conductor", task.ID), Blocks: blocks}})
}

func (l *Loop) reconcileConductor(ctx context.Context, conductor domain.Item, status runtime.Status) error {
	if !status.Alive {
		return l.applyToConductor(ctx, conductor, domain.Signal{Kind: domain.SignalExited, At: time.Now()})
	}
	if status.Signal != nil {
		if err := l.applyToConductor(ctx, conductor, *status.Signal); err != nil {
			return err
		}
	}
	latest, err := l.store.Item(ctx, conductor.ID)
	if err != nil || latest.Run.State.Ended() {
		return err
	}
	if time.Since(latest.Run.StartedAt) > decisionTime {
		return l.decide(ctx, latest, fmt.Sprintf("The conductor did not decide in %d minutes", int(decisionTime.Minutes())))
	}
	return nil
}

// applyToConductor handles a signal of a conductor. The end of its turn is the
// end of its work.
func (l *Loop) applyToConductor(ctx context.Context, conductor domain.Item, s domain.Signal) error {
	run := *conductor.Run
	if s.Kind != domain.SignalExited && s.At.Before(run.LastActivityAt) {
		return nil
	}
	switch s.Kind {
	case domain.SignalTurnStarted:
		return l.store.TouchRun(ctx, run.ID, s.At, true)
	case domain.SignalIdle:
		if run.TurnStartedAt == nil {
			// It starts up. But if the notification of its turn was lost, the decision exists.
			if d, err := mailbox.Decision(run.Worktree, conductor.ID); d == nil && err == nil {
				return nil
			}
		}
		return l.decide(ctx, conductor, "")
	case domain.SignalNeedsInput:
		return l.decide(ctx, conductor, "The conductor stopped: "+s.Detail)
	}
	return l.decide(ctx, conductor, "")
}

// decide applies the decision of a conductor and ends its run. If there is no
// decision that can be used, the user must decide. problem tells why the
// conductor cannot continue, or is empty.
func (l *Loop) decide(ctx context.Context, conductor domain.Item, problem string) error {
	target := *conductor.Target
	item, err := l.store.Item(ctx, target.ItemID)
	if err != nil {
		return err
	}
	outcome := "The decision was not necessary any more"
	if target.Same(domain.TargetOf(item)) {
		d, err := l.decision(ctx, conductor, item, problem)
		if err != nil {
			return err
		}
		// The target changes first. If orc stops after that, the conductor run
		// ends later, and its decision is not applied two times.
		if err := l.carryOut(ctx, item, target, d); err != nil {
			return err
		}
		outcome = strings.TrimSpace(string(d.Verdict) + ": " + d.Reason)
		l.journal(*item.Run, "The conductor decided about step %s, round %d: %s. %s %s", item.StepID, target.Round, d.Verdict, d.Reason, d.Feedback+d.Answer+d.Question)
	}
	if err := l.store.MoveRun(ctx, conductor.Run.ID, store.Move{To: domain.RunSucceeded, Result: &domain.Result{Status: "success", Summary: outcome}}); err != nil {
		return err
	}
	l.Wake() // the next step can start
	return nil
}

// decision reads the decision and applies the limits.
func (l *Loop) decision(ctx context.Context, conductor, item domain.Item, problem string) (domain.Decision, error) {
	d, err := mailbox.Decision(conductor.Run.Worktree, conductor.ID)
	if err == nil && d != nil {
		err = d.Check(*conductor.Target)
	}
	if err != nil || d == nil {
		if problem == "" {
			problem = "The conductor gave no decision"
		}
		if err != nil {
			problem = "The decision of the conductor cannot be used: " + err.Error()
		}
		return domain.Decision{Verdict: domain.VerdictAskUser, Question: problem + ". Decide yourself.", Reason: "There is no usable decision."}, nil
	}
	if d.Verdict != domain.VerdictRevise {
		return *d, nil
	}
	task, err := l.store.Task(ctx, item.TaskID)
	if err != nil {
		return *d, err
	}
	done, err := l.store.CountDecisions(ctx, item.ID, 0, domain.VerdictRevise)
	if err != nil || done < task.Workflow.Conductor.MaxRevisions {
		return *d, err
	}
	return domain.Decision{Verdict: domain.VerdictAskUser, Reason: d.Reason,
		Question: fmt.Sprintf("The conductor reached its limit of revisions (%d). It still wants this: %s", task.Workflow.Conductor.MaxRevisions, d.Feedback)}, nil
}

func (l *Loop) carryOut(ctx context.Context, item domain.Item, target domain.Target, d domain.Decision) error {
	switch d.Verdict {
	case domain.VerdictApprove:
		if err := l.fixExpansions(ctx, item); err != nil {
			return err
		}
		return l.store.MoveRun(ctx, item.Run.ID, store.Move{To: domain.RunSucceeded, Decision: &d})
	case domain.VerdictRevise:
		return l.review(ctx, item, []domain.Comment{{ItemID: item.ID, Round: target.Round, Body: d.Feedback, Author: "conductor"}}, &d)
	case domain.VerdictReply:
		if err := l.reply(ctx, *item.Run, domain.Reply{Text: d.Answer}); err != nil {
			slog.Warn("cannot deliver the answer of the conductor", "item", item.ID, "error", err)
			return l.askUser(ctx, item, target, domain.Decision{Question: "The answer of the conductor was not delivered: " + d.Answer, Reason: err.Error()})
		}
		return l.store.AddDecision(ctx, *item.Run, d)
	}
	return l.askUser(ctx, item, target, d)
}

// askUser gives a decision to the user. A question of an agent already waits
// for the user.
func (l *Loop) askUser(ctx context.Context, item domain.Item, target domain.Target, d domain.Decision) error {
	d.Verdict = domain.VerdictAskUser
	if target.IsQuestion() {
		return l.store.AddDecision(ctx, *item.Run, d)
	}
	return l.store.MoveRun(ctx, item.Run.ID, store.Move{To: domain.RunAwaitingApproval, Detail: d.Question, Decision: &d})
}
