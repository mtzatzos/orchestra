// Package loop contains the control loop. One goroutine makes all the state
// changes of runs: it applies signals and commands when they arrive, and on
// each tick it reconciles the database with the runtime.
//
// loop.go controls the runs, gate.go the decisions at the end of a round, and
// conductor.go the decisions that an agent makes instead of the user.
package loop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/gitx"
	"github.com/mtzatzos/orchestra/internal/mailbox"
	"github.com/mtzatzos/orchestra/internal/runtime"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/worker"
)

// Config is the behaviour of the loop.
type Config struct {
	Tick           time.Duration
	MaxConcurrency int
	IdleTimeout    time.Duration
	WorktreeDir    string
	PermissionMode string // for items that do not set one
	MaxFileSize    int64  // larger artifacts have no preview
}

// Loop is the control loop. Its methods are safe for concurrent use.
type Loop struct {
	cfg      Config
	store    *store.Store
	runtime  runtime.Runtime
	worker   worker.Worker
	commands chan func(context.Context)
	wake     chan struct{}
	done     chan struct{}
	onStatus func(domain.Status)

	recovered bool // a tick examined all the runs since the start; loop goroutine only

	mu     sync.Mutex
	status domain.Status
}

// New makes a loop. Call Run to start it. onStatus is called after each tick.
func New(cfg Config, s *store.Store, r runtime.Runtime, w worker.Worker, onStatus func(domain.Status)) *Loop {
	return &Loop{
		cfg: cfg, store: s, runtime: r, worker: w, onStatus: onStatus,
		commands: make(chan func(context.Context)),
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
		status: domain.Status{TickSeconds: cfg.Tick.Seconds(), Capacity: cfg.MaxConcurrency,
			Modes: w.PermissionModes(), PermissionMode: cfg.PermissionMode},
	}
}

// Run controls the agents until ctx ends. The agents continue after that.
func (l *Loop) Run(ctx context.Context) {
	defer close(l.done)
	signals := l.runtime.Signals(ctx)
	ticker := time.NewTicker(l.cfg.Tick)
	defer ticker.Stop()
	l.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.tick(ctx)
		case <-l.wake:
			l.tick(ctx)
		case f := <-l.commands:
			f(ctx)
		case s, ok := <-signals:
			if !ok {
				signals = nil
				continue
			}
			if err := l.receive(ctx, s); err != nil && ctx.Err() == nil {
				slog.Error("cannot apply a signal", "kind", s.Kind, "block", s.BlockID, "error", err)
			}
		}
	}
}

// Wake asks for a tick now, for example because there is a new item.
func (l *Loop) Wake() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Status returns the condition of the loop after the last tick.
func (l *Loop) Status() domain.Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status
}

// --- commands ---

// Reply answers an agent that needs input.
func (l *Loop) Reply(ctx context.Context, itemID int64, reply domain.Reply) error {
	if err := reply.Validate(); err != nil {
		return err
	}
	return l.do(ctx, func(ctx context.Context) error {
		item, err := l.store.Item(ctx, itemID)
		if err != nil {
			return err
		}
		if item.State != domain.ItemNeedsInput {
			// While the agent answers a question at a gate, it can show a dialog.
			question, err := l.store.OpenQuestion(ctx, itemID)
			if err != nil {
				return err
			}
			if question == nil || question.Detail == "" || len(reply.Keys) == 0 {
				return domain.Errorf(domain.Conflict, "work item %d does not wait for input; its state is %s", itemID, item.State)
			}
		}
		return l.reply(ctx, *item.Run, reply)
	})
}

// reply types an answer. The signals of the agent change the state of the run,
// not the reply itself.
func (l *Loop) reply(ctx context.Context, run domain.Run, reply domain.Reply) (err error) {
	if len(reply.Keys) > 0 {
		err = l.runtime.Press(ctx, *run.Block, reply.Keys...)
	} else if err = l.dismissDialog(ctx, run); err == nil {
		err = l.runtime.Say(ctx, *run.Block, reply.Text)
	}
	if err != nil {
		return err
	}
	return l.store.AddRunEvent(ctx, run, "reply", map[string]any{"text": reply.Text, "keys": reply.Keys})
}

