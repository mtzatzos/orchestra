package loop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/gitx"
	"github.com/mtzatzos/orchestra/internal/mailbox"
	"github.com/mtzatzos/orchestra/internal/runtime"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/worker/claudecode"
)

// fakeRuntime keeps blocks in memory. A test plays the part of the agents.
type fakeRuntime struct {
	mu       sync.Mutex
	blocks   map[string]*fakeBlock
	starts   int
	down     error
	startErr error
	signals  chan domain.Signal
}

type fakeBlock struct {
	spec   runtime.StartSpec
	alive  bool
	last   *domain.Signal
	inputs []string
}

func (f *fakeRuntime) lock() func() { f.mu.Lock(); return f.mu.Unlock }

func (f *fakeRuntime) Ping(context.Context) error { defer f.lock()(); return f.down }

func (f *fakeRuntime) Start(_ context.Context, spec runtime.StartSpec) (domain.BlockRef, error) {
	defer f.lock()()
	if f.startErr != nil {
		return domain.BlockRef{}, f.startErr
	}
	f.starts++
	id := fmt.Sprintf("block-%d", f.starts)
	f.blocks[id] = &fakeBlock{spec: spec, alive: true}
	return domain.BlockRef{SessionID: "s", WindowID: "w", BlockID: id}, nil
}

func (f *fakeRuntime) Find(_ context.Context, _ runtime.Tab, label string) (*domain.BlockRef, error) {
	defer f.lock()()
	for id, b := range f.blocks {
		if b.spec.Label == label {
			return &domain.BlockRef{SessionID: "s", WindowID: "w", BlockID: id}, nil
		}
	}
	return nil, f.down
}

func (f *fakeRuntime) Status(_ context.Context, b domain.BlockRef) (runtime.Status, error) {
	defer f.lock()()
	if f.down != nil {
		return runtime.Status{}, f.down
	}
	if block := f.blocks[b.BlockID]; block != nil && block.alive {
		return runtime.Status{Alive: true, Signal: block.last}, nil
	}
	return runtime.Status{}, nil
}

func (f *fakeRuntime) Say(_ context.Context, b domain.BlockRef, text string) error {
	defer f.lock()()
	f.blocks[b.BlockID].inputs = append(f.blocks[b.BlockID].inputs, "say:"+text)
	return nil
}

func (f *fakeRuntime) Press(_ context.Context, b domain.BlockRef, keys ...string) error {
	defer f.lock()()
	block := f.blocks[b.BlockID]
	block.inputs = append(block.inputs, keys...)
	if slices.Contains(keys, "escape") {
		block.last = &domain.Signal{BlockID: b.BlockID, Kind: domain.SignalIdle, At: time.Now().UTC()}
	}
	return nil
}

func (f *fakeRuntime) Capture(context.Context, domain.BlockRef, string) (string, error) {
	return "screen", nil
}

func (f *fakeRuntime) Close(_ context.Context, b domain.BlockRef) error {
	defer f.lock()()
	if f.down != nil {
		return f.down
	}
	delete(f.blocks, b.BlockID)
	return nil
}

func (f *fakeRuntime) Signals(context.Context) <-chan domain.Signal { return f.signals }

type env struct {
	*testing.T
	ctx   context.Context
	loop  *Loop
	store *store.Store
	rt    *fakeRuntime
	repo  string
}

func newEnv(t *testing.T) *env {
	t.Parallel()
	t.Helper()
	dir := t.TempDir()
	e := &env{T: t, ctx: context.Background(), repo: filepath.Join(dir, "repo"),
		rt: &fakeRuntime{blocks: map[string]*fakeBlock{}, signals: make(chan domain.Signal)}}
	e.git("", "init", "-q", "-b", "main", e.repo)
	e.git(e.repo, "commit", "-q", "--allow-empty", "-m", "init")
	if err := gitx.Exclude(e.ctx, e.repo, mailbox.Replaced, mailbox.Exclude...); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	e.store = s
	if _, err := s.AddProject(e.ctx, "p", e.repo, "main"); err != nil {
		t.Fatal(err)
	}
	e.restart()
	return e
}

// restart replaces the loop, as after a restart of orc.
func (e *env) restart() {
	e.loop = New(Config{Tick: time.Hour, MaxConcurrency: 2, IdleTimeout: 30 * time.Minute,
		WorktreeDir: filepath.Join(filepath.Dir(e.repo), "wt"), PermissionMode: "manual", MaxFileSize: 1 << 20},
		e.store, e.rt, claudecode.New("claude"), func(domain.Status) {})
}

func (e *env) git(dir string, args ...string) {
	e.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		e.Fatalf("git %v: %s", args, out)
	}
}

func (e *env) add(title string) int64 {
	e.Helper()
	i, err := e.store.CreateItem(e.ctx, store.NewItem{Project: "p", Title: title, Prompt: "do it", PermissionMode: "manual", Source: "cli"})
	if err != nil {
		e.Fatal(err)
	}
	return i.ID
}

