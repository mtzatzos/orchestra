// Package loop contains the control loop. One goroutine makes all the state
// changes of runs: it applies signals and commands when they arrive, and on
// each tick it reconciles the database with the runtime.
package loop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/gitx"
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
			return domain.Errorf(domain.Conflict, "work item %d does not wait for input; its state is %s", itemID, item.State)
		}
		// The signals of the agent change the state, not the reply itself.
		run := *item.Run
		if len(reply.Keys) > 0 {
			err = l.runtime.Press(ctx, *run.Block, reply.Keys...)
		} else if err = l.dismissDialog(ctx, run); err == nil {
			err = l.runtime.Say(ctx, *run.Block, reply.Text)
		}
		if err != nil {
			return err
		}
		return l.store.AddRunEvent(ctx, run, "reply", map[string]any{"text": reply.Text, "keys": reply.Keys})
	})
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
		if item.Run == nil || !item.Run.State.Active() {
			return l.store.CancelQueued(ctx, itemID)
		}
		run, block := *item.Run, item.Run.Block
		if block == nil {
			if block, err = l.runtime.Find(ctx, run.Label); err != nil {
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
		return nil
	})
}

// Retry puts a failed or cancelled item back in the queue.
func (l *Loop) Retry(ctx context.Context, itemID int64) error {
	return l.do(ctx, func(ctx context.Context) error {
		if err := l.store.Requeue(ctx, itemID); err != nil {
			return err
		}
		l.Wake()
		return nil
	})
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
	active, err := l.store.ActiveRuns(ctx)
	if err != nil {
		slog.Error("cannot read the active runs", "error", err)
	}
	now := time.Now().UTC()
	l.mu.Lock()
	l.status.LastTick, l.status.ActiveRuns = &now, len(active)
	l.status.RexReachable, l.status.RexError = reachErr == nil, ""
	if reachErr != nil {
		l.status.RexError = reachErr.Error()
	}
	status := l.status
	l.mu.Unlock()
	l.onStatus(status)
}

func (l *Loop) reconcileAndDispatch(ctx context.Context) error {
	runs, err := l.store.ActiveRuns(ctx)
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
	if runs, err = l.store.ActiveRuns(ctx); err != nil {
		return err
	}
	claimed, err := l.store.Claim(ctx, l.cfg.MaxConcurrency-len(runs))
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
	// Dispatch is synchronous. Thus a run that is still in "starting" here was
	// interrupted when orc stopped.
	if run.State == domain.RunStarting {
		block, err := l.runtime.Find(ctx, run.Label)
		if err != nil {
			return err
		}
		if block == nil {
			return l.dispatch(ctx, run)
		}
		return l.store.MoveRun(ctx, run.ID, store.Move{To: domain.RunRunning, Block: block, At: run.StartedAt})
	}
	if result, _ := l.worker.Result(run.Worktree); result != nil {
		return l.finish(ctx, run, "")
	}
	status, err := l.runtime.Status(ctx, *run.Block)
	if err != nil {
		return err
	}
	if !status.Alive {
		return l.finish(ctx, run, "agent exited without a result")
	}
	if status.Signal != nil {
		if err := l.apply(ctx, run, *status.Signal); err != nil {
			return err
		}
	}
	item, err := l.store.Item(ctx, run.ItemID)
	if err != nil {
		return err
	}
	if r := *item.Run; r.State == domain.RunRunning && time.Since(r.LastActivityAt) > l.cfg.IdleTimeout {
		return l.store.MarkStalled(ctx, r)
	}
	return nil
}

// dispatch starts the agent of a run. It can be repeated for the same run. A
// failure is stored in the run; the returned error is only for the loop itself.
func (l *Loop) dispatch(ctx context.Context, run domain.Run) error {
	started := time.Now()
	block, err := l.start(ctx, run)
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
	path := filepath.Join(l.cfg.WorktreeDir, domain.Slug(project.Name), fmt.Sprintf("%d-%d", item.ID, run.Attempt))
	branch := fmt.Sprintf("orc/%d-%s", item.ID, domain.Slug(item.Title))
	if run.Attempt > 1 {
		branch += fmt.Sprintf("-%d", run.Attempt)
	}
	if err := l.store.SetWorktree(ctx, run.ID, path, branch); err != nil {
		return none, err
	}
	if err := gitx.EnsureWorktree(ctx, project.RepoPath, path, branch, project.BaseBranch); err != nil {
		return none, err
	}
	if err := l.worker.Prepare(path, item.Prompt); err != nil {
		return none, err
	}
	return l.runtime.Start(ctx, runtime.StartSpec{Label: run.Label, Cwd: path, Argv: l.worker.Command(item.PermissionMode)})
}

// --- signals ---

func (l *Loop) receive(ctx context.Context, s domain.Signal) error {
	runs, err := l.store.ActiveRuns(ctx)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.Block != nil && run.Block.BlockID == s.BlockID {
			return l.apply(ctx, run, s)
		}
	}
	return nil // a block that is not ours, or a finished run
}

func (l *Loop) apply(ctx context.Context, run domain.Run, s domain.Signal) error {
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
		if result, _ := l.worker.Result(run.Worktree); result != nil {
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

// finish ends a run. The result file decides; without one, the run failed for
// the given reason.
func (l *Loop) finish(ctx context.Context, run domain.Run, reason string) error {
	item, err := l.store.Item(ctx, run.ItemID)
	if err != nil {
		return err
	}
	result, resultErr := l.worker.Result(run.Worktree)
	move := store.Move{Result: result, Commits: l.countCommits(ctx, item)}
	switch {
	case result != nil && result.Status == "success":
		move.To = domain.RunSucceeded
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
	l.Wake() // a slot is free
	return nil
}

// countCommits returns nil if the number is not known.
func (l *Loop) countCommits(ctx context.Context, item domain.Item) *int {
	if item.Run.Branch == "" {
		return nil
	}
	project, err := l.store.Project(ctx, item.ProjectID)
	if err == nil {
		var n int
		if n, err = gitx.CountCommits(ctx, project.RepoPath, project.BaseBranch, item.Run.Branch); err == nil {
			return &n
		}
	}
	slog.Warn("cannot count the commits", "item", item.ID, "error", err)
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