// dismissDialog brings the agent to its prompt. Text that arrives in an open
// dialog can select an option that the human did not choose.
func (l *Loop) dismissDialog(ctx context.Context, run domain.Run) error {
	if run.InputKind == domain.InputMessage {
		return nil
	}
	if run.TurnStartedAt == nil {
		return domain.Errorf(domain.Conflict, "the agent shows a startup dialog (%s); answer it with keys or in the Rex app", run.InputDetail)
	}
	if err := l.runtime.Press(ctx, *run.Block, l.worker.DismissKey()); err != nil {
		return err
	}
	for range 30 {
		status, err := l.runtime.Status(ctx, *run.Block)
		if err != nil {
			return err
		}
		if !status.Alive {
			return domain.Errorf(domain.Conflict, "the agent stopped")
		}
		if status.Signal != nil && status.Signal.Kind != domain.SignalNeedsInput {
			return nil
		}
		if err := sleep(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
	return domain.Errorf(domain.Conflict, "the dialog of the agent did not close, and the text was not sent; answer it with keys or in the Rex app")
}

// Cancel stops the agent of an item, or removes the item from the queue. The
// worktree and the branch stay.
func (l *Loop) Cancel(ctx context.Context, itemID int64) error {
	return l.do(ctx, func(ctx context.Context) error {
		item, err := l.store.Item(ctx, itemID)
		if err != nil {
			return err
		}
		return l.cancel(ctx, item)
	})
}

// CancelTask cancels all the items of a task that did not end.
func (l *Loop) CancelTask(ctx context.Context, taskID int64) error {
	return l.do(ctx, func(ctx context.Context) error {
		if _, err := l.store.Task(ctx, taskID); err != nil {
			return err
		}
		items, err := l.store.TaskItems(ctx, taskID)
		if err != nil {
			return err
		}
		// The live item is first: if its agent cannot be stopped, nothing changes.
		slices.SortStableFunc(items, func(a, b domain.Item) int { return btoi(live(b)) - btoi(live(a)) })
		found := false
		for _, item := range items {
			switch item.State {
			case domain.ItemDone, domain.ItemFailed, domain.ItemCancelled:
				continue
			}
			found = true
			if err := l.cancel(ctx, item); err != nil {
				return err
			}
		}
		if !found {
			return domain.Errorf(domain.Conflict, "task %d has no active work items", taskID)
		}
		return nil
	})
}

func live(i domain.Item) bool { return i.Run != nil && !i.Run.State.Ended() }

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (l *Loop) cancel(ctx context.Context, item domain.Item) (err error) {
	if !live(item) {
		return l.store.CancelQueued(ctx, item.ID)
	}
	run, block := *item.Run, item.Run.Block
	if block == nil {
		if block, err = l.find(ctx, item, run.Label); err != nil {
			return err
		}
	}
	if block != nil {
		// Close ends the program in all cases. The key only lets it stop cleanly.
		if err := l.runtime.Press(ctx, *block, "ctrl+c"); err != nil {
			slog.Debug("cannot interrupt the agent", "run", run.ID, "error", err)
		}
		if err := l.runtime.Close(ctx, *block); err != nil {
			return fmt.Errorf("the agent was not stopped: %w", err)
		}
	}
	if err := l.store.MoveRun(ctx, run.ID, store.Move{To: domain.RunCancelled, Commits: l.countCommits(ctx, item)}); err != nil {
		return err
	}
	l.Wake() // a slot is free
	return l.dropConsultations(ctx, item.ID)
}

// Retry puts a failed or cancelled item back in the queue. An empty model
// keeps the model of the item.
func (l *Loop) Retry(ctx context.Context, itemID int64, model string) error {
	return l.do(ctx, func(ctx context.Context) error {
		defer l.Wake()
		return l.store.Requeue(ctx, itemID, model)
	})
}

// RetryTask puts all the failed and cancelled items of a task back in the queue.
func (l *Loop) RetryTask(ctx context.Context, taskID int64) error {
	return l.do(ctx, func(ctx context.Context) error {
		if _, err := l.store.Task(ctx, taskID); err != nil {
			return err
		}
		defer l.Wake()
		return l.store.RequeueTask(ctx, taskID)
	})
}

// CleanUp closes the terminals of an ended task and removes its worktree. The
// branch stays.
func (l *Loop) CleanUp(ctx context.Context, taskID int64) error {
	return l.do(ctx, func(ctx context.Context) error { return l.cleanUp(ctx, taskID, false) })
}

// DeleteTask cleans up an ended task and removes it from the database. The
// branch stays. If discard is false, changes that are not committed stop the
// deletion with the code domain.Uncommitted, and nothing changes.
func (l *Loop) DeleteTask(ctx context.Context, taskID int64, discard bool) error {
	return l.do(ctx, func(ctx context.Context) error {
		if err := l.cleanUp(ctx, taskID, discard); err != nil {
			return err
		}
		return l.store.DeleteTask(ctx, taskID)
	})
}

func (l *Loop) cleanUp(ctx context.Context, taskID int64, discard bool) error {
	task, err := l.store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if task.State == domain.TaskRunning || task.State == domain.TaskNeedsInput {
		return domain.Errorf(domain.Conflict, "task %d is active; cancel it first", taskID)
	}
	project, err := l.store.Project(ctx, task.ProjectID)
	if err != nil {
		return err
	}
	if task.Worktree != "" {
		if err := gitx.RemoveWorktree(ctx, project.RepoPath, task.Worktree, discard); err != nil {
			return err
		}
	}
	blocks, err := l.store.TaskBlocks(ctx, taskID, domain.KindStep, domain.KindConductor)
	if err != nil {
		return err
	}
	for _, b := range blocks {
		if err := l.runtime.Close(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

// do runs f in the loop goroutine and waits for it.
func (l *Loop) do(ctx context.Context, f func(context.Context) error) error {
	result := make(chan error, 1)
	select {
	case l.commands <- func(loopCtx context.Context) { result <- f(loopCtx) }:
		return <-result
	case <-l.done:
		return errors.New("orc is stopping")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// --- tick ---

func (l *Loop) tick(ctx context.Context) {
	reachErr := l.runtime.Ping(ctx)
	if reachErr == nil {
		if err := l.reconcileAndDispatch(ctx); err != nil && ctx.Err() == nil {
			slog.Error("tick failed", "error", err)
		}
	}
	if ctx.Err() != nil {
		return
	}
	if reachErr != nil {
		// Nothing is known about the agents, thus no state changes.
		slog.Warn("rex cannot be reached", "error", reachErr)
	}
	busy, err := l.store.BusySlots(ctx)
	if err != nil {
		slog.Error("cannot count the active runs", "error", err)
	}
	now := time.Now().UTC()
	l.mu.Lock()
	l.status.LastTick, l.status.ActiveRuns = &now, busy
	l.status.RexReachable, l.status.RexError = reachErr == nil, ""
	if reachErr != nil {
		l.status.RexError = reachErr.Error()
	}
	status := l.status
	l.mu.Unlock()
	l.onStatus(status)
}

func (l *Loop) reconcileAndDispatch(ctx context.Context) error {
	runs, err := l.store.LiveRuns(ctx)
	if err != nil {
		return err
	}
	complete := true
	for _, run := range runs {
		if err := l.reconcile(ctx, run); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			complete = false
			slog.Error("cannot reconcile a run", "run", run.ID, "error", err)
		}
	}
	l.recovered = l.recovered || complete
	busy, err := l.store.BusySlots(ctx)
	if err != nil {
		return err
	}
	claimed, err := l.store.Claim(ctx, l.cfg.MaxConcurrency-busy)
	if err != nil {
		return err
	}
	for _, run := range claimed {
		if err := l.dispatch(ctx, run); err != nil {
			return err
		}
	}
	return nil
}

func (l *Loop) reconcile(ctx context.Context, run domain.Run) error {
	switch run.State {
	case domain.RunAwaitingApproval:
		return l.reconcileGate(ctx, run)
	case domain.RunInReview:
		return l.consult(ctx, run.ItemID)
	}
	// Dispatch is synchronous. Thus a run that is still in "starting" here was
	// interrupted when orc stopped.
	item, err := l.store.Item(ctx, run.ItemID)
	if err != nil {
		return err
	}
	if run.State == domain.RunStarting {
		block, err := l.find(ctx, item, run.Label)
		if err != nil {
			return err
		}
		if block == nil {
			return l.dispatch(ctx, run)
		}
		return l.store.MoveRun(ctx, run.ID, store.Move{To: domain.RunRunning, Block: block, At: run.StartedAt})
	}
	status, err := l.runtime.Status(ctx, *run.Block)
	if err != nil {
		return err
	}
	if item.Kind == domain.KindConductor {
		return l.reconcileConductor(ctx, item, status)
	}
	if !status.Alive {
		return l.finish(ctx, run, "agent exited without a result")
	}
	// An agent that still works can change files after it wrote the result.
	// The next step uses the same worktree, thus the turn must end first.
	if result, _ := mailbox.Result(run.Worktree); result != nil && (status.Signal == nil || status.Signal.Kind == domain.SignalIdle) {
		return l.finish(ctx, run, "")
	}
	if status.Signal != nil {
		if err := l.apply(ctx, run, *status.Signal); err != nil {
			return err
		}
	}
	if item, err = l.store.Item(ctx, run.ItemID); err != nil {
		return err
	}
	if item.State == domain.ItemNeedsInput {
		return l.consult(ctx, item.ID)
	}
	if r := *item.Run; r.State == domain.RunRunning && time.Since(r.LastActivityAt) > l.cfg.IdleTimeout {
		return l.store.MarkStalled(ctx, r)
	}
	return nil
}

// dispatch starts the agent of a run. It can be repeated for the same run. A
// failure is stored in the run; the returned error is only for the loop itself.
func (l *Loop) dispatch(ctx context.Context, run domain.Run) error {
	item, err := l.store.Item(ctx, run.ItemID)
	if err != nil {
		return err
	}
	start := l.start
	switch item.Kind {
	case domain.KindExpand:
		return l.expand(ctx, run, item)
	case domain.KindConductor:
		start = l.startConductor
	}
	started := time.Now()
	block, err := start(ctx, run)
	if ctx.Err() != nil {
		return ctx.Err() // orc stops: the run stays in "starting" and is recovered
	}
	if err != nil {
		slog.Warn("cannot start an agent", "run", run.ID, "error", err)
		return l.store.MoveRun(ctx, run.ID, store.Move{To: domain.RunFailed, Error: "cannot start the agent: " + err.Error()})
	}
	// The agent can report before Start returns. The time must not be later than that.
	return l.store.MoveRun(ctx, run.ID, store.Move{To: domain.RunRunning, Block: &block, At: started})
}

func (l *Loop) start(ctx context.Context, run domain.Run) (domain.BlockRef, error) {
	var none domain.BlockRef
	item, err := l.store.Item(ctx, run.ItemID)
	if err != nil {
		return none, err
	}
	project, err := l.store.Project(ctx, item.ProjectID)
	if err != nil {
		return none, err
	}
	task, err := l.store.Task(ctx, item.TaskID)
	if err != nil {
		return none, err
	}
	first := task.Branch == ""
	if first {
		task.Worktree = filepath.Join(l.cfg.WorktreeDir, domain.Slug(project.Name), fmt.Sprintf("task-%d", task.ID))
		task.Branch = fmt.Sprintf("orc/task-%d-%s", task.ID, domain.Slug(task.Title))
	}
	if err := gitx.EnsureWorktree(ctx, project.RepoPath, task.Worktree, task.Branch, project.BaseBranch, !first); err != nil {
		return none, err
	}
	step := task.Workflow.StepOf(item.StepID)
	if step == nil {
		return none, fmt.Errorf("the workflow has no step %q", item.StepID)
	}
	runs, err := l.store.Runs(ctx, item.ID)
	if err != nil {
		return none, err
	}
	note := ""
	if len(runs) > 1 {
		note = "An earlier attempt at this task ended. Its files and commits are still in this directory. Examine them before you continue."
		if e := runs[1].Error; e != "" {
			note += " The earlier attempt ended with this error: " + e
		}
	}
	run.Worktree, run.Branch = task.Worktree, task.Branch
	if run.BaseTree == "" {
		// The work of the earlier attempts is part of the step.
		if last := runs[len(runs)-1]; last.BaseTree != "" {
			run.BaseCommit, run.BaseTree = last.BaseCommit, last.BaseTree
		} else if run.BaseCommit, run.BaseTree, err = gitx.Base(ctx, run.Worktree, step.Outputs); err != nil {
			return none, err
		}
	}
	if err := l.store.PlaceRun(ctx, run); err != nil {
		return none, err
	}
	message, err := mailbox.Prepare(run.Worktree, item, note)
	if err != nil {
		return none, err
	}
	tab, err := l.tab(ctx, item)
	if err != nil {
		return none, err
	}
	l.journal(run, "Step %s started: %s (attempt %d)", item.StepID, item.Title, run.Attempt)
	return l.runtime.Start(ctx, runtime.StartSpec{Label: run.Label, Cwd: run.Worktree,
		Argv: l.worker.Command(worker.LaunchOptions{Message: message, PermissionMode: item.PermissionMode, Model: run.Model, ReplyFile: mailbox.ReplyFile(run.Label)}),
		Tab:  tab})
}

// tab says where the agent of an item goes: in the session of the project, all
// the steps of a task in one tab, and its conductor in a different one.
func (l *Loop) tab(ctx context.Context, item domain.Item) (runtime.Tab, error) {
	title := item.TaskTitle
	if item.Kind == domain.KindConductor {
		title = "conductor"
	}
	blocks, err := l.store.TaskBlocks(ctx, item.TaskID, item.Kind)
	return runtime.Tab{Session: item.Project, Title: fmt.Sprintf("Task %d: %s", item.TaskID, title), Blocks: blocks}, err
}

// find looks for the block of a run whose start was interrupted.
func (l *Loop) find(ctx context.Context, item domain.Item, label string) (*domain.BlockRef, error) {
	tab, err := l.tab(ctx, item)
	if err != nil {
		return nil, err
	}
	return l.runtime.Find(ctx, tab, label)
}

// --- signals ---

func (l *Loop) receive(ctx context.Context, s domain.Signal) error {
	runs, err := l.store.LiveRuns(ctx)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.Block != nil && run.Block.BlockID == s.BlockID {
			item, err := l.store.Item(ctx, run.ItemID)
			if err != nil {
				return err
			}
			if item.Kind == domain.KindConductor {
				return l.applyToConductor(ctx, item, s)
			}
			return l.apply(ctx, run, s)
		}
	}
	return nil // a block that is not ours, or a finished run
}

func (l *Loop) apply(ctx context.Context, run domain.Run, s domain.Signal) error {
	if run.State.AtGate() {
		return l.applyAtGate(ctx, run, s)
	}
	if s.Kind == domain.SignalExited {
		return l.finish(ctx, run, "agent exited without a result")
	}
	if s.At.Before(run.LastActivityAt) {
		return nil // the poll of a tick applied a newer one before
	}
	switch s.Kind {
	case domain.SignalTurnStarted:
		if run.State == domain.RunNeedsInput {
			return l.store.MoveRun(ctx, run.ID, store.Move{To: domain.RunRunning, Turn: true, At: s.At})
		}
		if run.TurnStartedAt != nil && s.At.Equal(run.LastActivityAt) {
			return nil
		}
		return l.store.TouchRun(ctx, run.ID, s.At, true)
	case domain.SignalIdle:
		if run.TurnStartedAt == nil {
			// The agent starts up, possibly after a startup dialog.
			if run.State == domain.RunNeedsInput {
				return l.store.MoveRun(ctx, run.ID, store.Move{To: domain.RunRunning, At: s.At})
			}
			return nil
		}
		fallthrough
	case domain.SignalTurnEnded:
		if result, _ := mailbox.Result(run.Worktree); result != nil {
			return l.finish(ctx, run, "")
		}
		return l.needInput(ctx, run, s, domain.InputMessage)
	case domain.SignalNeedsInput:
		return l.needInput(ctx, run, s, s.Input)
	}
	return nil
}

func (l *Loop) needInput(ctx context.Context, run domain.Run, s domain.Signal, kind domain.InputKind) error {
	if run.State == domain.RunNeedsInput && run.InputKind == kind && run.InputDetail == s.Detail {
		return nil
	}
	return l.store.MoveRun(ctx, run.ID, store.Move{To: domain.RunNeedsInput, Input: kind, Detail: s.Detail, At: s.At})
}

// finish ends a round. The result file decides; without one, the run failed for
// the given reason. A successful round of a step with a gate waits there.
func (l *Loop) finish(ctx context.Context, run domain.Run, reason string) error {
	item, err := l.store.Item(ctx, run.ItemID)
	if err != nil {
		return err
	}
	result, resultErr := mailbox.Result(run.Worktree)
	move := store.Move{Result: result, Commits: l.countCommits(ctx, item)}
	switch {
	case result != nil && result.Status == "success":
		move.To = gate(item)
		move.Snapshot, move.Detail = l.snapshot(ctx, item)
	case result != nil:
		move.To, move.Error = domain.RunFailed, result.Summary
	default:
		move.To, move.Error = domain.RunFailed, reason
		if !l.recovered {
			move.To, move.Error = domain.RunLost, "the agent ended while orc did not run, without a result"
		}
		if resultErr != nil {
			move.Error += ": " + resultErr.Error()
		}
	}
	if err := l.store.MoveRun(ctx, run.ID, move); err != nil {
		return err
	}
	if result != nil {
		l.journal(run, "Step %s, round %d ended (%s): %s", item.StepID, run.Round, result.Status, result.Summary)
	} else {
		l.journal(run, "Step %s, round %d failed: %s", item.StepID, run.Round, move.Error)
	}
	l.Wake() // a slot is free
	return nil
}

// countCommits returns nil if the number is not known.
func (l *Loop) countCommits(ctx context.Context, item domain.Item) *int {
	if item.Run.Branch == "" {
		return nil
	}
	since := item.Run.BaseCommit
	if since == "" { // a run of the first version of orc
		project, err := l.store.Project(ctx, item.ProjectID)
		if err != nil {
			slog.Warn("cannot count the commits", "item", item.ID, "error", err)
			return nil
		}
		since = "refs/heads/" + project.BaseBranch
	}
	n, err := gitx.CountCommits(ctx, item.Run.Worktree, since)
	if err != nil {
		slog.Warn("cannot count the commits", "item", item.ID, "error", err)
		return nil
	}
	return &n
}

// journal adds a line to the journal of the task. It is only information, thus
// an error does not stop the work.
func (l *Loop) journal(run domain.Run, format string, args ...any) {
	if err := mailbox.Journal(run.Worktree, format, args...); err != nil {
		slog.Warn("cannot write the journal", "run", run.ID, "error", err)
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