func (e *env) item(id int64) domain.Item {
	e.Helper()
	i, err := e.store.Item(e.ctx, id)
	if err != nil {
		e.Fatal(err)
	}
	return i
}

func (e *env) want(id int64, state domain.ItemState) domain.Run {
	e.Helper()
	i := e.item(id)
	if i.State != state {
		e.Fatalf("item %d is %s, want %s; run %+v", id, i.State, state, i.Run)
	}
	if i.Run == nil {
		return domain.Run{}
	}
	return *i.Run
}

// report makes the agent of an item report a state, with an event.
func (e *env) report(id int64, kind domain.SignalKind, input domain.InputKind) {
	e.Helper()
	s := domain.Signal{BlockID: e.item(id).Run.Block.BlockID, Kind: kind, Input: input, At: time.Now().UTC()}
	e.rt.mu.Lock()
	e.rt.blocks[s.BlockID].last = &s
	e.rt.mu.Unlock()
	if err := e.loop.receive(e.ctx, s); err != nil {
		e.Fatal(err)
	}
}

func (e *env) result(id int64, text string) {
	e.Helper()
	if err := os.WriteFile(filepath.Join(e.item(id).Run.Worktree, ".orchestra", "result.json"), []byte(text), 0o644); err != nil {
		e.Fatal(err)
	}
}

func (e *env) block(id int64) *fakeBlock { return e.rt.blocks[e.item(id).Run.Block.BlockID] }

// serve runs the loop goroutine, for the tests of commands.
func (e *env) serve() {
	ctx, cancel := context.WithCancel(e.ctx)
	go e.loop.Run(ctx)
	e.Cleanup(func() { cancel(); <-e.loop.done })
}

func TestSuccess(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.add("First task"), e.add("second"), e.add("third")
	e.loop.tick(e.ctx)
	run := e.want(a, domain.ItemRunning)
	e.want(b, domain.ItemRunning)
	e.want(c, domain.ItemQueued) // no capacity
	spec := e.block(a).spec
	if spec.Label != "orc-run-1" || spec.Cwd != run.Worktree || run.Branch != "orc/task-1-first-task" || spec.Argv[2] != "manual" {
		t.Errorf("spec %+v run %+v", spec, run)
	}
	e.report(a, domain.SignalIdle, "") // startup, not the end of a turn
	e.want(a, domain.ItemRunning)
	e.report(a, domain.SignalTurnStarted, "")
	e.git(run.Worktree, "commit", "-q", "--allow-empty", "-m", "work")
	e.result(a, `{"status":"success","summary":"did it"}`)
	e.report(a, domain.SignalTurnEnded, "")
	run = e.want(a, domain.ItemDone)
	if run.Commits == nil || *run.Commits != 1 || run.Result.Summary != "did it" {
		t.Errorf("run %+v", run)
	}
	e.loop.tick(e.ctx)
	e.want(c, domain.ItemRunning)
}

func TestFailures(t *testing.T) {
	e := newEnv(t)
	reported, exited := e.add("a"), e.add("b")
	e.loop.tick(e.ctx)
	e.result(reported, `{"status":"failed","summary":"not possible"}`)
	e.result(exited, `{"status":`)
	e.block(exited).alive = false
	e.loop.tick(e.ctx) // no signal arrived: the tick finds the two
	if r := e.want(reported, domain.ItemFailed); r.Error != "not possible" {
		t.Errorf("error %q", r.Error)
	}
	if r := e.want(exited, domain.ItemFailed); !strings.Contains(r.Error, "without a result") || !strings.Contains(r.Error, "JSON") || r.State != domain.RunFailed {
		t.Errorf("run %+v", r)
	}
	e.rt.startErr = errors.New("no terminal")
	id := e.add("c")
	e.loop.tick(e.ctx)
	if r := e.want(id, domain.ItemFailed); !strings.Contains(r.Error, "no terminal") {
		t.Errorf("error %q", r.Error)
	}
}

func TestMissedSignalIsFoundByTick(t *testing.T) {
	e := newEnv(t)
	id := e.add("a")
	e.loop.tick(e.ctx)
	old := domain.Signal{BlockID: "block-1", Kind: domain.SignalTurnStarted, At: time.Now().UTC()}
	e.rt.blocks["block-1"].last = &domain.Signal{BlockID: "block-1", Kind: domain.SignalNeedsInput, Input: domain.InputPermission, Detail: "approve", At: old.At.Add(time.Second)}
	e.loop.tick(e.ctx)
	if r := e.want(id, domain.ItemNeedsInput); r.InputKind != domain.InputPermission || r.InputDetail != "approve" {
		t.Errorf("run %+v", r)
	}
	if err := e.loop.receive(e.ctx, old); err != nil { // the late event must not win
		t.Fatal(err)
	}
	e.want(id, domain.ItemNeedsInput)
}

func TestReply(t *testing.T) {
	e := newEnv(t)
	id := e.add("a")
	e.loop.tick(e.ctx)
	e.report(id, domain.SignalNeedsInput, domain.InputPermission)
	e.serve()
	text := domain.Reply{Text: "use tabs"}
	if err := e.loop.Reply(e.ctx, id, text); domain.CodeOf(err) != domain.Conflict || len(e.block(id).inputs) != 0 {
		t.Errorf("text went to a startup dialog: %v", err)
	}
	send := func(kind domain.SignalKind, input domain.InputKind) {
		t.Helper()
		if err := e.loop.do(e.ctx, func(context.Context) error { e.report(id, kind, input); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	send(domain.SignalTurnStarted, "")
	if err := e.loop.Reply(e.ctx, id, text); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("reply to a busy agent: %v", err)
	}
	send(domain.SignalNeedsInput, domain.InputPermission)
	if err := e.loop.Reply(e.ctx, id, text); err != nil {
		t.Fatal(err)
	}
	send(domain.SignalTurnStarted, "")
	e.want(id, domain.ItemRunning)
	send(domain.SignalTurnEnded, "")
	if r := e.want(id, domain.ItemNeedsInput); r.InputKind != domain.InputMessage {
		t.Errorf("kind %s", r.InputKind)
	}
	if err := e.loop.Reply(e.ctx, id, text); err != nil {
		t.Fatal(err)
	}
	send(domain.SignalNeedsInput, domain.InputPermission)
	if err := e.loop.Reply(e.ctx, id, domain.Reply{Keys: []string{"1"}}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.block(id).inputs, ","); got != "escape,say:use tabs,say:use tabs,1" {
		t.Errorf("inputs %s", got)
	}
}

func TestCancelAndRetry(t *testing.T) {
	e := newEnv(t)
	running, queued := e.add("a"), int64(0)
	e.add("b")
	queued = e.add("c")
	e.loop.tick(e.ctx)
	e.serve()
	if err := e.loop.Cancel(e.ctx, queued); err != nil {
		t.Fatal(err)
	}
	e.want(queued, domain.ItemCancelled)
	e.rt.mu.Lock()
	e.rt.down = errors.New("down")
	e.rt.mu.Unlock()
	if err := e.loop.Cancel(e.ctx, running); err == nil {
		t.Error("cancelled, but the agent still runs")
	}
	e.want(running, domain.ItemRunning)
	e.rt.mu.Lock()
	e.rt.down = nil
	e.rt.mu.Unlock()
	if err := e.loop.Cancel(e.ctx, running); err != nil {
		t.Fatal(err)
	}
	run := e.want(running, domain.ItemCancelled)
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Error("the worktree is gone")
	}
	if len(e.rt.blocks) != 1 {
		t.Errorf("%d blocks remain", len(e.rt.blocks))
	}
	if err := e.loop.Cancel(e.ctx, running); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("second cancel: %v", err)
	}
	if err := e.loop.Retry(e.ctx, running, ""); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if r := e.item(running).Run; r.Attempt == 2 && r.State == domain.RunRunning {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r := e.want(running, domain.ItemRunning); r.Attempt != 2 || r.Branch != "orc/task-1-a" || r.Worktree != run.Worktree {
		t.Errorf("run %+v", r)
	}
}

func TestRecovery(t *testing.T) {
	e := newEnv(t)
	alive, gone := e.add("a"), e.add("b")
	e.loop.tick(e.ctx)
	delete(e.rt.blocks, e.item(gone).Run.Block.BlockID)
	e.restart()
	e.rt.down = errors.New("down")
	e.loop.tick(e.ctx) // nothing is known: no change
	e.want(gone, domain.ItemRunning)
	if s := e.loop.Status(); s.RexReachable || s.RexError != "down" {
		t.Errorf("status %+v", s)
	}
	e.rt.down = nil
	e.loop.tick(e.ctx)
	e.want(alive, domain.ItemRunning)
	if r := e.want(gone, domain.ItemFailed); r.State != domain.RunLost {
		t.Errorf("run %+v", r)
	}
	if e.rt.starts != 2 {
		t.Errorf("%d starts", e.rt.starts)
	}
}

func TestRecoveryOfInterruptedDispatch(t *testing.T) {
	e := newEnv(t)
	started, notStarted := e.add("a"), e.add("b")
	runs, err := e.store.Claim(e.ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	// orc stopped after the block of the first run started, but before it was stored.
	if _, err := e.loop.start(e.ctx, runs[0]); err != nil {
		t.Fatal(err)
	}
	e.restart()
	e.loop.tick(e.ctx)
	e.want(started, domain.ItemRunning)
	e.want(notStarted, domain.ItemRunning)
	if e.rt.starts != 2 {
		t.Errorf("%d starts, want one for each run", e.rt.starts)
	}
}
